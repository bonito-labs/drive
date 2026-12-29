import { dialog, expect, link, rename, row, test, toast } from "./helpers.js";

async function move(drive, path, to) {
  const { id, rev } = await drive.stat(path);
  await drive.commit([{ kind: "move", id, path, base: rev, to }]);
}

async function startRename(page, drive) {
  await page.goto(drive.url());
  await row(page, "a.txt").focus();
  await page.keyboard.press("F2");
  await rename(page).fill("mine.txt");
}

async function expectWarningOnEnter(page, name) {
  await page.keyboard.press("Enter");
  await expect(toast(page, `Someone just renamed this to ${name}`)).toBeVisible();
  await expect(rename(page)).toHaveValue("mine.txt");
  await expect(rename(page)).toBeFocused();
}

async function openRenameDialog(page, drive) {
  await page.goto(drive.url("a.txt"));
  await page.getByRole("button", { name: "More actions" }).click();
  await page.getByRole("menuitem", { name: "Rename" }).click();
  const field = dialog(page).getByRole("textbox", { name: "Name" });
  await field.fill("mine.txt");
  return field;
}

test("a rename can be confirmed before the list catches up, keeping a content edit", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 409 .*\/commits$/);
  const drive = await client.drive({ "a.txt": "original" });
  await signIn();
  const hold = Promise.withResolvers();
  await page.route(`**${drive.base}/changes?*`, async (route) => {
    await hold.promise;
    await route.continue();
  });
  try {
    await startRename(page, drive);
    await move(drive, "a.txt", "theirs.txt");
    await expectWarningOnEnter(page, "theirs.txt");
    await expect(rename(page)).toHaveAccessibleName("New name for a.txt");
    await drive.write("theirs.txt", "new contents");
    await page.keyboard.press("Enter");
    await expect(rename(page)).toHaveCount(0);
  } finally {
    hold.resolve();
  }
  await expect(link(page, "mine.txt")).toBeVisible();
  expect(await drive.read("mine.txt")).toBe("new contents");
});

test("a rename warning only covers the name it showed, even when the list is ahead", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 409 .*\/commits$/);
  const drive = await client.drive({ "a.txt": "original" });
  await signIn();
  await startRename(page, drive);
  await move(drive, "a.txt", "first.txt");
  await page.route("**/commits", async (route) => {
    const response = await route.fetch();
    await move(drive, "first.txt", "second.txt");
    await expect(rename(page)).toHaveAccessibleName("New name for second.txt");
    await route.fulfill({ response });
  }, { times: 1 });
  await expectWarningOnEnter(page, "first.txt");
  await expectWarningOnEnter(page, "second.txt");
  expect(await drive.paths()).toEqual(["second.txt"]);
  await page.keyboard.press("Enter");
  await expect(link(page, "mine.txt")).toBeVisible();
});

test("the file dialog warns again when someone renames the file after the first warning", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 409 .*\/commits$/);
  const drive = await client.drive({ "a.txt": "original" });
  const original = await drive.stat("a.txt");
  await signIn();
  const field = await openRenameDialog(page, drive);
  for (const [from, to] of [["a.txt", "first.txt"], ["first.txt", "second.txt"]]) {
    await move(drive, from, to);
    await field.press("Enter");
    await expect(dialog(page).getByRole("alert")).toContainText(`Someone just renamed this to ${to}`);
    await expect(field).toBeFocused();
    await expect(field).toHaveValue("mine.txt");
    await expect(page).toHaveURL(drive.url(to));
    await expect(page.locator(".reading-bar")).toContainText(to);
  }
  expect(await drive.paths()).toEqual(["second.txt"]);
  await field.press("Enter");
  await expect(dialog(page)).toHaveCount(0);
  expect((await drive.stat("mine.txt")).id).toBe(original.id);
});

test("a rename cannot follow a move to another folder or touch a replacement", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 409 .*\/commits$/);
  const drive = await client.drive({ "a.txt": "original", "Other/": "" });
  await signIn();
  const field = await openRenameDialog(page, drive);
  await move(drive, "a.txt", "Other/a.txt");
  await drive.write("a.txt", "replacement");
  await field.press("Enter");
  await expect(dialog(page).getByRole("alert")).toContainText("another folder");
  await expect(field).toBeFocused();
  expect(await drive.read("Other/a.txt")).toBe("original");
  expect(await drive.read("a.txt")).toBe("replacement");
});
