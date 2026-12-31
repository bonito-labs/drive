import { expect, test, toast } from "./helpers.js";

/** Writes `count` files, then deletes them, a thousand to a commit, in the order of their numbers. */
async function trashed(client, count, folder = "bin") {
  const name = (i) => `${folder}/file-${String(i).padStart(5, "0")}.txt`;
  const drive = await client.drive({ "keep.txt": "here" });
  const content = { size: 1, inline: Buffer.from("x").toString("base64") };
  const revs = [];
  for (let at = 0; at < count; at += 1000) {
    const ops = Array.from({ length: Math.min(1000, count - at) }, (_, i) => ({ kind: "put", path: name(at + i), content }));
    revs.push(...(await drive.commit(ops)).results.map(({ entry }) => entry));
  }
  for (let at = 0; at < count; at += 1000) {
    const ops = revs.slice(at, at + 1000).map((entry) => ({ kind: "delete", id: entry.id, path: entry.path, base: entry.rev }));
    await client.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), deletes: "meant", ops });
  }
  return { drive, name };
}

const grid = (page) => page.getByRole("grid", { name: "Deleted files and folders" });
const rows = (page) => grid(page).getByRole("row");
const entry = (page, name) => rows(page).filter({ hasText: name });
const listed = (page, n) => expect(grid(page)).toHaveAttribute("aria-rowcount", String(n + 1));
const selectAll = async (page) => {
  await grid(page).focus();
  await page.keyboard.press("ControlOrMeta+a");
};

test("the newest deletions come first, and what was put back is not among them", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "old.txt": "1", "back.txt": "2", "new.txt": "3", "stays.txt": "4" });
  const remove = async (path) => {
    const { id, rev } = await drive.stat(path);
    return (await drive.commit([{ kind: "delete", id, path, base: rev }])).results[0].entry;
  };
  await remove("old.txt");
  const back = await remove("back.txt");
  await drive.commit([{ kind: "restore", id: back.id, base: back.rev }]);
  await remove("new.txt");
  // Without the listing, what shows comes from the history alone.
  await page.route("**/entries?*deleted=true*", () => {});
  await signIn();
  await page.goto(drive.url("", "trash"));
  await expect(rows(page)).toHaveCount(3);
  await expect(rows(page).nth(1)).toContainText("new.txt");
  await expect(rows(page).nth(2)).toContainText("old.txt");
});

test("a trash that does not open says so and opens when tried again", async ({ page, client, signIn, problems }) => {
  const { drive } = await trashed(client, 1);
  problems.allow(/status of 500 .*\/(history|entries)\b/);
  await signIn();
  const urls = new RegExp(`${drive.base}/(history|entries)\\b`);
  await page.route(urls, (route) => route.fulfill({ status: 500 }));
  await page.goto(drive.url("", "trash"));
  const failed = page.getByRole("alert").filter({ has: page.getByRole("heading", { name: "The trash did not open" }) });
  await expect(failed).toBeVisible();
  await expect(page.getByRole("searchbox", { name: "Search the trash" })).toHaveCount(0);
  await page.unroute(urls);
  await failed.getByRole("button", { name: "Try again" }).click();
  await expect(entry(page, "file-00000.txt")).toBeVisible();
  await expect(page.getByRole("searchbox", { name: "Search the trash" })).toBeVisible();
});

for (const width of [1280, 640]) {
  test(`two deleted copies of one file are told apart by their times at ${width}px`, async ({ page, client, signIn }) => {
    const drive = await client.drive({ "other.txt": "x" });
    const remove = async (path) => {
      const { id, rev } = await drive.stat(path);
      await drive.commit([{ kind: "delete", id, path, base: rev }]);
    };
    await remove("other.txt");
    for (const text of ["first", "second"]) {
      await drive.write("plan.md", text);
      await remove("plan.md");
      await new Promise((ok) => setTimeout(ok, 1100));
    }
    await page.setViewportSize({ width, height: 800 });
    await signIn();
    await page.goto(drive.url("", "trash"));
    const times = entry(page, "plan.md").locator("time");
    await expect(times).toHaveText([/\d:\d\d:\d\d/, /\d:\d\d:\d\d/]);
    const [second, first] = await times.allTextContents();
    expect(second).not.toBe(first);
    expect(await times.evaluateAll((all) => all.every((time) => time.parentElement.scrollWidth <= time.parentElement.clientWidth))).toBe(true);
    await expect(entry(page, "other.txt").locator("time")).toHaveText("Just now");
  });
}

test("select all and search reach what is not shown", async ({ page, client, signIn }) => {
  const { drive } = await trashed(client, 1200);
  let release;
  const held = new Promise((ok) => (release = ok));
  await page.route("**/entries?*deleted=true*", async (route) => {
    await held;
    await route.continue().catch(() => {});
  });
  await signIn();
  await page.goto(drive.url("", "trash"));
  await expect(rows(page).nth(1)).toContainText("file-");
  await selectAll(page);
  await expect(page.getByText("Selecting everything")).toBeVisible();
  await expect(page.getByRole("button", { name: "Put back", exact: true })).toBeDisabled();
  release();
  await expect(page.getByText("1,200 items selected")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.getByText("1,200 items selected")).toHaveCount(0);
  await listed(page, 1200);

  await page.getByRole("searchbox", { name: "Search the trash" }).fill("FILE-0119");
  await listed(page, 10);
  await expect(rows(page)).toHaveCount(11);
  await selectAll(page);
  await expect(page.getByText("10 items selected")).toBeVisible();
  await page.getByRole("button", { name: "Put back", exact: true }).click();
  await expect(toast(page, "Put back 10 items.")).toBeVisible();
  await expect(page.getByRole("heading", { name: "Nothing in the trash matches" })).toBeVisible();
  await page.getByRole("searchbox", { name: "Search the trash" }).press("Escape");
  await listed(page, 1190);
});

test("10,000 deleted files", async ({ page, client, signIn }, info) => {
  test.setTimeout(120_000);
  const { drive } = await trashed(client, 10_000);
  await signIn();
  // The app is open, as it is for a person. Loading it anew would time how soon the browser asks for the scripts.
  await page.goto(drive.url());
  await expect(page.getByRole("grid").getByRole("link", { name: "keep.txt" })).toBeVisible();
  const times = {};
  const time = async (what, limit, run) => {
    const started = Date.now();
    await run();
    times[what] = Date.now() - started;
    expect(times[what], what).toBeLessThan(limit);
  };
  await time("first rows", 500, async () => {
    await page.getByRole("link", { name: "Trash", exact: true }).click();
    await entry(page, "file-09000.txt").waitFor();
  });
  await time("total known", 5000, () => listed(page, 10_000));
  await time("select one", 500, async () => {
    await entry(page, "file-09000.txt").click();
    await expect(page.getByRole("heading", { name: "file-09000.txt" })).toBeVisible();
  });
  await time("select all", 1000, async () => {
    await selectAll(page);
    await expect(page.getByText("10,000 items selected")).toBeVisible();
  });

  // Only the rows near the screen are made.
  expect(await rows(page).count()).toBeLessThan(200);
  await entry(page, "file-09000.txt").focus();
  await time("scroll to end", 1000, async () => {
    await grid(page).evaluate((el) => { el.scrollTop = el.scrollHeight; });
    // The newest commit holds 9000 to 9999, so the oldest ends at 0999.
    await expect(entry(page, "file-00999.txt")).toBeInViewport();
  });
  await expect(entry(page, "file-09000.txt")).toBeFocused();
  await time("toggle when long", 500, async () => {
    await entry(page, "file-00999.txt").click({ modifiers: [process.platform === "darwin" ? "Meta" : "Control"] });
    await expect(page.getByText("9,999 items selected")).toBeVisible();
  });
  console.log(`${info.project.name} trash of 10,000 (ms): ${JSON.stringify(times)}`);
});

test("put back from the preview of an old deletion", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "note.txt": "words" });
  const { id, rev } = await drive.stat("note.txt");
  await drive.commit([{ kind: "delete", id, path: "note.txt", base: rev }]);
  await signIn();
  await page.goto(drive.url("", "trash"));
  await entry(page, "note.txt").click();
  await expect(page.getByText("words")).toBeVisible();
  await page.getByRole("button", { name: "Put back" }).click();
  await expect(toast(page, "Put back note.txt.")).toBeVisible();
  await expect(page.getByRole("heading", { name: "The trash is empty" })).toBeVisible();
});
