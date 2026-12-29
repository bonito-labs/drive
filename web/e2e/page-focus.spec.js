import { expect, link, test } from "./helpers.js";

test("a file opened with Enter shows the focus of the page as a whole thin frame", async ({ page, client, signIn }) => {
  await page.setViewportSize({ width: 700, height: 700 });
  const drive = await client.drive({ "Plan.md": "# The plan" });
  await signIn();
  await page.goto(drive.url());
  await expect(link(page, "Plan.md")).toBeVisible();
  await page.keyboard.press("ArrowDown");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { name: "The plan" })).toBeVisible();
  const main = page.locator("main").first();
  await expect(main).toBeFocused();
  await expect(main).toHaveCSS("outline-style", "solid");
  // Further out, the window would cut off all but one side of it.
  await expect(main).toHaveCSS("outline-offset", "-1px");
});
