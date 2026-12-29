import { expect, test } from "./helpers.js";

const settings = (page) => page.getByRole("dialog", { name: "Settings", exact: true });
const results = (page) => settings(page).getByRole("listbox", { name: "Settings results" });
const field = (page) => page.getByRole("combobox", { name: "Search settings" });
const clear = (page) => settings(page).getByRole("button", { name: "Clear settings search" });
const section = (page, name) => settings(page).getByRole("navigation").getByRole("link", { name, exact: true });

async function find(page, query) {
  await field(page).fill(query);
  await field(page).press("Enter");
  await expect(field(page)).toHaveValue("");
}

test("reveals and focuses each preference without changing it", async ({ page, signIn }) => {
  await page.setViewportSize({ width: 640, height: 400 });
  await signIn();
  await page.keyboard.press("Control+,");
  await expect(settings(page).getByLabel("Display name")).toBeVisible();
  const prefs = settings(page).getByRole("main", { name: "Preferences" });
  const named = (role, name) => prefs.getByRole(role, { name, exact: true });
  for (const [query, control] of [
    ["dark mode", named("radio", "System")],
    ["startup drive", named("combobox", "Drive")],
    ["open to", named("combobox", "Open to")],
    ["look in", named("combobox", "Look in")],
    ["recent", named("switch", "Show recent items")],
    ["density", named("combobox", "Row spacing")],
    ["sorting", named("combobox", "Sort by")],
    ["folders first", named("switch", "Folders first")],
    ["preview", named("switch", "Show preview pane")],
    ["columns", prefs.locator("summary")],
    ["reset widths", named("button", "Reset widths")],
  ]) {
    const before = await page.evaluate(() => JSON.stringify(localStorage));
    await find(page, query);
    await expect(control).toBeFocused();
    await expect(control).toBeInViewport({ ratio: 1 });
    expect(await page.evaluate(() => JSON.stringify(localStorage))).toBe(before);
  }
  await expect(prefs.getByText("Widths reset.")).toHaveCount(0);
  await expect(prefs.locator("details")).not.toHaveAttribute("open");
});

test("search stays in the sidebar and Esc clears it before closing Settings", async ({ page, signIn }) => {
  await signIn();
  await page.keyboard.press("Control+,");
  const name = settings(page).getByLabel("Display name");
  await name.fill("Unsaved Person");
  await name.press("Meta+k");
  await expect(field(page)).toBeFocused();
  await field(page).fill("files");
  await expect(page.getByRole("dialog")).toHaveCount(1);
  await expect(field(page)).toHaveAttribute("aria-expanded", "true");
  const list = results(page);
  await expect(list.getByRole("group", { name: "Preferences" })).toBeVisible();
  await expect(list.getByRole("group", { name: "Sections" })).toBeVisible();
  const selected = list.getByRole("option", { selected: true });
  await expect(selected).toHaveText("Open to");
  await field(page).press("ArrowDown");
  await expect(selected).toHaveText("Row spacing");
  await expect(field(page)).toHaveAttribute("aria-activedescendant", await selected.getAttribute("id"));
  await field(page).press("ArrowUp");
  await expect(selected).toHaveText("Open to");
  await field(page).fill("zzz");
  await expect(settings(page).getByText("No matching settings")).toBeVisible();
  await field(page).press("Enter");
  await expect(name).toHaveValue("Unsaved Person");
  await field(page).press("Escape");
  await expect(field(page)).toHaveValue("");
  await expect(field(page)).toBeFocused();
  await expect(field(page)).toHaveAttribute("aria-expanded", "false");
  await expect(name).toHaveValue("Unsaved Person");

  await find(page, "keyboard");
  await expect(section(page, "Keyboard shortcuts")).toHaveAttribute("aria-current", "page");
  await find(page, "display name");
  await expect(name).toHaveValue("Unsaved Person");
  expect(await page.evaluate(() => JSON.stringify([localStorage, sessionStorage, history.state, location.href]))).not.toContain("display name");
  await field(page).press("Escape");
  await expect(settings(page)).toHaveCount(0);
});

test("keeps the drive being managed and the unsaved editor", async ({ page, client, signIn }) => {
  const work = await client.drive({ "order.txt": "400 copies" });
  const other = await client.drive();
  const long = "Archive".repeat(14);
  await client.send("PATCH", other.base, { name: long });
  await page.setViewportSize({ width: 640, height: 400 });
  await signIn();
  const url = work.url("order.txt") + "?edit=1";
  await page.goto(url);
  const editor = page.getByRole("textbox", { name: "Text of order.txt" });
  await editor.fill("400 with foil");
  await editor.press("Control+,");
  await section(page, "My drives").click();
  await settings(page).getByRole("main").getByRole("link", { name: long }).click();
  await field(page).fill("invite");
  const group = results(page).getByRole("group", { name: "Sharing · " + long });
  await expect(group).toBeVisible();
  expect(await results(page).evaluate((list) => list.scrollWidth <= list.clientWidth)).toBe(true);
  await group.getByRole("option", { name: "People" }).click();
  await expect(settings(page).getByRole("button", { name: "Back to " + long })).toBeFocused();
  await expect(settings(page).getByRole("heading", { name: long + " Only you" })).toBeVisible();
  await find(page, "token");
  await expect(settings(page).getByRole("heading", { name: "Folder rules for " + long })).toBeVisible();
  await find(page, "file links");
  await expect(settings(page).getByRole("button", { name: /^File links/ })).toBeVisible();
  await expect(page).toHaveURL(url);
  await page.keyboard.press("Escape");
  await expect(editor).toBeFocused();
  await expect(editor).toHaveValue("400 with foil");
  expect(await work.read("order.txt")).toBe("400 copies");
});

test("Back closes the search along with Settings", async ({ page, signIn }) => {
  await signIn();
  await page.keyboard.press("Control+,");
  await expect(settings(page).getByLabel("Display name")).toBeVisible();
  await field(page).fill("preview");
  await expect(results(page)).toBeVisible();
  await page.goBack();
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await expect(page.locator(".settings-search")).toHaveCount(0);
  await page.goForward();
  await expect(settings(page)).toBeVisible();
  await expect(field(page)).toHaveValue("");
});

test("the keyboard and pointer both reveal a setting and leave it unmodified", async ({ page, signIn }) => {
  await signIn();
  for (const [width, height] of [[1280, 800], [640, 400]]) {
    await page.emulateMedia({ colorScheme: width === 640 ? "dark" : "light" });
    await page.setViewportSize({ width, height });
    await page.keyboard.press("Control+,");
    await section(page, "Preferences").click();
    await page.keyboard.press("Control+k");
    await expect(field(page)).toBeFocused();
    await field(page).fill("f");
    await expect(field(page)).toBeInViewport({ ratio: 1 });
    const list = results(page);
    const options = list.getByRole("option");
    await expect(options.first()).toHaveText("Folders first");
    for (let i = 1; i < await options.count(); i++) await field(page).press("ArrowDown");
    await expect(options.last()).toHaveAttribute("aria-selected", "true");
    await expect(options.last()).toBeInViewport({ ratio: 1 });
    await clear(page).click();
    await expect(field(page)).toBeFocused();
    await expect(field(page)).toHaveValue("");
    await field(page).fill("preV");
    await list.getByRole("option", { name: "Show preview pane" }).click();
    const toggle = settings(page).getByRole("switch", { name: "Show preview pane" });
    await expect(toggle).toBeFocused();
    await expect(toggle).toBeChecked();
    await expect(toggle).toBeInViewport({ ratio: 1 });
    await page.keyboard.press("Escape");
    await expect(settings(page)).toHaveCount(0);
  }
});
