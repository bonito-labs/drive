import { Client, expect, test, toast } from "./helpers.js";

test.use({ seed: "empty" });

const put = (path, text, entry) => ({
  kind: "put", path, id: entry?.id, base: entry?.rev,
  content: { size: Buffer.byteLength(text), inline: Buffer.from(text).toString("base64") },
});

async function writer(client, drive, askFirst = true) {
  if (askFirst) {
    const { rev } = await client.send("GET", `${drive.base}/rules`);
    await client.send("PUT", `${drive.base}/rules`, { rev, rules: [{ id: "ask-first" }] });
  }
  const { secret } = await client.send("POST", "/v1/tokens", { label: "Writer", kind: "agent", grants: [{ drive: drive.id, write: true }] });
  const agent = new Client({ url: client.url, token: secret });
  return async (session, ...ops) => {
    const request = { key: crypto.randomUUID(), session, message: "Update report", ops };
    const send = () => agent.send("POST", `${drive.base}/commits`, request);
    await expect(send()).rejects.toThrow(/held/);
    return send;
  };
}

test("the owner can pick just one of the same writer's jobs by session", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "east/report.txt": "before\n", "west/report.txt": "before\n" });
  const submit = await writer(client, drive);
  const east = await drive.stat("east/report.txt");
  const west = await drive.stat("west/report.txt");
  const eastReply = await submit("job-east", put(east.path, "ready\n", east));
  const westReply = await submit("job-west", put(west.path, "ready\n", west));
  const base = `${drive.base}/holds`;
  const { holds } = await client.send("GET", base);
  expect(holds).toHaveLength(2);
  const chosen = holds.find((h) => h.actor.session === "job-east").id;
  const other = holds.find((h) => h.actor.session === "job-west").id;
  const { mark } = await client.send("GET", `${base}/${chosen}`);
  const decisions = [];
  page.on("request", (r) => {
    if (r.method() === "POST" && r.url().startsWith(client.url + base + "/")) decisions.push([r.url().split("/").at(-1), r.postDataJSON()]);
  });
  await signIn();
  await page.goto(drive.url("", "needs"));
  const queue = page.getByRole("grid", { name: "Needs you" });
  const preview = page.locator(".needs-detail");
  await expect(queue.getByRole("row", { name: /job-west/ })).toContainText("report.txt");
  await expect(queue.getByRole("row", { name: /job-west/ }).getByText("Update report")).toBeVisible();
  await queue.getByRole("row", { name: /job-east/ }).click();
  await expect(preview).toContainText("job-east");
  await expect(preview).not.toContainText("job-west");
  await expect(page.getByRole("region", { name: "Changed east/report.txt" })).toContainText("ready");
  await page.getByRole("button", { name: "Allow", exact: true }).click();
  await expect(toast(page, "Allowed.")).toBeVisible();
  expect((await client.send("GET", base)).holds.map((h) => h.id)).toEqual([other]);
  await expect(preview).toContainText("job-west");
  await expect(preview).not.toContainText("job-east");
  await page.getByRole("button", { name: "Refuse", exact: true }).click();
  await expect(toast(page, "Refused.")).toBeVisible();
  expect(decisions).toEqual([[chosen, { approve: true, mark }], [other, { approve: false }]]);
  expect((await client.send("GET", base)).holds).toEqual([]);
  expect((await eastReply()).results[0].entry.id).toBe(east.id);
  await expect(westReply()).rejects.toThrow(/forbidden/);
  expect(await drive.stat(east.path)).toMatchObject({ id: east.id, actor: { session: "job-east" } });
  expect(await drive.stat(west.path)).toMatchObject({ id: west.id, rev: west.rev });
  expect(await drive.read(east.path)).toBe("ready\n");
  expect(await drive.read(west.path)).toBe("before\n");
});

test("identical requests share one decision, with only the first session reported", async ({ page, client, signIn }) => {
  const drive = await client.drive();
  const submit = await writer(client, drive);
  const op = put("report.txt", "ready\n");
  const original = await submit("first\u200bjob", op);
  const repeat = await submit("other-job", op);
  const { holds } = await client.send("GET", `${drive.base}/holds`);
  expect(holds).toHaveLength(1);
  expect(holds[0].commits).toBe(1);
  await page.setViewportSize({ width: 640, height: 760 });
  const gate = Promise.withResolvers();
  await page.route(/\/holds\/hold_/, async (route) => {
    await gate.promise;
    await route.continue();
  });
  await signIn();
  await page.goto(drive.url("", "needs"));
  await page.getByRole("row", { name: /first\\u200Bjob/ }).click();
  const preview = page.locator(".needs-detail");
  try {
    // Refuse is available before the full preview loads.
    await expect(page.getByRole("button", { name: "Refuse", exact: true })).toBeEnabled();
    await expect(page.getByRole("button", { name: "Allow", exact: true })).toBeDisabled();
    await expect(preview).toContainText("first\\u200Bjob");
  } finally {
    gate.resolve();
  }
  await expect(page.getByRole("region", { name: "New report.txt" })).toContainText("ready");
  await expect(preview).toContainText("first\\u200Bjob");
  await expect(preview).toContainText(/first request/i);
  await expect(preview).toContainText(/identical requests/i);
  await expect(preview).not.toContainText("other-job");
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(640);
  await page.getByRole("button", { name: "Allow", exact: true }).click();
  await expect(toast(page, "Allowed.")).toBeVisible();
  const file = await drive.stat(op.path);
  for (const reply of [original, repeat]) expect((await reply()).results[0].entry).toMatchObject({ id: file.id, rev: file.rev });
  expect(await drive.read(op.path)).toBe("ready\n");
});

test("a grouped delete shows the named and unnamed jobs covered by one decision", async ({ page, client, signIn }) => {
  const paths = Array.from({ length: 23 }, (_, i) => `old/${i}.txt`);
  const drive = await client.drive(Object.fromEntries(paths.map((path) => [path, "keep"])));
  const submit = await writer(client, drive, false);
  const { seq: base } = await client.send("GET", drive.base);
  const ops = paths.map((path) => ({ kind: "delete", path, base }));
  await submit("cleanup-east", ...ops.slice(0, 21));
  await submit("cleanup-west", ops[21]);
  await submit(undefined, ops[22]);
  await signIn();
  await page.goto(drive.url("", "needs"));
  await expect(page.getByRole("row", { name: /Delete 23 files/ })).toContainText("3 commits");
  const preview = page.locator(".needs-detail");
  await expect(preview).toContainText("One decision covers 3 commits");
  await expect(preview).toContainText("cleanup-east");
  await expect(preview).toContainText("cleanup-west");
  await expect(preview).toContainText("Some commits have no session shown");
  await page.getByRole("button", { name: "Keep the files" }).click();
  await expect(toast(page, "The files are kept.")).toBeVisible();
  expect(await drive.paths()).toEqual(["old/", ...paths.sort()]);
});

test("missing or credential-like session names stay out of the review and a missing mark still blocks approval", async ({ page, client, signIn }) => {
  const drive = await client.drive();
  const submit = await writer(client, drive);
  await submit("bon_example", put("report.txt", "ready\n"));
  await page.route(/\/holds\/hold_/, async (route) => {
    const response = await route.fetch();
    const detail = await response.json();
    delete detail.hold.actor.session;
    delete detail.commits[0].actor;
    delete detail.commits[0].outcomes;
    delete detail.mark;
    await route.fulfill({ response, json: detail });
  });
  await signIn();
  await page.goto(drive.url("", "needs"));
  await expect(page.getByRole("region", { name: "New report.txt" })).toContainText("ready");
  await expect(page.locator("main")).not.toContainText(/bon_example|session|undefined/i);
  await expect(page.getByRole("button", { name: "Allow", exact: true })).toBeDisabled();
  await expect(page.getByRole("button", { name: "Refuse", exact: true })).toBeEnabled();
  expect(await drive.paths()).toEqual([]);
});

test("a preview for another request cannot replace the selected session or decide its hold", async ({ page, client, signIn }) => {
  const drive = await client.drive();
  const submit = await writer(client, drive);
  await submit("job-east", put("east.txt", "east"));
  await submit("job-west", put("west.txt", "west"));
  const base = drive.base + "/holds";
  const { holds } = await client.send("GET", base);
  const chosen = holds.find((hold) => hold.actor.session === "job-east");
  const other = holds.find((hold) => hold.actor.session === "job-west");
  const mismatch = await client.send("GET", base + "/" + other.id);
  await page.route("**" + base + "/" + chosen.id, (route) => route.fulfill({ json: mismatch }), { times: 1 });
  await signIn();
  await page.goto(drive.url("hold/" + chosen.id, "needs"));
  const preview = page.locator(".needs-detail");
  await expect(preview.getByRole("alert")).toContainText("different request");
  await expect(preview).toContainText("job-east");
  await expect(preview).not.toContainText("job-west");
  await expect(preview.getByRole("button", { name: "Allow", exact: true })).toHaveCount(0);
  await preview.getByRole("button", { name: "Try again" }).click();
  await expect(page.getByRole("region", { name: "New east.txt" })).toContainText("east");
  await preview.getByRole("button", { name: "Refuse", exact: true }).click();
  await expect(toast(page, "Refused.")).toBeVisible();
  expect((await client.send("GET", base)).holds.map((hold) => hold.id)).toEqual([other.id]);
  expect(await drive.paths()).toEqual([]);
});
