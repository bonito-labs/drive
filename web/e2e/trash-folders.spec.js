import { expect, test } from "./helpers.js";

const grid = (page) => page.getByRole("grid", { name: "Deleted files and folders" });
const rows = (page) => grid(page).getByRole("row");
const removeIn = (drive) => async (path) => {
  const { id, rev, kind } = await drive.stat(path);
  const base = kind === "folder" ? (await drive.client.send("GET", drive.base)).seq : rev;
  return (await drive.commit([{ kind: "delete", id, path, base }])).results[0].entry;
};

test("a deleted folder says what was in it", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "plans/budget.txt": "1", "plans/sub/deep.txt": "2", "bare/": "" });
  const remove = removeIn(drive);
  await remove("plans");
  await remove("bare");
  await drive.write("plans/other.txt", "3");
  await signIn();
  await page.goto(drive.url("", "trash"));
  await rows(page).filter({ hasText: "plans" }).click();
  await expect(page.getByRole("list", { name: "In this folder" }).getByRole("listitem")).toHaveText(["budget.txt", "sub"]);
  await rows(page).filter({ hasText: "bare" }).click();
  await expect(page.getByRole("heading", { name: "This folder is empty" })).toBeVisible();
});

for (const width of [1100, 700, 640]) {
  test(`files of the same name show where they differ at ${width}px`, async ({ page, client, signIn }) => {
    const folder = (year) => `Clients/Northwind Trading Company/Quarterly reports/${year}`;
    const drive = await client.drive({ [`${folder(2025)}/plan.md`]: "one", [`${folder(2026)}/plan.md`]: "two" });
    const remove = removeIn(drive);
    await remove(`${folder(2025)}/plan.md`);
    await remove(`${folder(2026)}/plan.md`);
    await page.setViewportSize({ width, height: 720 });
    await signIn();
    await page.goto(drive.url("", "trash"));
    for (const year of ["2025", "2026"]) {
      const place = rows(page).filter({ hasText: "plan.md" }).locator("bdi", { hasText: year });
      await expect(place).toHaveCount(1);
      await expect(place.locator("..")).toHaveAttribute("title", folder(year));
      expect(await place.evaluate((el) => {
        const box = el.closest(".under, .cell").getBoundingClientRect();
        return el.getBoundingClientRect().right <= box.right;
      })).toBe(true);
    }
  });
}

for (const width of [640, 1280]) {
  test(`the title of a deleted file stays beside Put back and level with the list title at ${width}px`, async ({ page, client, signIn }) => {
    const drive = await client.drive({ "Old/Price sheet.txt": "79" });
    await removeIn(drive)("Old/Price sheet.txt");
    await page.setViewportSize({ width, height: 700 });
    await signIn();
    await page.goto(drive.url("", "trash"));
    await rows(page).filter({ hasText: "Price sheet.txt" }).click();
    await expect(page.getByText("You deleted it")).toBeVisible();
    const middle = (locator) => locator.evaluate((el) => {
      const box = el.getBoundingClientRect();
      return box.top + box.height / 2;
    });
    const list = await middle(page.locator(".split-list .bar-title"));
    expect(Math.abs(await middle(page.locator(".split-detail .bar-title")) - list)).toBeLessThan(1.1);
    expect(Math.abs(await middle(page.getByRole("button", { name: "Put back" })) - list)).toBeLessThan(1.1);
  });
}

test("a folder preview excludes a child trashed separately in the same change", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Notes/first.txt": "First", "Notes/second.txt": "Second" });
  const folder = await drive.stat("Notes");
  const file = await drive.stat("Notes/first.txt");
  const { seq } = await client.send("GET", drive.base);
  await drive.commit([{ kind: "delete", id: file.id, base: file.rev }, { kind: "delete", id: folder.id, base: seq }]);
  await signIn();
  await page.goto(drive.url("", "trash"));
  const grid = page.getByRole("grid", { name: "Deleted files and folders" });
  await grid.getByRole("row").filter({ has: page.getByText("Notes", { exact: true }) }).filter({ hasNotText: "first.txt" }).click();
  const inside = page.getByRole("list", { name: "In this folder" });
  await expect(inside).toBeVisible();
  expect(await inside.getByRole("listitem").allTextContents()).toEqual(["second.txt"]);
  await page.getByRole("button", { name: "Put back", exact: true }).click();
  await expect(grid).toHaveAttribute("aria-rowcount", "2");
  await expect(grid).toContainText("first.txt");
  expect(await drive.paths()).toEqual(["Notes/", "Notes/second.txt"]);
  expect(await drive.read("Notes/second.txt")).toBe("Second");
});

test("a long name wraps and the folder discloses entries beyond the first 100", async ({ page, client, signIn }) => {
  const files = Array.from({ length: 102 }, (_, i) => [`Notes/${String(i).padStart(3, "0")}-${"a".repeat(74)}.txt`, "A"]);
  const drive = await client.drive(Object.fromEntries(files));
  await removeIn(drive)("Notes");
  await page.setViewportSize({ width: 640, height: 568 });
  await signIn();
  await page.goto(drive.url("", "trash"));
  await rows(page).filter({ hasText: "Notes" }).click();
  const list = page.getByRole("list", { name: "In this folder" });
  await expect(list.getByRole("listitem")).toHaveCount(101);
  await expect(list.getByRole("listitem").last()).toHaveText("And more");
  await list.getByRole("listitem").last().scrollIntoViewIfNeeded();
  await expect(page.getByRole("button", { name: "Put back" })).toBeInViewport();
  expect(await page.locator(".file-body").evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  expect(await list.locator("bdi").first().evaluate((el) => {
    const line = parseFloat(getComputedStyle(el).lineHeight);
    return el.clientHeight > line * 2 && el.scrollWidth <= el.clientWidth;
  })).toBe(true);
});
