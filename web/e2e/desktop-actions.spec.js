import { expect, row, test } from "./helpers.js";

test.use({ seed: "empty" });

test("file actions keep their labels and show only the shortcuts available at that location", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Agenda.md": "# Agenda", "Minutes/": "" });
  await signIn();
  await page.goto(drive.url());
  const apple = await page.evaluate(() => navigator.platform.startsWith("Mac"));
  const menu = page.getByRole("menu");
  const actions = menu.getByRole("menuitem");
  const labels = actions.locator("bdi");
  const checkIcons = async () => {
    await expect(menu).toBeVisible();
    expect(await actions.evaluateAll((items) => items.every((item) => {
      const icon = item.querySelector("svg[aria-hidden=true]");
      return icon && icon.getBBox().width > 0 && item.scrollWidth <= item.clientWidth;
    }))).toBe(true);
  };

  await page.getByRole("button", { name: "New", exact: true }).click();
  await expect(labels).toHaveText(["Upload files…", "Upload a folder…", "New folder", "New note…"]);
  await checkIcons();
  await page.keyboard.press("Escape");

  const file = row(page, "Agenda.md");
  await file.click({ button: "right" });
  await expect(labels).toHaveText(["Open", "Quick look", "Download", "Share…", "Show activity", "Rename", "Move to…", "Move to trash"]);
  await checkIcons();
  await expect(actions.locator("kbd")).toHaveText([apple ? "↩" : "Enter", "Space", "F2", apple ? "⌘⌫" : "Delete"]);
  await page.keyboard.press("r");
  await expect(menu.getByRole("menuitem", { name: /^Rename/ })).toBeFocused();
  await page.keyboard.press("Escape");

  await file.dblclick();
  await page.getByRole("button", { name: "More actions", exact: true }).click();
  await expect(menu.getByRole("menuitem", { name: "Rename", exact: true })).toBeVisible();
  await expect(actions.locator("kbd")).toHaveCount(0);
  await expect(menu.getByRole("menuitemradio", { name: "Preview", checked: true })).toBeVisible();
  await checkIcons();
});
