import { expect, test, toast } from "./helpers.js";

const grid = (page) => page.getByRole("grid", { name: "Deleted files and folders" });
const row = (page, file) => grid(page).getByRole("row").filter({ hasText: file });
const button = (page, name) => page.getByRole("button", { name, exact: true });
const search = (page) => page.getByRole("searchbox", { name: "Search the trash" });

async function remove(drive, path) {
  const { id, rev } = await drive.stat(path);
  return (await drive.commit([{ kind: "delete", id, base: rev }])).results[0].entry;
}

async function setup({ client, page, signIn }, width) {
  const drive = await client.drive({ "plan.md": "first", "plans.txt": "second", "keep.txt": "other" });
  const a = await remove(drive, "plan.md");
  const b = await remove(drive, "plans.txt");
  const other = await remove(drive, "keep.txt");
  await page.setViewportSize({ width, height: 568 });
  await signIn();
  await page.goto(drive.url("", "trash"));
  await expect(row(page, "plan.md")).toBeVisible();
  return { drive, a, b, other };
}

test("put back only the two selected deletions", async ({ page, client, signIn }) => {
  const { drive, a, other } = await setup({ client, page, signIn }, 640);
  await row(page, "plan.md").click();
  await row(page, "keep.txt").click({ modifiers: ["ControlOrMeta"] });
  await expect(page.getByText("2 items selected")).toBeVisible();
  await expect(button(page, "Put back")).toBeInViewport({ ratio: 1 });
  await button(page, "Put back").click();
  const notice = toast(page, "Put back 2 items.");
  await expect(notice).toBeVisible();
  await expect(row(page, "plans.txt")).toBeVisible();
  expect(await drive.paths()).toEqual(["keep.txt", "plan.md"]);
  expect((await drive.stat("plan.md")).id).toBe(a.id);
  expect((await drive.stat("keep.txt")).id).toBe(other.id);
  await notice.getByRole("button", { name: "Undo" }).click();
  await expect(grid(page)).toHaveAttribute("aria-rowcount", "4");
  expect(await drive.paths()).toEqual([]);
});

test("Select all applies to the visible search and clearing it returns to the rest of Trash", async ({ page, client, signIn }) => {
  const { drive } = await setup({ client, page, signIn }, 640);
  await search(page).fill("plan");
  await expect(grid(page)).toHaveAttribute("aria-rowcount", "3");
  await grid(page).press("ControlOrMeta+a");
  await expect(grid(page).getByRole("row", { selected: true })).toHaveCount(2);
  await page.keyboard.press("Escape");
  await expect(button(page, "Put back")).toHaveCount(0);
  await grid(page).press("ControlOrMeta+a");
  await button(page, "Put back").click();
  await expect(button(page, "Clear search")).toBeVisible();
  await button(page, "Clear search").click();
  await expect(search(page)).toBeFocused();
  await expect(row(page, "keep.txt")).toBeVisible();
  expect(await drive.paths()).toEqual(["plan.md", "plans.txt"]);
});

test("a new deletion of the same file no longer belongs to an earlier selection", async ({ page, client, signIn }) => {
  const { drive, a } = await setup({ client, page, signIn }, 1080);
  await row(page, "plan.md").click();
  await row(page, "plans.txt").click({ modifiers: ["ControlOrMeta"] });
  await expect(page.getByText("2 items selected")).toBeVisible();
  await drive.commit([{ kind: "restore", id: a.id, base: a.rev }]);
  await drive.write("plan.md", "a different version");
  const newer = await remove(drive, "plan.md");
  expect(newer.id).toBe(a.id);
  await expect(grid(page).getByRole("row").nth(1)).toContainText("plan.md");
  await expect(row(page, "plan.md")).toHaveAttribute("aria-selected", "false");
  await expect(row(page, "plans.txt")).toHaveAttribute("aria-selected", "true");
  await button(page, "Put back").click();
  await expect(toast(page, "Put back plans.txt.")).toBeVisible();
  expect(await drive.paths()).toEqual(["plans.txt"]);
  await row(page, "plan.md").click();
  await expect(page.locator(".file-body").getByText("a different version")).toBeVisible();
});

test("an empty search can be cleared without a second empty pane", async ({ page, client, signIn }) => {
  await setup({ client, page, signIn }, 1024);
  await search(page).fill("nonexistent");
  await expect(button(page, "Clear search")).toBeVisible();
  await expect(page.getByRole("separator", { name: "Width of the list" })).toHaveCount(0);
  await button(page, "Clear search").press("Enter");
  await expect(search(page)).toBeFocused();
  await expect(search(page)).toHaveValue("");
  await search(page).press("ArrowDown");
  await expect(row(page, "keep.txt")).toBeFocused();
  await expect(page.locator(".file-body .code")).toHaveText("other");
});

for (const selectAll of [false, true]) {
  test(`later deletions stay out of ${selectAll ? "Select all" : "a hand-picked set"} as the list finishes loading`, async ({ page, client, signIn }) => {
    const held = Promise.withResolvers();
    await page.route("**/entries?*deleted=true*", (route) => held.resolve(route), { times: 1 });
    const { drive } = await setup({ client, page, signIn }, 640);
    const route = await held.promise;
    const putBack = button(page, "Put back");
    if (selectAll) {
      await grid(page).press("ControlOrMeta+a");
      await expect(putBack).toBeDisabled();
    } else {
      for (const name of ["plan.md", "plans.txt", "keep.txt"]) await row(page, name).click({ modifiers: ["ControlOrMeta"] });
      await expect(putBack).toBeEnabled();
    }
    await drive.write("latest.txt", "leave it");
    await remove(drive, "latest.txt");
    await expect(row(page, "latest.txt")).toBeVisible();
    await route.continue();
    await expect(putBack).toBeEnabled();
    await expect(row(page, "latest.txt")).toHaveAttribute("aria-selected", "false");
    await putBack.click();
    await expect(toast(page, "Put back 3 items.")).toBeVisible();
    expect(await drive.paths()).toEqual(["keep.txt", "plan.md", "plans.txt"]);
  });
}

test("Escape clears an extended selection without restoring files", async ({ page, client, signIn }) => {
  const { drive } = await setup({ client, page, signIn }, 640);
  await search(page).press("ArrowDown");
  await expect(row(page, "keep.txt")).toBeFocused();
  await page.keyboard.press("Shift+ArrowDown");
  await expect(row(page, "plans.txt")).toBeFocused();
  await expect(grid(page).getByRole("row", { selected: true })).toHaveCount(2);
  await page.keyboard.press("Escape");
  await expect(grid(page).getByRole("row", { selected: true })).toHaveCount(0);
  await row(page, "plans.txt").click();
  await expect(page.locator(".file-body .code")).toHaveText("second");
  expect(await drive.paths()).toEqual([]);
});
