import { drivesNav, expect, test } from "./helpers.js";

test.use({ viewport: { width: 640, height: 520 }, reducedMotion: "reduce" });

test("the sidebar leaves room to switch drives, and account keeps the settings", async ({ page, client, signIn, browserName }) => {
  const home = await client.send("GET", "/v1/drives/Field%20notes");
  const others = Array.from({ length: 15 }, (_, i) => ({ ...home, id: "other-" + i, name: "Marsh " + i }));
  await page.route("**/v1/drives", (route) => route.request().method() === "GET"
    ? route.fulfill({ json: { drives: [home, ...others] } }) : route.continue());
  await signIn();
  const switcher = drivesNav(page).getByRole("button", { name: "Switch drive…" });
  await switcher.click();
  const dialog = page.getByRole("dialog", { name: "My drives" }).or(page.getByRole("main", { name: "My drives" }));
  const filter = dialog.getByRole("searchbox", { name: "Filter drives" });
  const create = dialog.getByRole("button", { name: "Create a drive" });
  const startup = dialog.getByLabel("Open at startup");
  const help = dialog.getByText("This device only.");
  const done = dialog.getByRole("button", { name: "Done" });
  const links = dialog.getByRole("link");
  await expect(filter).toBeFocused();
  await expect(startup).toHaveCount(0);
  await expect(help).toHaveCount(0);
  await expect(create).toHaveCount(0);
  await expect(links.nth(6)).toBeInViewport({ ratio: 1 });
  await expect(done).toBeInViewport({ ratio: 1 });

  // Tab should enter a visible row without undoing a manual scroll.
  await dialog.getByRole("list").evaluate((list) => { list.scrollTop = list.scrollHeight; });
  const target = dialog.locator("a:not([tabindex='-1'])");
  await expect(target).toBeInViewport({ ratio: 1 });
  const tab = browserName === "webkit" ? "Alt+Tab" : "Tab";
  await filter.press(tab);
  await expect(target).toBeFocused();
  await expect(links.last()).toBeInViewport({ ratio: 1 });
  await page.keyboard.press(tab);
  await expect(done).toBeFocused();
  await done.press("Enter");
  await expect(switcher).toBeFocused();

  await page.getByRole("button", { name: /^You are/ }).click();
  await page.getByRole("menuitem", { name: "Settings…" }).click();
  await page.getByRole("navigation", { name: "Settings" }).getByRole("link", { name: "My drives" }).click();
  await expect(filter).toBeFocused();
  await expect(startup).toBeVisible();
  await expect(help).toBeVisible();
  await create.click();
  await expect(page.getByRole("dialog", { name: "Create a drive" })).toBeVisible();
});
