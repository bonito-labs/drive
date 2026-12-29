import { expect, link, test } from "./helpers.js";

test("opening the last folder before the scroll event keeps the list's place", async ({ page, client, signIn }) => {
  const drive = await client.drive(Object.fromEntries(Array.from({ length: 80 }, (_, i) => [`Plan ${i}/`, ""])));
  await signIn();
  await page.goto(drive.url());
  const grid = page.getByRole("grid");
  await expect(grid).toBeFocused();
  // Send both keys in one frame, before the browser delivers the scroll caused by End.
  await grid.evaluate(async (list) => {
    const press = (key) => list.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true }));
    press("End");
    await Promise.resolve();
    press("Enter");
  });
  await expect(page).toHaveURL(drive.url("Plan 79"));
  await expect(page.getByText("This folder is empty")).toBeVisible();
  await page.goBack();
  await expect(link(page, "Plan 79")).toBeInViewport();
});
