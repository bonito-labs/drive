import { expect, link, rename, row, test } from "./helpers.js";

const selected = (page) => page.getByRole("grid").locator("[aria-selected=true] .cell-name");

test("Delete acts only on the selection, even after deselecting the focused row", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Brief.txt": "keep", "Draft.txt": "keep", "Extra.txt": "remove" });
  await signIn();
  await page.goto(drive.url());
  await expect(page.getByRole("grid")).toBeFocused();
  await page.keyboard.press("Delete");
  await link(page, "Draft.txt").click();
  await page.keyboard.press("Escape");
  await expect(selected(page)).toHaveCount(0);
  await page.keyboard.press("Backspace");
  await link(page, "Extra.txt").click();
  await link(page, "Draft.txt").click({ modifiers: ["Meta"] });
  await link(page, "Draft.txt").click({ modifiers: ["Meta"] });
  await expect(selected(page)).toHaveText(["Extra.txt"]);
  await page.keyboard.press("Delete");
  await expect(link(page, "Extra.txt")).toHaveCount(0);
  expect(await drive.paths()).toEqual(["Brief.txt", "Draft.txt"]);
});

test("Command-Up leaves an empty folder with its name selected", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Projects/Archive/": "" });
  await signIn();
  await page.goto(drive.url("Projects"));
  await row(page, "Archive").dblclick();
  await expect(page.getByText("This folder is empty")).toBeVisible();
  await page.keyboard.press("Meta+ArrowUp");
  await expect(page).toHaveURL(drive.url("Projects"));
  await expect(selected(page)).toHaveText(["Archive"]);
});

test("sorting keeps a range selected and the active end in view", async ({ page, client, signIn }) => {
  const drive = await client.drive(Object.fromEntries(Array.from({ length: 100 }, (_, i) => [`Issue ${i}.txt`, "open"])));
  await signIn();
  await page.goto(drive.url());
  const grid = page.getByRole("grid");
  await expect(grid).toBeFocused();
  await page.keyboard.press("End");
  await page.keyboard.press("Shift+ArrowUp");
  await grid.getByRole("button", { name: "Name" }).click();
  await expect(selected(page)).toHaveText(["Issue 99.txt", "Issue 98.txt"]);
  await expect(link(page, "Issue 98.txt")).toBeInViewport();
});

test("an arrow cancels a pending rename on the previous file", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Brief.txt": "first", "Draft.txt": "second" });
  await signIn();
  await page.goto(drive.url());
  await link(page, "Brief.txt").click();
  await link(page, "Brief.txt").click();
  await page.keyboard.press("ArrowDown");
  await expect(selected(page)).toHaveText(["Draft.txt"]);
  // Wait past the slow-click rename delay.
  await page.waitForTimeout(700);
  await expect(rename(page)).toHaveCount(0);
  await expect(row(page, "Draft.txt")).toBeFocused();
});
