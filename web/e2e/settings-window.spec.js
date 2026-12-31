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

test("the drive filter and drive actions end level with the lists below them", async ({ page, client, signIn }) => {
  const long = "Supplier contracts and long-term purchasing agreements for the Nordics";
  const real = await client.send("GET", "/v1/drives/Field%20notes");
  const extra = Array.from({ length: 7 }, (_, i) => ({ ...real, id: `${real.id}-${i}`, name: `Extra ${i}` }));
  await page.route("**/v1/drives", (route) => route.request().method() === "GET"
    ? route.fulfill({ json: { drives: [{ ...real, name: long }, ...extra] } }) : route.continue());
  await signIn();
  await page.keyboard.press("Control+,");
  const box = page.getByRole("dialog", { name: "Settings" });
  const right = (locator) => locator.evaluate((el) => Math.round(el.getBoundingClientRect().right));
  for (const width of [1280, 900, 640]) {
    await page.setViewportSize({ width, height: 700 });
    await settings(page).getByRole("link", { name: "My drives" }).click();
    const filter = box.getByRole("searchbox", { name: "Filter drives" });
    expect(await right(filter)).toBe(await right(box.locator(".drive-list")));
    await expect(filter).toHaveCSS("background-image", /svg/);
    await box.getByRole("link", { name: long }).click();
    expect(await right(box.getByRole("link", { name: "Open drive" }))).toBe(await right(box.locator(".settings-group").first()));
    expect(await box.getByRole("main").evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  }
});

test("names and choices keep room for their words in a narrow window", async ({ page, client, signIn }) => {
  const real = await client.send("GET", "/v1/drives/Field%20notes");
  await signIn();
  await page.setViewportSize({ width: 480, height: 760 });
  await page.goto(`${client.url}/people/${real.id}`);
  const rows = page.getByRole("list", { name: "People in this drive" }).getByRole("listitem");
  await expect(rows.filter({ hasText: "Mei Lin" })).toBeVisible();
  for (const row of await rows.all()) expect((await row.boundingBox()).height).toBeLessThan(76);
  await agents(settings(page)).click();
  await page.locator(".folder-rules .built-in > summary").click();
  const rule = page.getByRole("list", { name: "Built-in rules in order" }).getByRole("listitem").first();
  expect((await rule.locator("summary").boundingBox()).width).toBeGreaterThan(140);
  const prefs = await openPreferences(page);
  const name = await prefs.getByText("Direct links still open their own drive.").boundingBox();
  expect(name.width).toBeGreaterThan(140);
  expect(name.height).toBeLessThan(40);
});
