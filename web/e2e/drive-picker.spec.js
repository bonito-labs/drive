import { drivesNav, expect, link, test } from "./helpers.js";

const switcher = (page) => drivesNav(page).getByRole("button", { name: "Switch drive…" });
const picker = (page) => page.getByRole("dialog", { name: "My drives" }).or(page.getByRole("main", { name: "My drives" }));
const filter = (page) => picker(page).getByRole("searchbox", { name: "Filter drives" });

// Keep both destinations real. Pad only the list so other tests on this server don't inherit 54 drives.
async function drives(page, client, count = 54) {
  const first = await client.drive({ "Plans/notes.txt": "home" });
  const last = await client.drive({ "Survey.txt": "away" });
  const home = await client.send("GET", first.base);
  const away = await client.send("GET", last.base);
  const others = Array.from({ length: count - 2 }, (_, i) => ({
    ...home, id: "other-" + i, name: "Marsh " + String(i + 1).padStart(2, "0"), write: false,
  }));
  await page.route("**/v1/drives", (route) => route.request().method() === "GET"
    ? route.fulfill({ json: { drives: [home, ...others, away] } }) : route.continue());
  return { first, last };
}

test("six drives keep their direct links and one-click creation", async ({ page, client, signIn }) => {
  const { last } = await drives(page, client, 6);
  await signIn();
  await expect(switcher(page)).toHaveCount(0);
  await drivesNav(page).getByRole("link", { name: last.name, exact: true }).click();
  await expect(link(page, "Survey.txt")).toBeVisible();
  await drivesNav(page).getByRole("button", { name: "Create a drive" }).click();
  await expect(page.getByRole("dialog", { name: "Create a drive" })).toBeVisible();
});

test("a long list leaves Sharing in view and switches by keyboard without changing startup", async ({ page, client, signIn, browserName }) => {
  const { first, last } = await drives(page, client);
  await page.setViewportSize({ width: 1031, height: 720 });
  await signIn();
  await page.goto(first.url("Plans"));
  const nav = drivesNav(page);
  await expect(nav.getByRole("link", { name: first.name })).toHaveAttribute("aria-current", "true");
  await expect(nav.getByRole("link", { name: last.name })).toHaveCount(0);
  await expect(nav.getByRole("link", { name: "Agents and devices" })).toBeInViewport({ ratio: 1 });
  await nav.getByRole("button", { name: "Create a drive" }).click();
  await expect(page.getByRole("dialog", { name: "Create a drive" })).toBeVisible();
  await page.keyboard.press("Escape");

  const menu = picker(page);
  const search = filter(page);
  const links = menu.getByRole("link");
  await switcher(page).press("Enter");
  await expect(search).toBeFocused();
  await expect(links).toHaveCount(54);
  await search.press("ArrowDown");
  await expect(links.first()).toBeFocused();
  await page.keyboard.press("End");
  await expect(links.last()).toBeFocused();
  await expect(links.last()).toBeInViewport({ ratio: 1 });
  await page.keyboard.press("Home");
  await page.keyboard.press("ArrowUp");
  await expect(search).toBeFocused();
  await search.fill("no match");
  await expect(menu.getByRole("status")).toHaveText("No matching drives");
  await search.press("Escape");
  await expect(switcher(page)).toBeFocused();
  await expect(page).toHaveURL(first.url("Plans"));

  await page.getByRole("button", { name: /^You are/ }).press("Enter");
  await page.getByRole("menuitem", { name: "Settings…" }).press("Enter");
  await page.getByRole("navigation", { name: "Settings" }).getByRole("link", { name: "My drives" }).press("Enter");
  await expect(search).toBeFocused();
  await search.fill("mArSh 0");
  await expect(links).toHaveCount(9);
  await expect(links.first()).toContainText("Read only");
  const tab = browserName === "webkit" ? "Alt+Tab" : "Tab";
  await search.press(tab);
  await expect(links.first()).toBeFocused();
  await page.keyboard.press(tab);
  const startup = menu.getByLabel("Open at startup");
  await expect(startup).toBeFocused();
  await startup.selectOption(first.id);
  await search.fill(last.name.toUpperCase());
  await expect(links).toHaveCount(1);
  await expect(links).toHaveAttribute("href", `/settings/${last.id}/drive`);
  await search.press("Enter");
  await expect(menu).toHaveCount(0);
  await expect(page).toHaveURL(first.url("Plans"));
  await page.getByRole("button", { name: "Back to My drives" }).press("Enter");
  await expect(search).toHaveValue(last.name.toUpperCase());
  await expect(links).toBeFocused();
  await links.press("Enter");
  await page.getByRole("link", { name: "Open drive" }).press("Enter");
  await expect(link(page, "Survey.txt")).toBeVisible();
  await expect(nav.getByRole("link", { name: last.name })).toHaveAttribute("aria-current", "true");
  await page.goto(client.url);
  await expect(page).toHaveURL(first.url());
  await page.goto(last.url());
  await expect(link(page, "Survey.txt")).toBeVisible();
});

test("Done returns to the drive switcher and choosing a drive closes it", async ({ page, client, signIn }) => {
  await page.setViewportSize({ width: 640, height: 520 });
  const { last } = await drives(page, client);
  await signIn();
  await expect(drivesNav(page).getByRole("link", { name: "Agents and devices" })).toBeInViewport({ ratio: 1 });
  await switcher(page).click();
  await expect(filter(page)).toBeFocused();
  await expect(picker(page)).toBeInViewport({ ratio: 1 });
  await picker(page).getByRole("button", { name: "Done" }).click();
  await expect(switcher(page)).toBeFocused();
  await switcher(page).click();
  await filter(page).fill(last.name);
  await picker(page).getByRole("link").click();
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await expect(link(page, "Survey.txt")).toBeVisible();
});

test("the drive filter in Settings is as wide as the list below it", async ({ page, client, signIn }) => {
  const { first } = await drives(page, client);
  await signIn();
  await page.goto(first.url().replace("/files/", "/settings/"));
  await page.getByRole("dialog").getByRole("link", { name: "My drives" }).or(page.getByRole("dialog").getByRole("button", { name: "My drives" })).first().click();
  const width = (locator) => locator.evaluate((el) => el.offsetWidth);
  await expect(filter(page)).toBeVisible();
  expect(await width(filter(page))).toBe(await width(picker(page).getByRole("list").first()));
});
