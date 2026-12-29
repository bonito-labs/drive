import { expect, test, toast } from "./helpers.js";

const grid = (page) => page.getByRole("grid", { name: "Deleted files and folders" });
const rows = (page) => grid(page).getByRole("row");
const putBack = (page) => page.getByRole("button", { name: "Put back", exact: true });
const removeIn = (drive) => async (path) => {
  const { id, rev, kind } = await drive.stat(path);
  const base = kind === "folder" ? (await drive.client.send("GET", drive.base)).seq : rev;
  return (await drive.commit([{ kind: "delete", id, path, base }])).results[0].entry;
};

for (const width of [1100, 640]) {
  test(`putting files back one after another needs only the keyboard at ${width}px`, async ({ page, client, signIn }) => {
    const drive = await client.drive({ "one.txt": "1", "two.txt": "2", "three.txt": "3" });
    const remove = removeIn(drive);
    for (const name of ["one.txt", "two.txt", "three.txt"]) await remove(name);
    await page.setViewportSize({ width, height: 720 });
    await signIn();
    await page.goto(drive.url("", "trash"));
    await rows(page).filter({ hasText: "three.txt" }).focus();
    await page.keyboard.press("ArrowDown");
    await putBack(page).focus();
    await page.keyboard.press("Enter");
    await expect(toast(page, "Put back three.txt.")).toBeVisible();
    await expect(rows(page).filter({ hasText: "two.txt" })).toBeFocused();
  });
}

test("putting back a middle item in a narrow window keeps the next row in reach", async ({ page, client, signIn }) => {
  const names = Array.from({ length: 32 }, (_, i) => `report-${String(i).padStart(2, "0")}.txt`);
  const drive = await client.drive(Object.fromEntries(names.map((name) => [name, "Notes"])));
  const { entries } = await client.send("GET", `${drive.base}/entries`);
  await drive.commit(entries.map(({ id, rev }) => ({ kind: "delete", id, base: rev })));

  await page.setViewportSize({ width: 640, height: 720 });
  await signIn();
  await page.goto(drive.url("", "trash"));
  const grid = page.getByRole("grid", { name: "Deleted files and folders" });
  await expect(grid).toHaveAttribute("aria-rowcount", String(names.length + 1));
  await grid.focus();
  await page.keyboard.type("report-20");
  await expect(grid.getByRole("row").filter({ hasText: "report-20.txt" })).toBeFocused();
  const back = page.getByRole("button", { name: "Put back", exact: true });
  await back.focus();
  await page.keyboard.press("Enter");
  await expect(toast(page, "Put back report-20.txt.")).toBeVisible();
  const following = grid.getByRole("row").filter({ hasText: "report-21.txt" });
  await expect(following).toBeFocused();
  await expect(following).toBeInViewport();
  expect(await following.evaluate((row) => {
    const box = row.getBoundingClientRect();
    return row.contains(document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2));
  })).toBe(true);
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { name: "report-21.txt" })).toBeVisible();
  expect(await drive.paths()).toEqual(["report-20.txt"]);
});
