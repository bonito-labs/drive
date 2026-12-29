import { Client, dialog, expect, test, toast } from "./helpers.js";

async function agent(client, drive) {
  const { secret } = await client.send("POST", "/v1/tokens", { label: "Writer", kind: "agent", grants: [{ drive: drive.id, write: true }] });
  const bot = new Client({ url: client.url, token: secret });
  return (ops) => bot.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), ops }, { "Bonito-Session": "writing" });
}

const undo = (page) => dialog(page).getByRole("button", { name: "Undo", exact: true });
const restored = (page) => dialog(page).getByRole("list", { name: "Will be put back" });

async function preview(page, drive, seq) {
  await page.goto(drive.url("", "activity") + "?item=group/" + seq);
  await page.getByRole("button", { name: /^Undo what .* did: / }).click();
}

async function expectStale(page, drive, problems) {
  problems.allow(/status of 409 .*\/undo$/);
  // The whole-session preview can finish while the person confirms.
  const apply = page.waitForResponse((r) => r.url().endsWith(`${drive.base}/undo`) && !r.request().postDataJSON().dry_run);
  await undo(page).click();
  expect((await apply).status()).toBe(409);
  await expect(dialog(page).getByRole("alert")).toContainText(/preview/i);
  await expect(undo(page)).toHaveCount(0);
}

test("a blocked restore needs another review when the path becomes free", async ({ client, page, signIn, problems }) => {
  const drive = await client.drive({ "blocked.txt": "original", "ready.txt": "ready" });
  const commit = await agent(client, drive);
  const files = await Promise.all(["blocked.txt", "ready.txt"].map((name) => drive.stat(name)));
  const { seq } = await commit(files.map(({ id, rev }) => ({ kind: "delete", id, base: rev })));
  await drive.write("blocked.txt", "replacement");
  await signIn();
  await preview(page, drive, seq);
  await expect(restored(page)).toContainText("ready.txt");
  await expect(dialog(page).getByRole("list", { name: "Will be left alone" })).toContainText("blocked.txt");
  const { id, rev } = await drive.stat("blocked.txt");
  await drive.commit([{ kind: "move", id, base: rev, to: "moved.txt" }]);
  await commit([{ kind: "mkdir", path: "later" }]);
  await expectStale(page, drive, problems);
  expect(await drive.paths()).toEqual(["later/", "moved.txt"]);

  const refreshed = page.waitForRequest(`**${drive.base}/undo`);
  await dialog(page).getByRole("button", { name: "Refresh preview" }).click();
  expect((await refreshed).postDataJSON()).toMatchObject({ dry_run: true, session: "writing", seqs: [seq] });
  await expect(restored(page).getByRole("listitem")).toContainText(["blocked.txt", "ready.txt"]);
  await expect(dialog(page).getByRole("list", { name: "Will go to the trash" })).toHaveCount(0);
  await expect(dialog(page).getByRole("alert")).toHaveCount(0);
  await undo(page).click();
  await expect(toast(page, "Undone.")).toBeVisible();
  expect(await drive.paths()).toEqual(["blocked.txt", "later/", "moved.txt", "ready.txt"]);
  expect(await drive.read("blocked.txt")).toBe("original");
  expect(await drive.read("moved.txt")).toBe("replacement");
});

test("a changed target needs another review even when the merge description is identical", async ({ client, page, signIn, problems }) => {
  const drive = await client.drive({ "plan.md": "one\ntwo\nthree\n" });
  const commit = await agent(client, drive);
  const { rev } = await drive.stat("plan.md");
  const draft = Buffer.from("one\nTWO\nthree\n");
  const { seq } = await commit([{ kind: "put", path: "plan.md", base: rev, content: { size: draft.length, inline: draft.toString("base64") } }]);
  await drive.write("plan.md", "one\nTWO\nthree\nfour\n");
  await signIn();
  await preview(page, drive, seq);
  await expect(restored(page)).toContainText("Later edits");
  const description = await restored(page).textContent();
  await drive.write("plan.md", "one\nTWO\nthree\nfour\nfive\n");
  await expectStale(page, drive, problems);
  expect(await drive.read("plan.md")).toBe("one\nTWO\nthree\nfour\nfive\n");
  await dialog(page).getByRole("button", { name: "Refresh preview" }).click();
  await expect(restored(page)).toHaveText(description);
  await drive.write("unrelated.txt", "other work");
  await undo(page).click();
  await expect(toast(page, "Undone.")).toBeVisible();
  expect(await drive.read("plan.md")).toBe("one\ntwo\nthree\nfour\nfive\n");
  expect(await drive.read("unrelated.txt")).toBe("other work");
});

test("after partial progress, review only what remains before continuing", async ({ client, page, signIn, problems }) => {
  const drive = await client.drive();
  const commit = await agent(client, drive);
  const first = await commit([{ kind: "mkdir", path: "first" }]);
  const second = await commit([{ kind: "mkdir", path: "second" }]);
  await signIn();
  await preview(page, drive, second.seq);
  await expect(dialog(page).getByRole("listitem")).toHaveText(["first", "second"]);

  // Reproduce a two-batch response without making a thousand folders in the browser.
  problems.allow(/status of 503 .*\/undo$/);
  let stopped = false;
  await page.route(`**${drive.base}/undo`, async (route) => {
    // The preview of the whole session may still be on its way.
    if (stopped || route.request().postDataJSON().dry_run) return route.fallback();
    stopped = true;
    const { commits } = await client.send("POST", drive.base + "/undo", { seqs: [first.seq] });
    const error = { code: "unavailable", message: "Undo stopped after completing 1 of the reviewed items. Try again." };
    await route.fulfill({ status: 503, json: { error, completed: 1, commits } });
  });
  await undo(page).click();
  await expect(dialog(page).getByRole("alert")).toContainText("completing 1 of the reviewed items");
  await expect(undo(page)).toHaveCount(0);
  expect(await drive.paths()).toEqual(["second/"]);
  await commit([{ kind: "mkdir", path: "later" }]);
  await dialog(page).getByRole("button", { name: "Refresh preview" }).click();
  await expect(dialog(page).getByRole("listitem")).toHaveCount(1);
  await expect(dialog(page).getByRole("listitem")).toContainText("second");
  await undo(page).click();
  await expect(toast(page, "Undone.")).toBeVisible();
  expect(await drive.paths()).toEqual(["later/"]);
});

test("another request for the same creation requires review even in a group", async ({ client, page, signIn, problems }) => {
  const drive = await client.drive();
  const commit = await agent(client, drive);
  const file = { kind: "put", path: "shared.txt", base: 0, content: { size: 0 } };
  const { seq } = await commit([file, { ...file, path: "ordinary.txt" }]);
  await signIn();
  await preview(page, drive, seq);
  const trash = dialog(page).getByRole("list", { name: "Will go to the trash" });
  await expect(trash.getByRole("listitem")).toHaveText(["ordinary.txt", "shared.txt"]);
  expect((await drive.commit([file])).seq).toBe(seq);
  await expectStale(page, drive, problems);
  expect(await drive.paths()).toEqual(["ordinary.txt", "shared.txt"]);
  await dialog(page).getByRole("button", { name: "Refresh preview" }).click();
  await expect(trash.getByRole("listitem")).toHaveText(["ordinary.txt", /shared.txt.*Another save/]);
  await undo(page).click();
  await expect(toast(page, "Undone.")).toBeVisible();
  expect(await drive.paths()).toEqual([]);
});

test("refresh warns before repeating a partial undo someone took back", async ({ client, page, signIn, problems }) => {
  const drive = await client.drive();
  const commit = await agent(client, drive);
  const { seq } = await commit([{ kind: "mkdir", path: "first" }, { kind: "mkdir", path: "second" }]);
  const { id, rev } = await drive.stat("first");
  await signIn();
  await preview(page, drive, seq);
  await expect(dialog(page).getByRole("listitem")).toHaveText(["first", "second"]);

  // Model a one-item batch and its reversal on the server. Only the interruption is simulated.
  problems.allow(/status of 409 .*\/undo$/);
  const attempts = [];
  await page.route(`**${drive.base}/undo`, async (route) => {
    const body = route.request().postDataJSON();
    if (body.dry_run) return route.fallback();
    attempts.push(body);
    if (attempts.length > 1) return route.fallback();
    const batch = await client.send("POST", drive.base + "/commits", {
      key: crypto.randomUUID(), undoes: [seq], ops: [{ kind: "delete", id, base: rev }],
    });
    await client.send("POST", drive.base + "/undo", { seqs: [batch.seq] });
    const error = { code: "stale", message: "Undo stopped after completing 1 of the reviewed items. This undo changed since the preview. Review it again before continuing." };
    await route.fulfill({ status: 409, json: { error, completed: 1, commits: [batch.seq] } });
  });
  await undo(page).click();
  await expect(dialog(page).getByRole("alert")).toContainText("completing 1 of the reviewed items");
  await expect(undo(page)).toHaveCount(0);
  await expect(dialog(page).getByRole("listitem")).toHaveCount(0);

  const refreshed = page.waitForResponse((r) => r.url().endsWith(drive.base + "/undo") && r.request().postDataJSON().seqs?.length === 1);
  await dialog(page).getByRole("button", { name: "Refresh preview" }).click();
  const fresh = await (await refreshed).json();
  await expect(dialog(page).getByText(/Commit 3 brought back work.*undo it again/)).toBeVisible();
  await expect(dialog(page)).not.toContainText("Later changes stay.");
  await expect(dialog(page).getByRole("listitem")).toHaveText(["first", "second"]);
  expect(attempts).toHaveLength(1);
  expect(attempts[0].review).toBeTruthy();
  expect(fresh.review).toBeTruthy();
  expect(fresh.review).not.toBe(attempts[0].review);
  await undo(page).click();
  await expect(toast(page, "Undone.")).toBeVisible();
  expect(attempts[1]).toMatchObject({ seqs: [seq], review: fresh.review });
  expect(await drive.paths()).toEqual([]);
});

test.describe("Activity in a narrow window", () => {
  test.use({ viewport: { width: 640, height: 520 } });

  test("browser Back dismisses a reviewed undo with its change", async ({ client, page, signIn }) => {
    const drive = await client.drive();
    const commit = await agent(client, drive);
    const { seq } = await commit([{ kind: "mkdir", path: "Plans" }]);
    await signIn();
    await page.goto(drive.url());
    const activity = page.getByRole("link", { name: "Activity", exact: true });
    await activity.click();
    const row = page.getByRole("row").filter({ hasText: "Added the folder Plans" });
    const open = page.getByRole("button", { name: /^Undo what .* did: / });
    await row.click();
    await open.click();
    await expect(undo(page)).toBeEnabled();
    await expect(dialog(page)).not.toContainText("undo it again");
    await page.goBack();
    await expect(dialog(page)).toHaveCount(0);
    await expect(page).toHaveURL(drive.url());
    expect(await drive.paths()).toEqual(["Plans/"]);

    const { commits } = await client.send("POST", drive.base + "/undo", { seqs: [seq] });
    await client.send("POST", drive.base + "/undo", { seqs: commits });
    await activity.click();
    await row.click();
    await open.click();
    await expect(dialog(page).getByText(/Commit 3 brought back work.*undo it again/)).toBeInViewport({ ratio: 1 });
    await expect(undo(page)).toBeInViewport({ ratio: 1 });
    await dialog(page).getByRole("button", { name: "Cancel" }).click();
    await expect(dialog(page)).toHaveCount(0);
    expect(await drive.paths()).toEqual(["Plans/"]);
  });
});
