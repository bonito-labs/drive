import { expect, test } from "./helpers.js";

test("Done returns to the search result edited from its preview", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Buoy 1.txt": "first", "Buoy 2.txt": "second" });
  await signIn();
  await page.goto(drive.url("", "search") + "?q=buoy");
  const result = page.getByRole("row").filter({ hasText: "Buoy 2.txt" });
  await result.click();
  await expect(page.getByRole("heading", { name: "Buoy 2.txt" })).toBeVisible();
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  await expect(page).toHaveURL(drive.url("Buoy 2.txt") + "?edit=1");
  await page.getByRole("button", { name: "Done", exact: true }).click();
  await expect(page).toHaveURL(drive.url("", "search") + "?q=buoy");
  await expect(result).toHaveAttribute("aria-selected", "true");
  await expect(page.getByRole("heading", { name: "Buoy 2.txt" })).toBeVisible();
});

test("a search started again after Back gets its own selection", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Buoy 1/": "", "Buoy 2/": "" });
  await signIn();
  await page.goto(drive.url());
  const field = page.getByRole("searchbox");
  const second = page.getByRole("grid", { name: "Results" }).getByRole("row").filter({ hasText: "Buoy 2" });
  await field.fill("buoy");
  await second.click();
  await expect(page.getByRole("heading", { name: "Buoy 2" })).toBeVisible();
  await page.getByRole("button", { name: "Open", exact: true }).click();
  await expect(page).toHaveURL(drive.url("Buoy 2"));
  await page.goBack();
  await expect(second).toHaveAttribute("aria-selected", "true");
  await page.goBack();
  await expect(page).toHaveURL(drive.url());
  await field.fill("buoy");
  await expect(page.getByRole("heading", { name: "Buoy 1" })).toBeVisible();
  await expect(second).toHaveAttribute("aria-selected", "false");
});
