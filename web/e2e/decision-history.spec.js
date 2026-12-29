import { Client, expect, test, toast } from "./helpers.js";

test.use({ seed: "empty" });

const queue = (page) => page.getByRole("grid", { name: "Needs you" });
const job = (page, session) => queue(page).getByRole("row").filter({ hasText: session });
const action = (page, name) => page.getByRole("button", { name, exact: true });
const receipts = (page) => page.getByRole("list", { name: "Recent decisions" });

async function requests(client, sessions = ["proof-east", "proof-west"], filename = "job.txt") {
  const drive = await client.drive();
  const { rev } = await client.send("GET", `${drive.base}/rules`);
  await client.send("PUT", `${drive.base}/rules`, { rev, rules: [{ id: "ask-first" }] });
  const { secret } = await client.send("POST", "/v1/tokens", { label: "Printer", kind: "agent", grants: [{ drive: drive.id, write: true }] });
  const agent = new Client({ url: client.url, token: secret });
  for (const [i, session] of sessions.entries()) {
    const content = { size: 3, inline: Buffer.from("400").toString("base64") };
    await expect(agent.send("POST", `${drive.base}/commits`, {
      key: crypto.randomUUID(), session, message: "Print quantity",
      ops: [{ kind: "put", path: `Order ${i + 1}/${filename}`, content }],
    })).rejects.toThrow(/held/);
  }
  const { holds } = await client.send("GET", `${drive.base}/holds`);
  expect(holds).toHaveLength(sessions.length);
  const first = holds.find(({ actor }) => actor.session === sessions[0]);
  return { drive, first };
}

test("the last decision stays with the right job while reviewing the next one", async ({ page, client, signIn }) => {
  await page.setViewportSize({ width: 640, height: 400 });
  const { drive } = await requests(client);
  await signIn();
  await page.goto(drive.url("", "needs"));
  await job(page, "proof-east").click();
  await expect(page.getByRole("region", { name: "New Order 1/job.txt" })).toBeVisible();
  await expect(action(page, "Allow")).toBeEnabled();
  await action(page, "Allow").press("Enter");
  await expect(toast(page, "Allowed.")).toContainText("Order 1/job.txt");
  await expect(page.locator(".needs-detail")).toContainText("proof-west");
  await expect(page.locator(".needs-detail")).not.toContainText("proof-east");
  await expect(queue(page).getByRole("row").filter({ hasText: "job.txt" })).toHaveCount(1);
  const recent = page.getByText("Recent decisions", { exact: true });
  await recent.press("Enter");
  await expect(receipts(page).getByRole("listitem")).toHaveCount(1);
  await expect(receipts(page)).toContainText("proof-east");
  await expect(receipts(page)).toContainText("Allowed.");
  await expect(job(page, "proof-west")).toBeInViewport();
  await expect(action(page, "Refuse")).toBeInViewport();
  await action(page, "Refuse").click();
  await expect(page.getByText("Nothing needs you")).toBeVisible();
  const items = receipts(page).getByRole("listitem");
  await expect(items).toHaveCount(2);
  await expect(items.first()).toContainText("Order 2/job.txt");
  await expect(items.first()).toContainText("Refused. Nothing was changed.");
  await expect(items.last()).toContainText("Order 1/job.txt");
  await expect(items.last()).toContainText("Printer");
  await expect(items.last()).toContainText("Allowed.");
  await expect(receipts(page).getByRole("button")).toHaveCount(0);
  expect(await drive.paths()).toEqual(["Order 1/", "Order 1/job.txt"]);
  expect(await drive.read("Order 1/job.txt")).toBe("400");
  await page.reload();
  await expect(page.getByText("Nothing needs you")).toBeVisible();
  await expect(receipts(page)).toHaveCount(0);
  expect(await page.evaluate(() => [localStorage, sessionStorage].some((s) => JSON.stringify(s).includes("proof-east")))).toBe(false);
});

function delayed() {
  let release;
  const wait = new Promise((done) => { release = done; });
  return { release, wait };
}

for (const leave of [false, true]) {
  test(leave ? "a late decision never pulls you away from Files" : "returning to a request with an answer in flight cannot decide it twice", async ({ page, client, signIn }) => {
    const { drive, first } = await requests(client);
    const gate = delayed(), started = delayed();
    let sends = 0;
    const url = client.url + drive.base + "/holds/" + first.id;
    await page.route(url, async (route) => {
      if (route.request().method() === "POST") {
        ++sends;
        started.release();
        await gate.wait;
      }
      await route.continue();
    });
    await signIn();
    await page.goto(drive.url("hold/" + first.id, "needs"));
    await action(page, "Allow").click();
    await started.wait;
    try {
      if (leave) {
        await page.getByRole("link", { name: "Files", exact: true }).click();
        await expect(page).toHaveURL(drive.url());
      } else {
        await job(page, "proof-west").click();
        await expect(action(page, "Allow")).toBeEnabled();
        await job(page, "proof-east").click();
        await expect(page.getByRole("region", { name: "New Order 1/job.txt" })).toBeVisible();
        await expect(action(page, "Allow")).toBeDisabled();
        await expect(action(page, "Refuse")).toBeDisabled();
        await expect(page.getByText("Sending decision…")).toBeVisible();
        await job(page, "proof-west").click();
      }
      const destination = page.url();
      const response = page.waitForResponse((answer) => answer.url() === url && answer.request().method() === "POST");
      gate.release();
      expect((await response).ok()).toBe(true);
      // Wait until the app has processed the response and refreshed the waiting count.
      await expect(page.getByRole("link", { name: /Needs you 1 waiting/ })).toBeVisible();
      if (!leave) await expect(toast(page, "Allowed.")).toBeVisible();
      await expect(page).toHaveURL(destination);
      expect(sends).toBe(1);
      expect(await drive.read("Order 1/job.txt")).toBe("400");
      if (leave) await expect(page.locator(".toast")).toHaveCount(0);
    } finally {
      gate.release();
    }
  });
}

test("a failed decision stays retryable and never produces a receipt", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 409/);
  const { drive, first } = await requests(client, ["proof"]);
  let sends = 0;
  await page.route(client.url + drive.base + "/holds/" + first.id, (route) => {
    if (route.request().method() === "POST" && !sends++) {
      return route.fulfill({ status: 409, json: { error: { code: "stale", message: "The request changed." } } });
    }
    return route.continue();
  });
  await signIn();
  await page.goto(drive.url("", "needs"));
  await action(page, "Allow").click();
  await expect(page.getByRole("alert")).toContainText("This changed");
  await expect(page.getByText("Recent decisions")).toHaveCount(0);
  await expect(action(page, "Allow")).toBeEnabled();
  await action(page, "Refuse").click();
  await expect(receipts(page).getByRole("listitem")).toHaveCount(1);
  await expect(receipts(page)).toContainText("Refused.");
  expect(sends).toBe(2);
  expect(await drive.paths()).toEqual([]);
});

test("a long file name leaves both the decision and the actual change readable", async ({ page, client, signIn }) => {
  const name = "2026 " + "reference-".repeat(22) + "final.md";
  const { drive } = await requests(client, ["draft"], name);
  await page.setViewportSize({ width: 640, height: 400 });
  await signIn();
  await page.goto(drive.url("", "needs"));
  const change = page.getByRole("region", { name: "New Order 1/" + name });
  await expect(change).toContainText(name);
  await expect(change).toContainText("Order 1");
  expect(await change.evaluate((el) => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1);
  await change.getByText("400", { exact: true }).first().scrollIntoViewIfNeeded();
  await expect(change.getByText("400", { exact: true }).first()).toBeInViewport();
  await expect(action(page, "Allow")).toBeInViewport();
  await action(page, "Refuse").click();
  await expect(receipts(page)).toContainText(name);
  expect(await receipts(page).evaluate((el) => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1);
  expect(await drive.paths()).toEqual([]);
});

test("a slow queue check cannot resurrect a decided request", async ({ page, client, signIn }) => {
  const { drive } = await requests(client, ["print"]);
  await signIn();
  await page.goto(drive.url("", "needs"));
  await expect(action(page, "Allow")).toBeEnabled();
  const gate = delayed(), held = delayed();
  const url = client.url + drive.base + "/holds";
  await page.route(url, async (route) => {
    const before = await route.fetch();
    held.release();
    await gate.wait;
    await route.fulfill({ response: before, headers: { ...before.headers(), "x-old-queue": "yes" } });
  }, { times: 1 });
  await page.evaluate(() => dispatchEvent(new Event("focus")));
  await held.wait;
  try {
    const refreshed = page.waitForResponse((r) => r.url() === url && !r.headers()["x-old-queue"]);
    await action(page, "Refuse").click();
    await expect(receipts(page)).toContainText("Refused.");
    expect((await (await refreshed).json()).holds).toEqual([]);
    const old = page.waitForResponse((r) => r.url() === url && r.headers()["x-old-queue"]);
    gate.release();
    expect((await (await old).json()).holds).toHaveLength(1);
    await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));
    await expect(queue(page)).toHaveCount(0);
    await expect(action(page, "Allow")).toHaveCount(0);
    await expect(receipts(page)).toContainText("Refused.");
  } finally {
    gate.release();
  }
});

test("a stale answer belongs to its request even if the user changed rows while waiting", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 409/);
  const { drive, first } = await requests(client);
  const waiting = delayed(), started = delayed();
  let reads = 0;
  await page.route(client.url + drive.base + "/holds/" + first.id, async (route) => {
    if (route.request().method() !== "POST") {
      ++reads;
      return route.continue();
    }
    started.release();
    await waiting.wait;
    await route.fulfill({ status: 409, json: { error: { code: "stale", message: "The request changed." } } });
  });
  await signIn();
  await page.goto(drive.url("hold/" + first.id, "needs"));
  await action(page, "Allow").click();
  await started.wait;
  try {
    await job(page, "proof-west").click();
    await expect(action(page, "Allow")).toBeEnabled();
    await job(page, "proof-east").click();
    await expect(page.getByRole("region", { name: "New Order 1/job.txt" })).toBeVisible();
    waiting.release();
    await expect(page.getByRole("alert")).toContainText("This changed");
    await expect(action(page, "Allow")).toBeEnabled();
    expect(reads).toBe(3);
    await job(page, "proof-west").click();
    await expect(page.getByRole("alert")).toHaveCount(0);
    await expect(page.getByText("Recent decisions")).toHaveCount(0);
    expect(await drive.paths()).toEqual([]);
  } finally {
    waiting.release();
  }
});
