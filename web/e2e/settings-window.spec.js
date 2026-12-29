import { drivesNav, expect, test } from "./helpers.js";

const settings = (page) => page.getByRole("navigation", { name: "Settings" });
const agents = (nav) => nav.getByRole("link", { name: "Agents and devices" });

async function openPreferences(page) {
  await page.keyboard.press("Control+,");
  await settings(page).getByRole("link", { name: "Preferences" }).press("Enter");
  const prefs = page.getByRole("main", { name: "Preferences" });
  await expect(prefs.getByRole("radio", { name: "System" })).toBeFocused();
  return prefs;
}

test("both sidebars keep sharing in reach in a short desktop window", async ({ page, client, signIn }) => {
  await page.setViewportSize({ width: 640, height: 400 });
  const home = await client.send("GET", "/v1/drives/Field%20notes");
  const other = await client.send("GET", "/v1/drives/Studio");
  await page.route("**/v1/drives", (route) => route.request().method() === "GET"
    ? route.fulfill({ json: { drives: [home, other] } }) : route.continue());
  await signIn();
  await expect(drivesNav(page).getByRole("link", { name: "Studio" })).toBeVisible();
  await expect(agents(drivesNav(page))).toBeInViewport({ ratio: 1 });
  const prefs = await openPreferences(page);
  await expect(agents(settings(page))).toBeInViewport({ ratio: 1 });
  await prefs.locator("summary").filter({ hasText: "Columns" }).press("Enter");
  await expect(prefs.getByRole("group", { name: "Optional columns" })).toBeInViewport({ ratio: 1 });
  await prefs.getByRole("button", { name: "Done" }).press("Enter");
  await expect(settings(page)).toHaveCount(0);
  await expect(agents(drivesNav(page))).toBeInViewport({ ratio: 1 });
});

test("the full Preferences form fits at laptop height as the window changes width", async ({ page, signIn }) => {
  await signIn();
  const prefs = await openPreferences(page);
  for (const width of [640, 801, 960, 1024, 1280]) {
    await page.setViewportSize({ width, height: 720 });
    for (const name of ["Reset widths", "Done"]) {
      await expect(prefs.getByRole("button", { name })).toBeInViewport({ ratio: 1 });
    }
    await expect(prefs.getByRole("heading", { name: "Appearance" })).toBeInViewport({ ratio: 1 });
    expect(await prefs.evaluate((main) => main.scrollWidth - main.clientWidth)).toBe(0);
  }
});
