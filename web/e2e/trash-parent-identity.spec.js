import { expect, test, toast } from "./helpers.js";

const grid = (page) => page.getByRole("grid", { name: "Deleted files and folders" });
const putBack = (page) => page.getByRole("button", { name: "Put back", exact: true });

async function remove(drive, path) {
  const { id, rev, kind } = await drive.stat(path);
  const base = kind === "folder" ? (await drive.client.send("GET", drive.base)).seq : rev;
  return (await drive.commit([{ kind: "delete", id, path, base }])).results[0].entry;
}

async function restoreBoth(page) {
  await expect(grid(page)).toHaveAttribute("aria-rowcount", "3");
  await grid(page).focus();
  await page.keyboard.press("ControlOrMeta+a");
  await expect(page.getByText("2 items selected")).toBeVisible();
  await putBack(page).click();
  await expect(page.getByRole("heading", { name: "The trash is empty" })).toBeVisible();
}

for (const replaced of [false, true]) {
  test(`restoring just a file leaves its deleted folder alone when the old path is ${replaced ? "taken" : "free"}`, async ({ page, client, signIn, problems }) => {
    problems.allow(/status of 404 .*\/stat\?/, /status of 409 .*\/commits/);
    const drive = await client.drive({ "plans/notes.txt": "original notes", "plans/keep.txt": "original sibling" });
    const file = await remove(drive, "plans/notes.txt");
    const folder = await remove(drive, "plans");
    if (replaced) await drive.write("plans/current.txt", "new owner");
    const before = (await client.send("GET", drive.base)).seq;

    await signIn();
    await page.goto(drive.url("", "trash"));
    await grid(page).getByRole("row").filter({ hasText: "notes.txt" }).click();
    await expect(page.getByText("original notes")).toBeVisible();
    await putBack(page).click();
    await expect(page.locator(".toast").first()).toBeVisible();
    expect(await drive.paths()).toEqual(replaced ? ["plans/", "plans/current.txt"] : []);
    expect((await client.send("GET", drive.base)).seq).toBe(before);
    await expect(toast(page, /(?:put back|restore).*(?:folder|plans).*first/i)).toBeVisible();

    await restoreBoth(page);
    const path = replaced ? "plans 2" : "plans";
    expect((await drive.stat(path)).id).toBe(folder.id);
    expect(await drive.stat(`${path}/notes.txt`)).toMatchObject({ id: file.id, parent: folder.id });
    expect(await drive.read(`${path}/notes.txt`)).toBe("original notes");
    expect(await drive.read(`${path}/keep.txt`)).toBe("original sibling");
    if (replaced) expect(await drive.read("plans/current.txt")).toBe("new owner");
  });
}

test("a deleted file follows its moved parent even when the folder that took its name was also deleted", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 409 .*\/commits/);
  const drive = await client.drive({ "plans/notes.txt": "original notes", "plans/keep.txt": "original sibling" });
  const file = await remove(drive, "plans/notes.txt");
  const original = await drive.stat("plans");
  await drive.commit([{ kind: "move", id: original.id, base: original.rev, to: "archive" }]);
  await drive.write("plans/later.txt", "second folder");
  const second = await remove(drive, "plans");
  await drive.write("plans/current.txt", "third folder");
  const current = await drive.stat("plans");

  await signIn();
  await page.goto(drive.url("", "trash"));
  await restoreBoth(page);
  await expect(toast(page, "Restored to archive.")).toBeVisible();
  expect(await drive.paths()).toEqual([
    "archive/", "archive/keep.txt", "archive/notes.txt", "plans 2/", "plans 2/later.txt", "plans/", "plans/current.txt",
  ]);
  expect(await drive.stat("archive/notes.txt")).toMatchObject({ id: file.id, parent: original.id });
  expect((await drive.stat("plans 2")).id).toBe(second.id);
  expect((await drive.stat("plans")).id).toBe(current.id);
  expect(await drive.read("archive/notes.txt")).toBe("original notes");
  expect(await drive.read("archive/keep.txt")).toBe("original sibling");
  expect(await drive.read("plans 2/later.txt")).toBe("second folder");
  expect(await drive.read("plans/current.txt")).toBe("third folder");
});

test("what was in a folder follows it to its new name, not into the folder that took its place", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 409 .*\/commits/);
  const drive = await client.drive({ "plans/a.txt": "old a", "plans/b.txt": "old b", "plans/sub/c.txt": "old c", "plans/sub/d.txt": "old d" });

  await remove(drive, "plans/a.txt");
  await remove(drive, "plans/sub/c.txt");
  await remove(drive, "plans");
  await drive.write("plans/a.txt", "new a");
  await drive.write("plans/e.txt", "new e");
  await remove(drive, "plans/e.txt");
  await signIn();
  await page.goto(drive.url("", "trash"));
  await expect(grid(page)).toHaveAttribute("aria-rowcount", "5");
  await grid(page).focus();
  await page.keyboard.press("ControlOrMeta+a");
  await putBack(page).click();
  const back = toast(page, "Put back 4 items. 1 item got a new name because the old one was taken.");
  await expect(back).toBeVisible();
  expect(await drive.paths()).toEqual(["plans 2/", "plans 2/a.txt", "plans 2/b.txt", "plans 2/sub/", "plans 2/sub/c.txt", "plans 2/sub/d.txt", "plans/", "plans/a.txt", "plans/e.txt"]);
  expect(await drive.read("plans/a.txt")).toBe("new a");
  expect(await drive.read("plans 2/a.txt")).toBe("old a");
  await back.getByRole("button", { name: "Undo" }).click();
  await expect(grid(page)).toHaveAttribute("aria-rowcount", "5");
  expect(await drive.paths()).toEqual(["plans/", "plans/a.txt"]);
});
