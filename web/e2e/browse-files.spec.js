import { expect, link, row, test } from "./helpers.js";

const files = (page) => page.getByRole("grid", { name: "Files" });
const look = (page) => page.getByRole("dialog", { name: /^Quick look at / });
const button = (where, name) => where.getByRole("button", { name, exact: true });
const item = (page, name) => page.getByRole("menuitem", { name });

async function actions(page, name) {
  const target = row(page, name);
  await target.hover();
  await button(target, "Actions for " + name).click();
}

test("browse the folder in Quick Look without first selecting a file", async ({ page, signIn, client }) => {
  const drive = await client.drive({ "Artwork/label.txt": "Proof", "b.txt": "Second", "c.txt": "Last" });
  await signIn();
  await page.goto(drive.url());
  await expect(files(page)).toBeFocused();
  await page.keyboard.press("Space");
  const dialog = look(page);
  await expect(dialog).toHaveAccessibleName("Quick look at Artwork");
  await expect(dialog.getByText("1 of 3")).toBeVisible();
  const prev = button(dialog, "Previous item");
  const next = button(dialog, "Next item");
  await expect(prev).toBeDisabled();
  await next.click();
  await expect(dialog.getByText("Second")).toBeVisible();
  await next.click();
  await expect(dialog.getByText("Last")).toBeVisible();
  await expect(next).toBeDisabled();
  await page.keyboard.press("ArrowLeft");
  await expect(dialog.getByText("2 of 3")).toBeVisible();
  await prev.click();
  await expect(dialog.getByRole("link", { name: "label.txt" })).toBeVisible();
  await button(dialog, "Close").click();
  await expect(files(page)).toBeFocused();
  await expect(row(page, "Artwork")).toHaveAttribute("aria-selected", "true");
  await expect(page).toHaveURL(drive.url());
});

test("a live reorder keeps the preview and a removal closes it for good", async ({ page, signIn, client }) => {
  const drive = await client.drive({ "b.txt": "Beth", "c.txt": "Carol" });
  await signIn();
  await page.goto(drive.url());
  await link(page, "b.txt").click();
  await page.keyboard.press("Space");
  const dialog = look(page);
  await expect(dialog.getByText("Beth")).toBeVisible();
  await drive.write("a.txt", "Ann");
  await expect(dialog.getByText("2 of 3")).toBeVisible();
  await button(dialog, "Previous item").click();
  await expect(dialog.getByText("Ann")).toBeVisible();
  const a = await drive.stat("a.txt");
  await drive.commit([{ kind: "delete", id: a.id, base: a.rev }]);
  await expect(dialog).toHaveCount(0);
  await expect(files(page)).toBeFocused();
  await link(page, "c.txt").click();
  await expect(page.locator(".split-detail")).toContainText("Carol");
  await expect(dialog).toHaveCount(0);
});

test("row actions target the selection or just the new row and restore keyboard focus", async ({ page, signIn, client }) => {
  const drive = await client.drive({ "a.txt": "First", "b.txt": "Second", "c.txt": "Third" });
  await signIn();
  await page.goto(drive.url());
  await link(page, "a.txt").click();
  await page.keyboard.press("Shift+ArrowDown");
  await row(page, "a.txt").hover();
  await button(row(page, "a.txt"), "Actions for selected items").click();
  await expect(page.getByRole("menu")).toContainText("2 items selected");
  await expect(item(page, "Download 2 files")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(row(page, "a.txt")).toBeFocused();
  await expect(files(page).locator('[aria-selected="true"]')).toHaveCount(2);
  await actions(page, "c.txt");
  await item(page, "Quick look").click();
  await expect(look(page).getByText("Third")).toBeVisible();
  await expect(look(page).getByText("3 of 3")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(files(page).locator('[aria-selected="true"]')).toHaveCount(1);
  await page.keyboard.press("Shift+F10");
  await item(page, "Rename").click();
  await expect(page.getByRole("textbox", { name: "New name for c.txt" })).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(page).toHaveURL(drive.url());
});

test("the toolbar can hide and bring back the same preview and the New label yields to the path", async ({ page, signIn, client }) => {
  const name = "Assembly instructions for " + "booklet ".repeat(15) + "2026.txt";
  const drive = await client.drive({ [name]: "Cover" });
  await signIn();
  await page.goto(drive.url());
  await link(page, name).click();
  const folder = page.locator(".folder");
  await expect(button(folder, "New").getByText("New")).toBeVisible();
  await button(folder, "Hide preview pane").click();
  await expect(page.locator(".split-detail")).toHaveCount(0);
  await actions(page, name);
  await item(page, "Quick look").click();
  const dialog = look(page);
  await expect(dialog.getByText("Cover")).toBeVisible();
  await expect(button(dialog, "Next item")).toHaveCount(0);
  await page.setViewportSize({ width: 640, height: 400 });
  await expect(button(dialog, "Open")).toBeInViewport();
  await page.keyboard.press("Escape");
  await button(folder, "Show preview pane").click();
  await expect(page.locator(".split-detail")).toContainText("Cover");
  await expect(row(page, name)).toHaveAttribute("aria-selected", "true");
  await expect(button(folder, "New").getByText("New")).toBeHidden();
  await expect(button(folder, "New")).toBeInViewport();
});

test("a folder offers the same Quick Look from its menu even without a prior selection", async ({ page, signIn, client }) => {
  const drive = await client.drive({ "Proofs/page.txt": "The first page" });
  await signIn();
  await page.goto(drive.url());
  await expect(files(page)).toBeFocused();
  await page.keyboard.press("Shift+F10");
  await item(page, "Quick look").click();
  await expect(look(page).getByRole("link", { name: "page.txt" })).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(row(page, "Proofs")).toHaveAttribute("aria-selected", "true");
  await expect(page).toHaveURL(drive.url());
});
