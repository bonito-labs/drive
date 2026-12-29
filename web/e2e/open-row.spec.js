import { expect, row, test } from "./helpers.js";

const current = (page) => page.getByRole("grid", { name: "Files" }).locator('[role="row"][aria-current="true"]');

async function preview(page, name, selected) {
  await expect(page.locator(".split-detail").getByRole("heading", { name, exact: true })).toBeVisible();
  await expect(current(page)).toHaveCount(1);
  await expect(current(page).getByRole("link", { name, exact: true })).toBeVisible();
  await expect(current(page)).toHaveAttribute("aria-selected", String(selected));
}

test("the current row follows the preview without selecting the folder's README", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Archive/": "", "Notes.txt": "Notes", "README.md": "# Welcome" });
  await signIn();
  await page.goto(drive.url());
  await preview(page, "README.md", false);
  await expect(page.getByRole("row", { selected: true })).toHaveCount(0);
  await page.keyboard.press("Delete");
  await page.keyboard.press("ArrowDown");
  await preview(page, "Archive", true);
  await page.keyboard.press("Shift+ArrowDown");
  await expect(page.getByText("2 items selected")).toBeVisible();
  await expect(current(page)).toHaveCount(0);
  await page.keyboard.press("Escape");
  await preview(page, "README.md", false);
  await row(page, "Notes.txt").dblclick();
  await expect(page).toHaveURL(drive.url("Notes.txt"));
  await page.goBack();
  await preview(page, "Notes.txt", true);
  expect(await drive.read("README.md")).toBe("# Welcome");
});

test("only a real preview marks the current row, including after resize", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "README/": "", "Notes.txt": "Notes" });
  await signIn();
  await page.goto(drive.url());
  await expect(page.getByRole("heading", { name: "Recently changed" })).toBeVisible();
  await expect(current(page)).toHaveCount(0);
  await drive.write("Readme.txt", "Welcome");
  await preview(page, "Readme.txt", false);
  await page.setViewportSize({ width: 640, height: 844 });
  await preview(page, "Readme.txt", false);
});
