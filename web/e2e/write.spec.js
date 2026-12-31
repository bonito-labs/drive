import { dialog, encodePath, expect, link, test, toast } from "./helpers.js";

const LINES = "one\ntwo\nthree\nfour\nfive\n";
const box = (page) => page.getByRole("textbox", { name: /^Text of / });
const button = (page, name) => page.getByRole("button", { name, exact: true });
const notice = (page, text) => page.locator(".notice").filter({ hasText: text });
const save = (page) => button(page, "Save").click();
const saved = (page) => expect(page.getByRole("status").filter({ hasText: /^Saved$/ })).toBeVisible();

const rawBytes = async (drive, path) => Buffer.from(await (await fetch(`${drive.client.url}${drive.base}/files/${encodePath(path)}`, {
  headers: { Authorization: `Bearer ${drive.client.token}` },
})).arrayBuffer());

/** Every text the file and its copies have ever held. */
async function everything(drive) {
  const get = (path) => drive.client.send("GET", `${drive.base}${path}`);
  const { entries } = await get("/entries?recursive=true");
  const out = [];
  for (const entry of entries) {
    const { changes } = await get(`/history?id=${entry.id}`);
    for (const change of changes) {
      if (!change.entry.deleted) out.push(await rawText(drive, entry.path, change.entry.rev));
    }
  }
  return out;
}

const rawText = async (drive, path, rev) => (await fetch(`${drive.client.url}${drive.base}/files/${encodePath(path)}?rev=${rev}`, {
  headers: { Authorization: `Bearer ${drive.client.token}` },
})).text();

test.describe("editing", () => {
  let drive;
  test.beforeEach(async ({ client, signIn }) => {
    drive = await client.drive({
      "plan.txt": LINES, "notes.md": "# Notes\n\nfirst\n", "win.txt": "﻿a\r\nb\r\nc", "blob.txt": "a\0b", "empty.md": "",
    });
    await signIn();
  });

  const edit = async (page, name = "plan.txt") => {
    await page.goto(drive.url(name));
    await button(page, "Edit").click();
    await expect(box(page)).toBeFocused();
  };

  test("edit, save with the button and the keyboard, and be done", async ({ page }) => {
    await page.goto(drive.url("plan.txt"));
    await expect(page.locator(".code")).toBeVisible();
    await page.keyboard.press("ControlOrMeta+e");
    await expect(box(page)).toBeFocused();
    await expect(box(page)).toHaveValue(LINES);
    expect(await box(page).evaluate((el) => [el.selectionStart, el.selectionEnd])).toEqual([0, 0]);
    await expect(button(page, "Save")).toBeDisabled();
    await page.keyboard.type("zero ");
    await save(page);
    await saved(page);
    await expect(button(page, "Save")).toBeDisabled();
    expect(await drive.read("plan.txt")).toBe(`zero ${LINES}`);
    await box(page).press("End");
    await page.keyboard.type("!");
    await page.keyboard.press("ControlOrMeta+s");
    await expect.poll(() => drive.read("plan.txt")).toContain("!");
    await button(page, "Done").click();
    await expect(button(page, "Edit")).toBeFocused();
    await expect(page.locator(".toast")).toHaveCount(0);
  });

  test("Markdown shows what is typed", async ({ page }) => {
    await edit(page, "notes.md");
    await box(page).fill("# Typed here\n\n<img src=x onerror=alert(1)>\n");
    await button(page, "Preview").click();
    await expect(page.getByRole("heading", { name: "Typed here" })).toBeVisible();
    await button(page, "Write").click();
    await expect(box(page)).toHaveValue(/Typed here/);
  });

  test("another change at another place is put together", async ({ page }) => {
    await edit(page);
    // Nothing typed yet, so the text follows.
    await drive.write("plan.txt", LINES.replace("five", "FIVE"));
    await expect(box(page)).toHaveValue(/FIVE/);
    await box(page).fill((await box(page).inputValue()).replace("one", "ONE"));
    await drive.write("plan.txt", LINES.replace("five", "FIVE").replace("three", "THREE"));
    await expect(notice(page, "A newer version was saved.")).toBeVisible();
    await notice(page, "A newer version").getByRole("button", { name: "See what changed" }).click();
    await expect(dialog(page)).toContainText("THREE");
    await expect(dialog(page).locator(".diff.words")).toBeVisible();
    await dialog(page).getByRole("button", { name: "Close" }).click();
    await box(page).evaluate((el) => el.setSelectionRange(8, 8));
    await save(page);
    await expect(notice(page, "also changed this file. Both changes are in it now.")).toBeVisible();
    const both = "ONE\ntwo\nTHREE\nfour\nFIVE\n";
    await expect(box(page)).toHaveValue(both);
    expect(await box(page).evaluate((el) => el.selectionStart)).toBe(8);
    expect(await drive.read("plan.txt")).toBe(both);
  });

  test("typing while a merging save is on its way is kept and merged by the next one", async ({ page }) => {
    await edit(page);
    await box(page).fill(LINES.replace("one", "ONE"));
    await drive.write("plan.txt", LINES.replace("five", "FIVE"));
    let release;
    const held = new Promise((resolve) => { release = resolve; });
    await page.route("**/commits", async (route) => { await held; await route.continue(); });
    await save(page);
    await box(page).fill(LINES.replace("one", "ONE").replace("three", "3"));
    release();
    await expect(notice(page, "Save again to put your latest words in with theirs.")).toBeVisible();
    await expect(box(page)).toHaveValue("ONE\ntwo\n3\nfour\nfive\n");
    await page.unroute("**/commits");
    await save(page);
    await expect(box(page)).toHaveValue("ONE\ntwo\n3\nfour\nFIVE\n");
    expect(await drive.read("plan.txt")).toBe("ONE\ntwo\n3\nfour\nFIVE\n");
  });

  const clash = async (page, problems) => {
    problems.allow(/status of 409/);
    await edit(page);
    await box(page).fill(LINES.replace("two", "mine"));
    await drive.write("plan.txt", LINES.replace("two", "theirs"));
    await save(page);
    await expect(notice(page, "Not saved. Both changed line 2.")).toBeVisible();
    await expect(box(page)).toHaveValue(/mine/);
  };
  const MINE = LINES.replace("two", "mine");
  const THEIRS = LINES.replace("two", "theirs");

  const compare = async (page) => {
    await button(page, "Compare").click();
    const sheet = dialog(page);
    await expect(sheet).toContainText("Your draft");
    await expect(sheet).toContainText("theirs");
    await expect(sheet).toContainText("mine");
    return sheet;
  };

  test("the same line: compare, then use saved and undo", async ({ page, problems }) => {
    await clash(page, problems);
    await compare(page);
    await dialog(page).getByRole("button", { name: "Close" }).click();
    await expect(button(page, "Compare")).toBeFocused();
    await expect(box(page)).toHaveValue(MINE);
    await button(await compare(page), "Use saved").click();
    await expect(box(page)).toHaveValue(THEIRS);
    await toast(page, "discarded").getByRole("button", { name: "Undo" }).click();
    await expect(box(page)).toHaveValue(MINE);
    await expect(button(page, "Save")).toBeEnabled();
    // Undone after more typing, both texts are still to be had.
    await save(page);
    await button(await compare(page), "Use saved").click();
    await expect(box(page)).toHaveValue(THEIRS);
    await box(page).fill("typed afterwards\n");
    await toast(page, "discarded").getByRole("button", { name: "Undo" }).click();
    await expect(box(page)).toHaveValue(MINE);
    await button(page, "Keep draft").click();
    const texts = await page.evaluate(() => Object.keys(localStorage).filter((key) => key.startsWith("bonito.draft:")).map((key) => JSON.parse(localStorage[key]).text));
    expect(texts).toContain(MINE);
    expect(texts).toContain("typed afterwards\n");
  });

  test("the same line: keep both", async ({ page, problems }) => {
    await clash(page, problems);
    await button(await compare(page), "Keep both").click();
    await expect(box(page)).toHaveValue(THEIRS);
    await expect(toast(page, "Yours is saved as").getByRole("button", { name: "See both" })).toBeVisible();
    expect(await everything(drive)).toEqual(expect.arrayContaining([MINE, THEIRS]));
    expect(await drive.paths()).toEqual(expect.arrayContaining([expect.stringMatching(/^plan \(conflict .*\)\.txt$/)]));
  });

  test("the same line: use mine", async ({ page, problems }) => {
    await clash(page, problems);
    await button(await compare(page), "Use mine").click();
    await saved(page);
    expect(await drive.read("plan.txt")).toBe(MINE);
    expect(await everything(drive)).toContain(THEIRS);
  });

  test("a conflict leaves the text in reach in a narrow window", async ({ page, problems }) => {
    await page.setViewportSize({ width: 640, height: 540 });
    await clash(page, problems);
    for (const width of [640, 740, 900]) {
      await page.setViewportSize({ width, height: 640 });
      await expect(button(page, "Use mine")).toHaveCount(0);
      await expect(button(page, "Compare")).toBeInViewport();
      expect((await box(page).boundingBox()).y).toBeLessThan(214);
      const sheet = await compare(page);
      for (const name of ["Use saved", "Use mine", "Keep both"]) await expect(button(sheet, name)).toBeInViewport();
      expect(await sheet.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
      await page.keyboard.press("Escape");
      await expect(sheet).toHaveCount(0);
    }
    expect(await drive.read("plan.txt")).toBe(THEIRS);
  });

  test("one Escape closes Compare however long it was open", async ({ page, problems }) => {
    await clash(page, problems);
    await button(page, "Compare").press("Enter");
    const sheet = dialog(page);
    await expect(button(sheet, "Close")).toBeFocused();
    // Longer than a hint needs to appear.
    await page.waitForTimeout(1000);
    await page.keyboard.press("Escape");
    await expect(sheet).toHaveCount(0);
  });

  test("Use mine applies only to the version shown in Compare", async ({ page, problems }) => {
    await clash(page, problems);
    const sheet = await compare(page);
    const next = THEIRS.replace("five", "newer line");
    let once = true;
    await page.route("**/commits", async (route) => {
      if (once) {
        once = false;
        await drive.write("plan.txt", next);
      }
      await route.continue();
    });
    await button(sheet, "Use mine").click();
    await expect(notice(page, "changed again")).toBeVisible();
    await expect(box(page)).toHaveValue(MINE);
    expect(await drive.read("plan.txt")).toBe(next);
    await expect(await compare(page)).toContainText("newer line");
  });

  test("Use saved keeps the draft if a newer edit arrives during the choice", async ({ page, problems }) => {
    await clash(page, problems);
    const sheet = await compare(page);
    const next = THEIRS.replace("five", "newer line");
    await page.route("**/stat?id=*", async (route) => {
      await drive.write("plan.txt", next);
      await route.continue();
    }, { times: 1 });
    await button(sheet, "Use saved").click();
    await expect(toast(page, "not discarded")).toBeVisible();
    await expect(box(page)).toHaveValue(MINE);
    expect(await drive.read("plan.txt")).toBe(next);
    await expect(await compare(page)).toContainText("newer line");
  });

  test("leaving keeps the changes, and they can be continued or discarded", async ({ page }) => {
    await edit(page);
    await box(page).fill("left behind\n");
    await page.locator(".crumb").first().click();
    await expect(toast(page, "Your changes to plan.txt are kept in this browser.")).toBeVisible();
    await toast(page, "are kept").getByRole("button", { name: "Go back" }).click();
    await expect(box(page)).toHaveValue("left behind\n");
    await button(page, "Keep draft").click();
    await expect(notice(page, "Unsaved draft")).toBeVisible();
    await expect(page.locator(".toast")).toHaveCount(0);
    await button(page, "Continue").click();
    await expect(box(page)).toHaveValue("left behind\n");
    await button(page, "Keep draft").click();
    await button(page, "Discard").click();
    await expect(notice(page, "Unsaved draft")).toHaveCount(0);
    await toast(page, "discarded").getByRole("button", { name: "Undo" }).click();
    await expect(notice(page, "Unsaved draft")).toBeVisible();
    await page.goto(drive.url("plan.txt"));
    await button(page, "Edit").click();
    await expect(box(page)).toHaveValue("left behind\n");
    expect(await drive.read("plan.txt")).toBe(LINES);
  });

  test("a reload right after typing loses nothing", async ({ page }) => {
    await edit(page);
    await box(page).fill("typed just now\n");
    await page.reload();
    await expect(box(page)).toHaveValue("typed just now\n");
    await expect(notice(page, "Unsaved draft")).toBeVisible();
    await button(page, "Discard").click();
    await expect(box(page)).toHaveValue(LINES);
    await toast(page, "discarded").getByRole("button", { name: "Undo" }).click();
    await expect(box(page)).toHaveValue("typed just now\n");
  });

  test("a rename by someone else keeps the text and the editor", async ({ page }) => {
    await edit(page);
    await box(page).fill("mid sentence");
    const entry = await drive.stat("plan.txt");
    await drive.commit([{ kind: "move", id: entry.id, base: entry.rev, to: "renamed.txt" }]);
    await expect(page).toHaveURL(`${drive.url("renamed.txt")}?edit=1`);
    await expect(box(page)).toHaveValue("mid sentence");
    await save(page);
    await saved(page);
    expect(await drive.read("renamed.txt")).toBe("mid sentence");
    await expect(page.locator(".notice")).toHaveCount(0);
  });

  test("a change of one line leaves every other byte", async ({ page }) => {
    await edit(page, "win.txt");
    await box(page).fill("a\nB\nc");
    await save(page);
    await saved(page);
    expect(await rawBytes(drive, "win.txt")).toEqual(Buffer.from("﻿a\r\nB\r\nc"));
  });

  test("the server is gone while saving, then back", async ({ page, problems }) => {
    problems.allow(/ERR_FAILED|access control|Failed to load|internet|blocked/i);
    await edit(page);
    await box(page).fill("offline words\n");
    await page.route("**/commits", (route) => route.abort());
    await save(page);
    await expect(notice(page, "Not saved. The server does not answer. Your text is kept here.")).toBeVisible({ timeout: 15_000 });
    await expect(box(page)).toHaveValue("offline words\n");
    await expect(button(page, "Save")).toBeEnabled();
    await page.unroute("**/commits");
    await save(page);
    await saved(page);
    expect(await drive.read("plan.txt")).toBe("offline words\n");
  });

  test("a save whose answer was lost does not clash with itself", async ({ page, problems }) => {
    problems.allow(/ERR_FAILED|access control|Failed to load|internet|blocked/i);
    await edit(page);
    await box(page).fill("arrived\n");
    await page.route("**/commits", async (route) => { await route.fetch(); await route.abort(); });
    await save(page);
    await expect.poll(() => drive.read("plan.txt")).toBe("arrived\n");
    await box(page).fill("arrived and more\n");
    await expect(button(page, "Save")).toBeEnabled({ timeout: 15_000 });
    await page.unroute("**/commits");
    await save(page);
    await saved(page);
    expect(await drive.read("plan.txt")).toBe("arrived and more\n");
  });

  test("a file moved to the trash comes back with a save", async ({ page }) => {
    await edit(page);
    await box(page).fill("still writing\n");
    const entry = await drive.stat("plan.txt");
    await drive.commit([{ kind: "delete", id: entry.id, base: entry.rev }]);
    await expect(notice(page, "This file was moved to the trash. Saving puts it back.")).toBeVisible();
    await save(page);
    await saved(page);
    expect(await drive.read("plan.txt")).toBe("still writing\n");
    await expect(notice(page, "trash")).toHaveCount(0);
  });

  test("two tabs keep both texts", async ({ page, context }) => {
    await edit(page);
    await box(page).fill("first tab\n");
    await expect.poll(() => page.evaluate(() => JSON.stringify(localStorage))).toContain("first tab");
    const other = await context.newPage();
    await other.goto(drive.url("plan.txt"));
    await button(other, "Edit").click();
    await expect(box(other)).toHaveValue("first tab\n");
    await box(other).fill("second tab\n");
    await expect(notice(page, "typed in another tab")).toBeVisible();
    await expect(box(page)).toHaveValue("first tab\n");
    await page.close();
    await other.reload();
    await expect(box(other)).toHaveValue("second tab\n");
  });

  test("a tab whose draft another tab dropped stores its text again when it leaves", async ({ page, context }) => {
    await edit(page);
    await box(page).fill("only on the first screen\n");
    await expect.poll(() => page.evaluate(() => JSON.stringify(localStorage))).toContain("first screen");
    const other = await context.newPage();
    await other.goto(drive.url("plan.txt"));
    await button(other, "Edit").click();
    await button(other, "Discard").click();
    await expect(box(other)).toHaveValue(LINES);
    await other.close();
    await page.reload();
    await expect(box(page)).toHaveValue("only on the first screen\n");
  });

  test("a browser that stores nothing says so and asks before leaving", async ({ page }) => {
    await edit(page);
    await page.evaluate(() => { Storage.prototype.setItem = () => { throw new Error("full"); }; });
    await box(page).fill("nowhere to keep this\n");
    await expect(notice(page, "This browser cannot keep unsaved changes. Save before you leave.")).toBeVisible();
    await expect(button(page, "Keep draft")).toHaveCount(0);
    await expect(button(page, "Close")).toBeVisible();
    const asked = () => page.evaluate(() => !window.dispatchEvent(new Event("beforeunload", { cancelable: true })));
    expect(await asked()).toBe(true);
    await page.locator(".crumb").first().click();
    expect(await asked()).toBe(true);
    await toast(page, "only held until you close this page").getByRole("button", { name: "Go back" }).click();
    await expect(box(page)).toHaveValue("nowhere to keep this\n");
    await save(page);
    await saved(page);
    expect(await asked()).toBe(false);
  });

  test("a new note opens ready to type", async ({ page }) => {
    await page.goto(drive.url());
    await button(page, "New").click();
    await page.getByRole("menuitem", { name: "New note…" }).click();
    await expect(dialog(page).getByLabel("Name")).toHaveValue("Untitled.md");
    expect(await dialog(page).getByLabel("Name").evaluate((el) => [el.selectionStart, el.selectionEnd])).toEqual([0, 8]);
    await dialog(page).getByLabel("Name").fill("a/b");
    await button(page, "Create note").click();
    await expect(dialog(page).getByRole("alert")).toContainText("slash");
    await expect(dialog(page).getByLabel("Name")).toBeFocused();
    await dialog(page).getByLabel("Name").fill("");
    await page.keyboard.type("ideas.md");
    await button(page, "Create note").click();
    await expect(box(page)).toBeFocused();
    await expect(page).toHaveURL(`${drive.url("ideas.md")}?edit=1`);
    await page.keyboard.type("an idea");
    await save(page);
    await saved(page);
    expect(await drive.read("ideas.md")).toBe("an idea");
    await page.locator(".crumb").first().click();
    await button(page, "New").click();
    await page.getByRole("menuitem", { name: "New note…" }).click();
    await dialog(page).getByLabel("Name").fill("empty");
    await button(page, "Create note").click();
    await expect(dialog(page).getByRole("alert")).toContainText("already");
  });

  test("an empty file offers Edit and a binary one never does", async ({ page }) => {
    await page.goto(drive.url("empty.md"));
    await expect(page.getByRole("heading", { name: "This file is empty" })).toBeVisible();
    await expect(button(page, "Edit")).toBeVisible();
    await page.goto(drive.url("blob.txt"));
    await expect(page.getByRole("heading", { name: "No preview for this kind of file" })).toBeVisible();
    await expect(button(page, "Edit")).toHaveCount(0);
    await expect(link(page, "blob.txt")).toHaveCount(0);
  });

  test("keeps the desktop editor and save controls at the minimum window width", async ({ page }) => {
    await page.setViewportSize({ width: 640, height: 400 });
    await edit(page, "notes.md");
    await box(page).fill("# Notes\n\nnarrow");
    for (const name of ["Keep draft", "Save"]) await expect(button(page, name)).toBeInViewport();
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(640);
    expect(await box(page).evaluate((el) => getComputedStyle(el).fontSize)).toBe("14px");
  });
});

test("a viewer sees no Edit", async ({ page, client, problems }) => {
  problems.allow(/status of 401/);
  const drive = await client.drive({ "plan.md": "# Plan" });
  const { url } = await client.send("POST", `${drive.base}/invites`, { role: "viewer" });
  await page.goto(url);
  await page.getByLabel("Your name").fill("Vic Hale");
  await button(page, "Join").click();
  await expect(link(page, "plan.md")).toBeVisible();
  await page.goto(`${drive.url("plan.md")}?edit=1`);
  await expect(page.locator(".prose")).toBeVisible();
  await button(page, "More actions").click();
  await expect(page.getByRole("menuitem", { name: "Download" })).toBeVisible();
  await page.keyboard.press("Escape");
  await page.keyboard.press("ControlOrMeta+e");
  await expect(button(page, "Edit")).toHaveCount(0);
  await expect(box(page)).toHaveCount(0);
});
