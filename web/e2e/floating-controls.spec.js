import { expect, row, test } from "./helpers.js";

test.use({ seed: "empty", viewport: { width: 640, height: 400 } });

const inside = async (popup) => {
  await expect(popup).toBeVisible();
  await expect.poll(() => popup.evaluate((el) => {
    const { top, left, right, bottom } = el.getBoundingClientRect();
    return Math.min(top, left, innerWidth - right, innerHeight - bottom);
  })).toBeGreaterThanOrEqual(7);
};

test("a tall menu fits beside its trigger, follows resize and keeps the keyboard selection", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "A.md": "", "B.md": "", "C.md": "", "Details.md": "Read me", "E.md": "" });
  await signIn();
  await page.goto(drive.url());
  const file = row(page, "Details.md");
  await file.hover();
  const button = file.getByRole("button");
  const bounds = await button.boundingBox();
  await button.click();
  const menu = page.getByRole("menu");
  await inside(menu);
  const { x, width } = await menu.boundingBox();
  expect(x >= bounds.x + bounds.width || x + width <= bounds.x).toBe(true);
  const actions = menu.getByRole("menuitem");
  await expect(actions.first()).toBeFocused();
  await page.keyboard.press("End");
  await expect(actions.last()).toBeFocused();
  await page.setViewportSize({ width: 1152, height: 760 });
  await inside(menu);
  await expect.poll(async () => (await menu.boundingBox()).y).toBeGreaterThanOrEqual(bounds.y + bounds.height);
  await expect(actions.last()).toBeFocused();
  await page.keyboard.press("Home");
  await expect(actions.first()).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(menu).toHaveCount(0);
  await expect(file).toHaveAttribute("aria-selected", "true");
});

test("the pointer and the arrow keys move one highlight through a menu", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Report.md": "Line" });
  await signIn();
  await page.goto(drive.url());
  await page.getByRole("button", { name: "New", exact: true }).click();
  const menu = page.getByRole("menu");
  const item = (name) => menu.getByRole("menuitem", { name, exact: true });
  const lit = () => menu.getByRole("menuitem").evaluateAll((all) => all.filter((el) => getComputedStyle(el).backgroundColor !== "rgba(0, 0, 0, 0)").map((el) => el.textContent.trim()));
  await item("New folder").hover();
  await expect.poll(lit).toEqual(["New folder"]);
  await page.keyboard.press("ArrowDown");
  await expect(item("New note…")).toBeFocused();
  await expect.poll(lit).toEqual(["New note…"]);
});

test("a context menu stays in the window near the bottom edge", async ({ page, client, signIn }) => {
  const drive = await client.drive(Object.fromEntries(Array.from({ length: 12 }, (_, i) => [`Report ${i+1}.md`, "Line"])));
  await signIn();
  await page.goto(drive.url());
  const report = row(page, "Report 12.md");
  await report.scrollIntoViewIfNeeded();
  await report.click({ button: "right" });
  const menu = page.getByRole("menu");
  await inside(menu);
  await page.keyboard.press("r");
  await expect(menu.getByRole("menuitem", { name: /^Rename/ })).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(menu).toHaveCount(0);
  await expect(page.getByRole("dialog")).toHaveCount(0);
});

test("labels stay open on hover, dismiss separately and never cover a menu", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Cover.md": "Design" });
  await signIn();
  await page.goto(drive.url());
  const tip = page.getByRole("tooltip");
  const view = page.getByRole("button", { name: "View options" });
  await view.hover();
  await expect(tip).toHaveText("View options");
  await inside(tip);
  await tip.hover();
  await expect(tip).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(tip).toHaveCount(0);
  await view.hover();
  await expect(tip).toBeVisible();
  await view.click();
  await inside(page.getByRole("menu"));
  await expect(tip).toHaveCount(0);
  await page.keyboard.press("Escape");
  await page.keyboard.press("Control+,");
  const close = page.getByRole("button", { name: "Close Settings" });
  await close.hover();
  await expect(page.getByRole("dialog").getByRole("tooltip")).toHaveText("Close Settings");
  await close.click();
  await expect(page.locator(".control-hint")).toHaveCount(0);
});

test("Quick Look shows a keyboard hint without stealing focus or swallowing navigation", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "A.txt": "First", "B.txt": "Second" });
  await signIn();
  await page.goto(drive.url());
  const file = row(page, "A.txt");
  await file.click();
  await page.keyboard.press("Space");
  const dialog = page.getByRole("dialog");
  const next = dialog.getByRole("button", { name: "Next item" });
  const tip = dialog.getByRole("tooltip");
  await next.focus();
  await expect(tip).toContainText("Next item");
  await expect(tip.locator("kbd")).toHaveText("→");
  await inside(tip);
  await expect(next).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(tip).toHaveCount(0);
  await expect(dialog).toBeVisible();
  await page.keyboard.press("ArrowRight");
  await expect(dialog).toHaveAccessibleName("Quick look at B.txt");
  await expect(next).toHaveAttribute("aria-disabled", "true");
  await expect(tip).toHaveCount(0);
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
});

test("two messages share their edges", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "A.txt": "First", "A longer name.txt": "Second" });
  await signIn();
  await page.goto(drive.url());
  for (const [name, text] of [["A.txt", "First"], ["A longer name.txt", "Second"]]) {
    await row(page, name).click();
    await expect(page.locator(".split-detail")).toContainText(text);
    await page.keyboard.press("ControlOrMeta+Backspace");
    await expect(page.getByText(`Moved ${name} to the trash.`)).toBeVisible();
  }
  const edges = (part) => page.locator(`.toast ${part}`).evaluateAll((all) => all.map((el) => [el.getBoundingClientRect().left, el.getBoundingClientRect().right]));
  for (const part of ["> span", "> button:not(.icon-button)", "> .icon-button"]) {
    const [first, second] = await edges(part);
    expect(first).toEqual(second);
  }
});
