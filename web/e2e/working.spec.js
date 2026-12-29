import { dialog, encodePath, expect, link, row, test, toast, toggleHistory } from "./helpers.js";

// Pictures for a person to look at, when a folder for them is named.
const shot = (page, name) => process.env.SHOTS && page.screenshot({ path: `${process.env.SHOTS}/${name}.png` });

/** An agent of `client`'s person, with a real token. */
async function agent(client, drive, label = "Codex") {
  const { info, secret } = await client.send("POST", "/v1/tokens", { label, kind: "agent", grants: [{ drive: drive.id, folder: "", write: true }] });
  const call = (method, path, body) => new client.constructor({ url: client.url, token: secret }).send(method, path, body);
  return {
    id: info.id,
    send: call,
    read: (path) => call("GET", `${drive.base}/files/${path}`),
    look: () => call("GET", `${drive.base}/entries`),
    async write(path, text) {
      const { rev } = await drive.stat(path).catch(() => ({ rev: 0 }));
      return call("PUT", `${drive.base}/files/${encodePath(path)}?base=${rev}`, text);
    },
  };
}

const activity = (page) => page.getByRole("grid", { name: "Activity" });
const working = (page) => activity(page).getByRole("gridcell", { name: "Working now" });
const rows = (page) => activity(page).getByRole("row").filter({ has: page.locator(".live") });
const done = (page) => activity(page).getByRole("row").filter({ has: page.locator(".name") }).filter({ hasNot: page.locator(".live") });
const detail = (page) => page.locator(".split-detail");
const history = (page) => page.getByRole("complementary", { name: "History" });
const later = { timeout: 8000 };

test("an agent's row follows what it does, and Stop ends it", async ({ page, client, signIn, problems }, info) => {
  // WebKit reports the style it injects itself to take a screenshot.
  problems.allow(/web-inspector:|Refused to apply a stylesheet/);
  const drive = await client.drive({ "plans/plan.md": "plan", "notes.md": "notes" });
  const codex = await agent(client, drive);
  await signIn();
  await page.goto(drive.url("", "activity"));
  await expect(done(page)).not.toHaveCount(0);
  await expect(working(page)).toHaveCount(0);

  await codex.look();
  await expect(rows(page)).toContainText("Looking around", later);
  await expect(rows(page)).toContainText("Codex");
  await expect(rows(page)).toContainText("now");
  await rows(page).click();
  await expect(detail(page).getByRole("heading", { name: "Codex", exact: true })).toBeVisible();
  await codex.read("notes.md");
  await expect(rows(page)).toContainText("Reading notes.md", later);
  await codex.write("plans/plan.md", "a better plan");
  await expect(rows(page)).toContainText("Working on plan.md", later);
  await expect(detail(page).getByRole("listitem")).toHaveText([/Changed\s*plans\/plan\.md/, /Read\s*notes\.md/]);
  await shot(page, `w2-working-light${info.project.name === "chromium" ? "" : "-webkit"}`);
  await page.emulateMedia({ colorScheme: "dark" });
  await shot(page, `w2-working-dark${info.project.name === "chromium" ? "" : "-webkit"}`);
  await page.emulateMedia({ colorScheme: "light" });
  await page.setViewportSize({ width: 640, height: 540 });
  await expect(rows(page)).toBeInViewport();
  await expect(detail(page).getByRole("heading", { name: "Codex", exact: true })).toBeInViewport();
  const narrow = async () => {
    expect(await page.evaluate(() => [...document.querySelectorAll("main, main *")].filter((el) => el.scrollWidth > el.clientWidth + 1 && getComputedStyle(el).overflowX === "auto").map((el) => `${el.className} +${el.scrollWidth - el.clientWidth}`))).toEqual([]);
    expect(await page.locator("main").evaluate((main) => main.scrollWidth - main.clientWidth)).toBe(0);
  };
  await narrow();
  await rows(page).click();
  await expect(page.getByRole("button", { name: "Stop Codex" })).toBeVisible();
  await shot(page, `w2-working-640${info.project.name === "chromium" ? "" : "-webkit"}`);
  await narrow();
  await page.setViewportSize({ width: 1280, height: 720 });

  await detail(page).getByRole("button", { name: "Stop Codex" }).press("Enter");
  await expect(dialog(page)).toContainText("It can no longer read or change anything on this server. What it saved stays.");
  await dialog(page).getByRole("button", { name: "Stop", exact: true }).click();
  await expect(toast(page, "Codex is stopped.")).toBeVisible();
  await expect(working(page)).toHaveCount(0);
  await expect(codex.look()).rejects.toThrow(/401/);
  expect(await drive.read("plans/plan.md")).toBe("a better plan");
});

test("says why Stop failed, tells twins apart, and offers none for someone else's agent", async ({ page, client, server, signIn, problems }) => {
  const drive = await client.drive({ "a.md": "a" });
  const invite = await client.send("POST", `${drive.base}/invites`, { role: "editor" });
  // Without the owner's token, so that Sam is a new person.
  const answer = await fetch(`${server.url}/v1/join`, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ code: invite.url.split("#")[1], name: "Sam" }) });
  const joined = await answer.json();
  const theirs = await agent(new client.constructor({ url: server.url, token: joined.token.secret }), drive, "Claude");
  const first = await agent(client, drive);
  const second = await agent(client, drive);
  await signIn();
  await theirs.look();
  await first.look();
  await second.look();
  await page.goto(drive.url("", "activity"));
  await expect(rows(page)).toHaveCount(3);
  // Two agents of the same name must not read the same. Soft, so that Stop is still checked.
  await expect.soft(rows(page).filter({ hasText: "since " })).toHaveCount(2);
  await rows(page).filter({ hasText: "Claude" }).click();
  await expect(detail(page).getByRole("heading", { name: "Claude for Sam" })).toBeVisible();
  await expect(detail(page).getByRole("button", { name: /Stop/ })).toHaveCount(0);

  problems.allow(/status of 500|Failed to load resource/);
  await page.route("**/v1/tokens/*", (route) => route.fulfill({ status: 500, contentType: "application/json", body: JSON.stringify({ error: { code: "internal", message: "The server had a problem. Try again." } }) }));
  await rows(page).filter({ hasText: "Codex" }).first().click();
  await detail(page).getByRole("button", { name: "Stop Codex" }).click();
  await dialog(page).getByRole("button", { name: "Stop", exact: true }).click();
  await expect(dialog(page).getByRole("alert")).toHaveText("The server had a problem. Try again.");
  await expect(rows(page)).toHaveCount(3);
});

test("asks only while Activity is open and showing", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "a.md": "a" });
  await signIn();
  let asked = 0;
  page.on("request", (request) => request.url().endsWith("/live") && asked++);
  await page.goto(drive.url("", "activity"));
  await expect.poll(() => asked, later).toBeGreaterThan(1);
  const show = (state) => page.evaluate((state) => {
    Object.defineProperty(document, "visibilityState", { configurable: true, get: () => state });
    document.dispatchEvent(new Event("visibilitychange"));
  }, state);
  await show("hidden");
  await page.waitForTimeout(500);
  let before = asked;
  await page.waitForTimeout(4000);
  expect(asked).toBe(before);
  await show("visible");
  await expect.poll(() => asked).toBeGreaterThan(before);
  await page.getByRole("navigation", { name: "Drive" }).getByRole("link", { name: "Files" }).click();
  await page.waitForTimeout(500);
  before = asked;
  await page.waitForTimeout(4000);
  expect(asked).toBe(before);
});

test("marks what an agent just changed, without moving anything", async ({ page, client, signIn, problems }) => {
  problems.allow(/web-inspector:|Refused to apply a stylesheet/);
  const long = `${"a very long name ".repeat(12)}.md`;
  const drive = await client.drive({ "docs/deep/in.md": "x", "top.md": "top", [long]: "x", "still.md": "s" });
  const codex = await agent(client, drive);
  await signIn();
  await page.clock.install({ time: Date.now() });
  await page.goto(drive.url());
  await expect(link(page, "top.md")).toBeVisible();
  // Not the width of the name: the mark may take a little of a name that is cut off anyway.
  const boxes = () => Promise.all(["docs", "top.md", long].map(async (name) => {
    const { x, y, height } = await link(page, name).boundingBox();
    return [{ x, y, height }, await row(page, name).boundingBox()];
  }));
  const before = await boxes();

  await drive.write("still.md", "changed by a person");
  await codex.write("top.md", "new");
  await codex.write("docs/deep/in.md", "new");
  await codex.write(long, "new");
  for (const name of ["docs", "top.md", long]) {
    await expect(row(page, name).getByTitle("Codex is changing this")).toBeVisible();
  }
  await expect(page.locator(".list .live")).toHaveCount(3);
  await shot(page, `w2-working-files`);
  expect(await boxes()).toEqual(before);
  await page.clock.fastForward(16_000);
  await expect(page.locator(".list .live")).toHaveCount(0);
});

test("a folder shows who last worked anywhere in it", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "docs/deep/in.md": "x", "quiet/q.md": "q" });
  const codex = await agent(client, drive);
  await codex.write("docs/deep/in.md", "by codex");
  await signIn();
  const asked = [];
  page.on("request", (request) => request.url().includes(`${drive.id}/latest?`) && asked.push(request.url()));
  await page.goto(drive.url());
  await expect(row(page, "docs").locator(".actor")).toHaveText("Codex");
  await expect(row(page, "quiet").locator(".actor")).toHaveText("You");
  expect(asked).toHaveLength(1);
  await codex.write("quiet/new.md", "n");
  await expect(row(page, "quiet").locator(".actor")).toHaveText("Codex");
  expect(asked).toHaveLength(1);
});

test("says which work is in a draft, and which came from one", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "a.md": "a" });
  const codex = await agent(client, drive);
  const draft = await client.send("POST", `${drive.base}/drafts`, { name: "rewrite" });
  const inside = `/v1/drives/${draft.id}`;
  const { rev } = await client.send("GET", `${inside}/stat?path=a.md`);
  await codex.send("PUT", `${inside}/files/a.md?base=${rev}`, "better");
  await signIn();
  await page.goto(drive.url("", "activity"));
  await expect(rows(page)).toContainText("Working on a.md");
  await rows(page).click();
  await expect(detail(page).getByText("In the draft rewrite")).toBeVisible();
  await expect(detail(page).getByRole("link", { name: "rewrite" })).toBeVisible();

  const { seq, base } = await client.send("GET", `${inside}/review`);
  await client.send("POST", `${inside}/accept`, { key: crypto.randomUUID(), seq, base });
  await done(page).filter({ hasText: "Changed a.md" }).click();
  await expect(detail(page).getByText("from the draft rewrite")).toBeVisible();
  await page.goto(drive.url("a.md"));
  await toggleHistory(page);
  await expect(history(page).getByText("from the draft rewrite")).toBeVisible();
});
