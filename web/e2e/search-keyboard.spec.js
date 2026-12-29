import { expect, test } from "./helpers.js";

async function hold(page, pattern) {
  const { promise, resolve } = Promise.withResolvers();
  await page.route(pattern, async (route) => {
    await promise;
    await route.continue();
  });
  return resolve;
}

const names = /\/entries\?.*glob=/;
const inside = /\/search$/;
const hit = (page) => page.getByRole("row").filter({ hasText: "marks the shoal" });
const results = (page) => page.getByRole("grid", { name: "Results" });
const complete = (page) => expect(page.getByText("61 names, 1 file with matching text")).toBeAttached();

test.describe("search by keyboard", () => {
  let drive;
  test.beforeEach(async ({ page, client, signIn }) => {
    const folders = Object.fromEntries(Array.from({ length: 60 }, (_, i) => [`Buoy ${i}/`, ""]));
    drive = await client.drive({ ...folders, "Buoy.txt": "A buoy marks the shoal." });
    await signIn();
    await page.goto(drive.url());
    await expect(page.getByRole("grid")).toBeVisible();
    await page.keyboard.press("Meta+k");
    await expect(page.getByRole("searchbox")).toBeFocused();
  });

  for (const key of ["Enter", "ArrowDown"]) {
    test(`${key} while typing reaches the first available results`, async ({ page }) => {
      const release = await hold(page, names);
      const show = await hold(page, inside);
      await page.keyboard.type("buoy");
      await page.keyboard.press(key);
      show();
      try {
        await expect(results(page)).toBeFocused();
        await page.keyboard.press("End");
        await expect(hit(page)).toBeFocused();
      } finally {
        release();
      }
      await complete(page);
      await expect(hit(page)).toHaveAttribute("aria-selected", "true");
      await expect(hit(page)).toBeInViewport();
      await expect(hit(page)).toBeFocused();
      await page.keyboard.press("Enter");
      await expect(page).toHaveURL(drive.url("Buoy.txt"));
    });
  }

  async function backToNames(page) {
    await page.keyboard.type("buoy");
    await complete(page);
    await page.keyboard.press("ArrowDown");
    await page.keyboard.press("End");
    await expect(hit(page)).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(drive.url("Buoy.txt"));
    const release = await hold(page, inside);
    await page.goBack();
    await expect(results(page)).toBeVisible();
    await expect(hit(page)).toHaveCount(0);
    return release;
  }

  test("Back waits for the matching line even when the same name arrives first", async ({ page }) => {
    const release = await backToNames(page);
    release();
    await complete(page);
    await expect(hit(page)).toBeFocused();
    await expect(hit(page)).toHaveAttribute("aria-selected", "true");
    await expect(hit(page)).toBeInViewport();
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(drive.url("Buoy.txt"));
  });

  test("Back keeps focus in the field if the user returned to it", async ({ page }) => {
    const release = await backToNames(page);
    await page.keyboard.press("Meta+k");
    release();
    await complete(page);
    await expect(hit(page)).toHaveAttribute("aria-selected", "true");
    await expect(page.getByRole("searchbox")).toBeFocused();
  });

  test("typing a new query cancels a pending key", async ({ page }) => {
    const release = await hold(page, names);
    const show = await hold(page, inside);
    await page.keyboard.type("buo");
    await page.keyboard.press("ArrowDown");
    await page.keyboard.type("y");
    release();
    show();
    await complete(page);
    await expect(page.getByRole("searchbox")).toBeFocused();
  });

  test("moving on cancels a pending key", async ({ page }) => {
    const release = await hold(page, names);
    const show = await hold(page, inside);
    await page.keyboard.type("buoy");
    await page.keyboard.press("Enter");
    const files = page.getByRole("link", { name: "Files", exact: true });
    await files.focus();
    release();
    show();
    await complete(page);
    await expect(files).toBeFocused();
  });
});
