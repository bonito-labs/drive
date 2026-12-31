import { Client, Drive, drivesNav, expect, forgive, test, toast } from "./helpers.js";

const content = (bytes) => ({ size: Buffer.byteLength(bytes), inline: Buffer.from(bytes).toString("base64") });
const lines = (...words) => `${words.join("\n")}\n`;
const FILES = { "plan.md": lines("one", "two", "three"), "old.txt": "goes away\n", "notes/a.txt": "stays\n" };

/** An agent with a token for the drive, and a draft of it that it works in. */
async function agentDraft(client, drive, name = "rewrite intro", label = "Codex") {
  const { secret } = await client.send("POST", "/v1/tokens", { label, kind: "agent", grants: [{ drive: drive.id, write: true }] });
  const bot = new Client({ url: client.url, token: secret });
  const { id } = await bot.send("POST", `${drive.base}/drafts`, { name });
  const work = new Drive(bot, id, name);
  work.move = async (from, to) => {
    const entry = await work.stat(from);
    return work.commit([{ kind: "move", id: entry.id, base: entry.rev, to }]);
  };
  work.remove = async (path) => {
    const entry = await work.stat(path);
    const base = entry.kind === "folder" ? (await bot.send("GET", `${work.base}/review`)).seq : entry.rev;
    return work.commit([{ kind: "delete", id: entry.id, base }]);
  };
  return work;
}

/** One change of each kind: plan.md edited, new.txt added, a.txt moved, old.txt deleted. */
async function fourChanges(client) {
  const drive = await client.drive(FILES);
  const work = await agentDraft(client, drive);
  await work.write("plan.md", lines("one", "TWO", "three"));
  await work.write("new.txt", "hello\n");
  await work.move("notes/a.txt", "notes/b.txt");
  await work.remove("old.txt");
  return { drive, work };
}

const state = async (drive) => Object.fromEntries(await Promise.all(
  (await drive.paths()).filter((path) => !path.endsWith("/")).map(async (path) => [path, await drive.read(path)])));
const AFTER = { "plan.md": lines("one", "TWO", "three"), "new.txt": "hello\n", "notes/b.txt": "stays\n" };

const reviewURL = (drive, work) => drive.url(work?.id ?? "", "drafts");
const needsURL = (drive) => drive.url("", "needs");
const section = (page, name) => page.locator(".change").filter({ has: page.locator(".change-name b", { hasText: new RegExp(`^${name}$`) }) });
const button = (page, name) => page.getByRole("button", { name, exact: true });
const count = (page) => page.locator(".choose-all [role=status]");
const choose = (page, path) => page.getByRole("checkbox", { name: `Choose ${path}`, exact: true });
const waits = (page) => page.getByRole("link", { name: /^Needs you/ });
const rows = (page) => page.getByRole("grid", { name: "Needs you" }).getByRole("row").filter({ has: page.locator(".name") });
const nothing = (page) => page.getByRole("heading", { name: "Nothing needs you" });
/** What reaches past the window, unless it is cut off with an ellipsis. */
const past = () => [...document.querySelectorAll("main *")].filter((el) => {
  for (let node = el; node; node = node.parentElement) if (getComputedStyle(node).textOverflow === "ellipsis") return false;
  return el.getBoundingClientRect().right > innerWidth + 1 && !el.closest(".offscreen");
}).slice(0, 5).map((el) => el.outerHTML.slice(0, 120));
const noSideways = (page) => page.evaluate(() => {
  const main = document.querySelector("main");
  return main.scrollWidth <= main.clientWidth && document.documentElement.scrollWidth <= innerWidth;
});

test.describe("drafts", () => {
  test("what waits leads to the review, everything is accepted, and undone", async ({ page, client, signIn }) => {
    const { drive, work } = await fourChanges(client);
    await signIn();
    await page.goto(drive.url());
    await expect(waits(page)).toContainText("1");
    await waits(page).click();
    await expect(rows(page)).toHaveText([/rewrite intro.*Codex.*4 changes/]);
    await expect(page).toHaveURL(needsURL(drive));

    await expect(count(page)).toHaveText("4 changes");
    const about = page.locator(".review .bar-about p");
    await expect(about).toContainText("Codex wrote it");
    await expect(about.locator(".actor")).toHaveAttribute("title", "Codex, for you");
    await expect(page.locator(".change-word")).toHaveText(["New", "Moved", "Deleted", "Changed"]);
    await expect(page.locator(".change-toggle [data-kind]:visible")).toHaveCount(4);
    await expect(section(page, "plan.md").locator(".change-counts")).toHaveText("+1 −1");
    await expect(section(page, "plan.md").locator(".line.add")).toContainText("TWO");
    await expect(section(page, "new.txt").locator(".line.add")).toContainText("hello");
    await expect(section(page, "old.txt").locator(".line.del")).toContainText("goes away");
    await expect(section(page, "b.txt")).toContainText("Moved from notes/a.txt");

    await button(page, "Accept all").click();
    await expect(toast(page, "4 changes accepted.")).toBeVisible();
    await expect(page).toHaveURL(needsURL(drive));
    expect(await state(drive)).toEqual(AFTER);
    await expect(nothing(page)).toBeVisible();

    await toast(page, "4 changes accepted.").getByRole("button", { name: "Undo" }).click();
    await expect(toast(page, "Undone.")).toBeVisible();
    expect(await state(drive)).toEqual(FILES);
  });

  test("a deleted folder says how many files go with it", async ({ page, client, signIn }) => {
    const drive = await client.drive({ "old/sub/a.txt": "a", "old/sub/b.txt": "b", "old/kept.txt": "kept", "single.txt": "s" });
    const work = await agentDraft(client, drive);
    await work.move("old/kept.txt", "kept.txt");
    await work.remove("old");
    await work.remove("single.txt");
    await signIn();
    await page.goto(reviewURL(drive, work));
    await expect(section(page, "old").locator(".change-counts")).toHaveText("2 files");
    await expect(section(page, "old").locator(".change-note")).toHaveText("The folder is deleted with 2 files in it.");
    const summary = page.locator(".choose-all");
    await expect(summary).toContainText("3 changes· deletes 3 files");
    await choose(page, "old").uncheck();
    await expect(summary).toContainText("2 of 3 chosen· 1 deletion");
  });

  test("some are accepted, then the rest", async ({ page, client, signIn }) => {
    const { drive, work } = await fourChanges(client);
    await signIn();
    await page.goto(reviewURL(drive, work));
    await choose(page, "old.txt").uncheck();
    await choose(page, "plan.md").uncheck();
    await expect(count(page)).toHaveText("2 of 4 chosen");
    await expect(page.getByRole("checkbox", { name: "Choose all" })).toHaveJSProperty("indeterminate", true);
    await button(page, "Accept 2").click();
    await expect(toast(page, "2 changes accepted.")).toBeVisible();
    expect(await state(drive)).toEqual({ "plan.md": FILES["plan.md"], "old.txt": FILES["old.txt"], "new.txt": "hello\n", "notes/b.txt": "stays\n" });

    await page.goto(reviewURL(drive, work));
    await expect(count(page)).toHaveText("2 changes");
    await button(page, "Accept all").click();
    await expect(toast(page, "2 changes accepted.").last()).toBeVisible();
    await expect.poll(() => state(drive)).toEqual(AFTER);
  });

  test("what cannot be accepted stays on the page with its reason", async ({ page, client, signIn }) => {
    const drive = await client.drive({ "notes/a.txt": "stays\n" });
    const work = await agentDraft(client, drive);
    await work.move("notes/a.txt", "a.txt");
    await work.remove("notes");
    await signIn();
    await page.goto(reviewURL(drive, work));
    await choose(page, "a.txt").uncheck();
    await button(page, "Accept 1").click();
    await expect(page.getByText("1 change was not accepted.")).toBeVisible();
    await expect(section(page, "notes").locator(".change-reason")).toContainText("moved out of it");
    await expect(page).toHaveURL(reviewURL(drive, work));
    await expect(count(page)).toHaveText("1 of 2 chosen");
    expect(await drive.paths()).toEqual(["notes/", "notes/a.txt"]);
  });

  for (const [side, kept] of [["draft", "from the draft"], ["drive", "from the drive"]]) {
    test(`a conflict is settled with the ${side}'s`, async ({ page, client, signIn }) => {
      const drive = await client.drive({ "plan.md": "first\n" });
      const work = await agentDraft(client, drive);
      await work.write("plan.md", "from the draft\n");
      await work.write("other.txt", "x\n");
      await drive.write("plan.md", "from the drive\n");
      await signIn();
      await page.goto(reviewURL(drive, work));

      const plan = section(page, "plan.md");
      await expect(choose(page, "plan.md")).toBeDisabled();
      await expect(choose(page, "plan.md")).not.toBeChecked();
      await expect(count(page)).toHaveText("1 of 2 chosen");
      await expect(plan.locator(".change-reason")).toBeVisible();
      await expect(plan.locator(".line.del")).toContainText("from the drive");
      await expect(plan.locator(".line.add")).toContainText("from the draft");
      await expect(page.getByRole("button", { name: "Edit" })).toHaveCount(0);

      await plan.getByRole("button", { name: `Use the ${side}'s` }).click();
      if (side === "draft") {
        await expect(choose(page, "plan.md")).toBeChecked();
        await expect(count(page)).toHaveText("2 changes");
      } else {
        await expect(count(page)).toHaveText("1 change");
      }
      expect(await work.read("plan.md")).toBe(`${kept}\n`);
      expect(await work.paths()).toEqual(["other.txt", "plan.md"]);
      await button(page, side === "draft" ? "Accept all" : "Accept change").click();
      await expect(toast(page, "accepted.")).toBeVisible();
      expect(await state(drive)).toEqual({ "plan.md": `${kept}\n`, "other.txt": "x\n" });
    });
  }

  test("a live folder round trip keeps only the unchanged choice, including a trip to Trash and back", async ({ page, client, signIn }) => {
    await page.setViewportSize({ width: 640, height: 844 });
    const files = { "notes/edit.txt": "original\n", "notes/keep.txt": "old\n", "notes/skip.txt": "left alone\n" };
    const drive = await client.drive(files);
    const work = await agentDraft(client, drive);
    for (const path of Object.keys(files)) await work.write(path, "first draft\n");
    const keep = await work.stat("notes/keep.txt");
    await signIn();
    await page.goto(needsURL(drive));
    await rows(page).click();
    await choose(page, "notes/skip.txt").uncheck();

    await work.move("notes", "away");
    await work.write("away/edit.txt", "second draft\n");
    await work.move("away", "notes");
    await button(page, "Show the new one").press("Enter");
    await expect(section(page, "edit.txt").locator(".line.add")).toContainText("second draft");
    await expect(count(page)).toHaveText("1 of 3 chosen");
    await expect(choose(page, "notes/keep.txt")).toBeChecked();
    await expect(choose(page, "notes/edit.txt")).not.toBeChecked();
    await expect(choose(page, "notes/skip.txt")).not.toBeChecked();

    await page.getByRole("link", { name: "Trash", exact: true }).click();
    await page.goBack();
    const accepted = page.waitForResponse(client.url + work.base + "/accept");
    await button(page, "Accept 1").click();
    const reply = await accepted;
    expect(reply.request().postDataJSON().only).toEqual([keep.id]);
    expect((await reply.json()).accepted).toBe(1);
    expect(await state(drive)).toEqual({ ...files, "notes/keep.txt": "first draft\n" });
    expect(await work.read("notes/edit.txt")).toBe("second draft\n");
  });

  test("Choose all after resolving a conflict covers only those versions until chosen again", async ({ page, client, signIn }) => {
    const drive = await client.drive({ "notes/a.txt": "old\n", "plan.md": "original\n" });
    const work = await agentDraft(client, drive);
    await work.write("notes/a.txt", "moved\n");
    await work.write("plan.md", "draft\n");
    await work.write("new.txt", "first\n");
    await drive.write("plan.md", "drive\n");
    const child = await work.stat("notes/a.txt");
    const first = await work.stat("new.txt");
    await signIn();
    await page.goto(reviewURL(drive, work));
    await button(page, "Use the draft's").press("Enter");
    await expect(count(page)).toHaveText("3 changes");
    await choose(page, "all").uncheck();
    await choose(page, "all").check();

    await work.move("notes", "away");
    await work.remove("new.txt");
    await work.write("new.txt", "replacement\n");
    expect(await work.stat("away/a.txt")).toMatchObject({ id: child.id, rev: child.rev });
    expect((await work.stat("new.txt")).id).not.toBe(first.id);
    await button(page, "Show the new one").click();
    await expect(count(page)).toHaveText("1 of 4 chosen");
    await expect(choose(page, "plan.md")).toBeChecked();
    for (const path of ["away", "away/a.txt", "new.txt"]) await expect(choose(page, path)).not.toBeChecked();
    await expect(choose(page, "all")).toHaveJSProperty("indeterminate", true);
    await choose(page, "all").check();
    const accepted = page.waitForResponse(client.url + work.base + "/accept");
    await button(page, "Accept all").click();
    const reply = await accepted;
    expect(reply.request().postDataJSON().only).toBeUndefined();
    expect((await reply.json()).accepted).toBe(4);
    expect(await state(drive)).toEqual({ "away/a.txt": "moved\n", "new.txt": "replacement\n", "plan.md": "draft\n" });
  });

  test("what moves under the reader is offered, not swapped, and the choice is kept", async ({ page, client, signIn }) => {
    const { drive, work } = await fourChanges(client);
    await signIn();
    await page.goto(reviewURL(drive, work));
    await choose(page, "old.txt").uncheck();
    await expect(section(page, "new.txt").locator(".line.add")).toContainText("hello");

    // Something that has nothing to do with the draft says nothing.
    await drive.write("unrelated.txt", "u\n");
    await page.waitForTimeout(1500);
    await expect(page.getByText("This draft changed.")).toHaveCount(0);

    await work.write("new.txt", "hello again\n");
    await drive.write("plan.md", lines("zero", "one", "two", "three"));
    await expect(page.getByText("This draft changed.")).toBeVisible();
    await expect(section(page, "new.txt").locator(".line.add")).not.toContainText("again");
    await button(page, "Show the new one").click();
    await expect(section(page, "new.txt").locator(".line.add")).toContainText("hello again");
    await expect(choose(page, "old.txt")).not.toBeChecked();
    await expect(count(page)).toHaveText("1 of 4 chosen");
    await expect(choose(page, "notes/b.txt")).toBeChecked();
    await choose(page, "new.txt").check();
    await choose(page, "plan.md").check();
    await expect(count(page)).toHaveText("3 of 4 chosen");
    await button(page, "Accept 3").click();
    await expect(toast(page, "3 changes accepted.")).toBeVisible();
    expect(await drive.read("plan.md")).toBe(lines("zero", "one", "TWO", "three"));
    expect(await drive.read("old.txt")).toBe("goes away\n");
  });

  test("an accept of something old is refused and the new one offered", async ({ page, client, signIn, problems }) => {
    problems.allow(/status of 409 .*\/accept$/);
    const { drive, work } = await fourChanges(client);
    await signIn();
    // Without the streams the page cannot know beforehand.
    await page.route("**/{events,changes}?*", (route) => route.abort());
    problems.allow(/\/(events|changes)\?/, /net::ERR_FAILED|Blocked by|due to access control/);
    await page.goto(reviewURL(drive, work));
    await choose(page, "old.txt").uncheck();
    await work.write("new.txt", "changed since\n");
    await button(page, "Accept 3").click();
    await expect(page.getByText("This draft changed.")).toBeVisible();
    expect(await state(drive)).toEqual(FILES);
    await button(page, "Show the new one").click();
    await expect(section(page, "new.txt").locator(".line.add")).toContainText("changed since");
    await expect(choose(page, "new.txt")).not.toBeChecked();
    await choose(page, "new.txt").check();
    await button(page, "Accept 3").click();
    await expect(toast(page, "3 changes accepted.")).toBeVisible();
    expect(await drive.read("new.txt")).toBe("changed since\n");
  });

  test("a double click accepts once, and a lost answer is asked for again with the same key", async ({ page, client, signIn, problems }) => {
    problems.allow(/\/accept/, /Failed to load resource/);
    const { drive, work } = await fourChanges(client);
    await signIn();
    const keys = [];
    await page.route("**/accept", async (route) => {
      keys.push(route.request().postDataJSON().key);
      const answer = await route.fetch();
      if (keys.length === 1) return route.abort();
      await new Promise((resolve) => setTimeout(resolve, 1500));
      return route.fulfill({ response: answer });
    });
    await page.goto(reviewURL(drive, work));
    await button(page, "Accept all").dblclick();
    await expect(toast(page, "4 changes accepted.")).toBeVisible();
    await expect(page).toHaveURL(needsURL(drive));
    expect(keys).toHaveLength(2);
    expect(keys[1]).toBe(keys[0]);
    expect(await state(drive)).toEqual(AFTER);
    await expect(page.locator(".toast")).toHaveCount(1);
  });

  test("drop, take it back, drop again and bring back from the list", async ({ page, client, signIn, problems }) => {
    problems.allow(/status of 404 .*\/(review|changes|events|drop|manifest|history|blocks)/);
    const { drive, work } = await fourChanges(client);
    await signIn();
    await page.goto(reviewURL(drive, work));
    await button(page, "Discard").click();
    await expect(toast(page, "Discarded.")).toBeVisible();
    await expect(rows(page)).toHaveText([/rewrite intro/]);
    await expect(page.getByRole("gridcell", { name: "Discarded drafts" })).toBeVisible();
    await expect(waits(page).locator("b")).toHaveCount(0);
    await toast(page, "Discarded.").getByRole("button", { name: "Undo" }).click();
    await expect(count(page)).toHaveText("4 changes");

    await button(page, "Discard").click();
    await expect(page.getByRole("gridcell", { name: "Discarded drafts" })).toBeVisible();
    await rows(page).filter({ hasText: "rewrite intro" }).click();
    await button(page, "Bring back rewrite intro").click();
    await expect(toast(page, "Brought back.")).toBeVisible();
    await expect(count(page)).toHaveText("4 changes");
    expect(await state(drive)).toEqual(FILES);
  });

  test("three drafts wait, and the list shows each", async ({ page, client, signIn }) => {
    const drive = await client.drive({ "docs/a.txt": "a\n" });
    for (const name of ["first", "second", "third"]) await (await agentDraft(client, drive, name, `Bot ${name}`)).write(`${name}.txt`, name);
    await agentDraft(client, drive, "untouched");
    await signIn();
    await page.goto(drive.url());
    await expect(waits(page).getByLabel("3 waiting")).toBeVisible();
    await waits(page).click();
    await expect(rows(page)).toHaveCount(3);
    await expect(page.getByText("untouched")).toHaveCount(0);
  });

  test("one who may only read sees the review without anything to press", async ({ page, client, problems }) => {
    const { drive, work } = await fourChanges(client);
    const { url } = await client.send("POST", `${drive.base}/invites`, { role: "viewer" });
    await page.goto(url);
    await page.getByLabel("Your name").fill("Vic");
    await page.getByRole("button", { name: /^Join/ }).click();
    await expect(drivesNav(page)).toBeVisible();
    forgive(problems);
    await expect(waits(page)).toHaveCount(0);
    await page.goto(reviewURL(drive, work));
    await expect(page.locator(".change")).toHaveCount(4);
    await expect(section(page, "plan.md").locator(".line.add")).toContainText("TWO");
    await expect(page.getByRole("checkbox")).toHaveCount(0);
    for (const name of ["Discard", "Accept all"]) await expect(button(page, name)).toHaveCount(0);
    await work.write("new.txt", "again\n");
    await drive.write("plan.md", "for the reader\n");
    await expect(page.getByText("This draft changed.")).toBeVisible();
  });

  test("keyboard only", async ({ page, client, signIn, browserName }) => {
    const { drive, work } = await fourChanges(client);
    await signIn();
    await page.goto(reviewURL(drive, work));
    await expect(count(page)).toHaveText("4 changes");
    const tab = browserName === "webkit" ? "Alt+Tab" : "Tab";
    const reach = async (target) => {
      for (let i = 0; i < 80; i++) {
        if (await target.evaluate((el) => el === document.activeElement)) return;
        await page.keyboard.press(tab);
      }
      throw new Error("not reachable with Tab");
    };
    const toggle = section(page, "plan.md").locator(".change-toggle");
    await reach(choose(page, "plan.md"));
    await page.keyboard.press("Space");
    await expect(count(page)).toHaveText("3 of 4 chosen");
    await reach(toggle);
    // The changes open one after another. Enter before that would open this one instead.
    await expect(toggle).toHaveAttribute("aria-expanded", "true");
    await page.keyboard.press("Enter");
    await expect(toggle).toHaveAttribute("aria-expanded", "false");
    await page.keyboard.press("Enter");
    await expect(section(page, "plan.md").locator(".line.add")).toBeVisible();
    await page.goto(reviewURL(drive, work));
    await expect(count(page)).toHaveText("4 changes");
    await reach(button(page, "Accept all"));
    await page.keyboard.press("Enter");
    await expect(toast(page, "4 changes accepted.")).toBeVisible();
    expect(await state(drive)).toEqual(AFTER);
  });

  test("2,000 changes are paged, and all means all", async ({ page, client, signIn }) => {
    test.slow();
    const drive = await client.drive({});
    const work = await agentDraft(client, drive);
    const ops = Array.from({ length: 2000 }, (_, i) => ({ kind: "put", path: `f${String(i).padStart(4, "0")}.txt`, content: content(`${i}\n`) }));
    await work.commit(ops.slice(0, 1000));
    await work.commit(ops.slice(1000));
    await signIn();
    await page.goto(reviewURL(drive, work));
    await expect(count(page)).toHaveText("2,000 changes");
    await expect(page.locator(".change")).toHaveCount(100);
    await expect(page.locator(".change-body")).toHaveCount(20);
    await button(page, "Show more").click();
    await expect(page.locator(".change")).toHaveCount(200);
    await choose(page, "f0000.txt").uncheck();
    await expect(count(page)).toHaveText("1,999 of 2,000 chosen");
    await page.getByRole("checkbox", { name: "Choose all" }).check();
    const sent = page.waitForRequest("**/accept");
    await button(page, "Accept all").click();
    expect((await sent).postDataJSON().only).toBeUndefined();
    await expect(toast(page, "2,000 changes accepted.")).toBeVisible();
  });

  test("the first ones open until the screen is full", async ({ page, client, signIn }) => {
    const long = lines(...Array.from({ length: 120 }, (_, i) => `line ${i}`));
    const drive = await client.drive({});
    const work = await agentDraft(client, drive);
    for (const name of ["a", "b", "c", "d"]) await work.write(`${name}.txt`, long);
    await signIn();
    await page.goto(reviewURL(drive, work));
    await expect(section(page, "b.txt").locator(".line").first()).toBeVisible();
    await page.waitForTimeout(500);
    await expect(page.locator(".change-body")).toHaveCount(2);
    await section(page, "d.txt").locator(".change-toggle").click();
    await expect(section(page, "d.txt").locator(".change-counts")).toHaveText("+120 −0");
  });

  test("pictures before and after, other files by size, names as text", async ({ page, client, signIn }) => {
    const pixel = (color) => Buffer.from(color, "base64");
    const red = pixel("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFBQIAX8jx0gAAAABJRU5ErkJggg==");
    const blue = pixel("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==");
    const hostile = "<img src=x onerror=alert(1)>.txt";
    const drive = await client.drive({});
    await drive.commit([{ kind: "put", path: "photo.png", content: content(red) }]);
    const work = await agentDraft(client, drive, "<b>bold", "<i>Bot</i>");
    const rev = (await work.stat("photo.png")).rev;
    await work.client.send("PUT", `${work.base}/files/photo.png?base=${rev}`, blue);
    await work.write("data.zip", "PK");
    await work.commit([{ kind: "put", path: hostile, content: content("<script>alert(2)</script>\n") }]);
    await signIn();
    await page.goto(reviewURL(drive, work));
    const photo = section(page, "photo.png");
    await expect(photo.getByRole("img", { name: "Before: photo.png" })).toHaveJSProperty("naturalWidth", 1);
    await expect(photo.getByRole("img", { name: "After: photo.png" })).toHaveJSProperty("naturalWidth", 1);
    const [before, after] = await Promise.all((await photo.locator("figure").all()).map((figure) => figure.boundingBox()));
    expect(after.y).toBe(before.y);
    await expect(section(page, "data.zip")).toContainText("A new file of 2 bytes. It is not text");
    await expect(page.locator(".change-name b", { hasText: "<img src=x onerror=alert(1)>" })).toBeVisible();
    await expect(page.locator(".review img[src='x'], .review script, .review i")).toHaveCount(0);
    await page.setViewportSize({ width: 640, height: 780 });
    await expect(rows(page)).toBeVisible();
    await expect(photo.getByRole("img", { name: "After: photo.png" })).toBeVisible();
    expect(await page.evaluate(past)).toEqual([]);
  });

  test("640 px wide, nothing scrolls sideways", async ({ page, client, signIn }) => {
    const folder = "a folder with a very long name that goes on/and on and on";
    const file = `${"unbroken".repeat(12)}.md`;
    const drive = await client.drive({ [`${folder}/${file}`]: "x\n" });
    const work = await agentDraft(client, drive, "n".repeat(60), "A".repeat(50));
    await work.write(`${folder}/${file}`, `${"long".repeat(200)}\n`);
    await signIn();
    await page.setViewportSize({ width: 640, height: 780 });
    for (const [url, shows] of [[drive.url(), ".list .row"], [drive.url("", "drafts"), ".list .row"], [reviewURL(drive, work), ".line.add"]]) {
      await page.goto(url);
      await expect(page.locator(shows).first()).toBeVisible();
      expect(await page.evaluate(past), url).toEqual([]);
      expect(await noSideways(page), url).toBe(true);
    }
  });
});
