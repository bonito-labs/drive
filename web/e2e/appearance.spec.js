import { expect, row, test } from "./helpers.js";

const account = (page) => page.getByRole("button", { name: /^You are/ });
const option = (dialog, name) => dialog.getByRole("radio", { name, exact: true });

async function preferences(page) {
  await account(page).press("Enter");
  const item = page.getByRole("menuitem", { name: "Settings…" });
  await expect(item).toBeVisible();
  await item.press("Enter");
  await page.getByRole("navigation", { name: "Settings" }).getByRole("link", { name: "Preferences" }).press("Enter");
  const dialog = page.getByRole("main", { name: "Preferences" });
  await expect(dialog).toBeVisible();
  return dialog;
}

test("appearance follows the system until a keyboard choice, including in a code preview", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "gauge.js": "const level = 12;" });
  await page.emulateMedia({ colorScheme: "light" });
  await signIn();
  await page.goto(drive.url("gauge.js"));
  const keyword = page.getByText("const", { exact: true });
  await expect(keyword).toBeVisible();
  const dialog = await preferences(page);
  await expect(dialog.getByRole("radiogroup", { name: "Appearance" })).toBeVisible();
  await expect(option(dialog, "System")).toBeChecked();
  const done = dialog.getByRole("button", { name: "Done" });
  const colors = async () => ({
    ...await keyword.evaluate((word) => {
      const root = getComputedStyle(document.documentElement);
      return { background: root.backgroundColor, syntax: getComputedStyle(word).color, link: root.getPropertyValue("--link") };
    }),
    accent: await done.evaluate((button) => getComputedStyle(button).backgroundColor),
  });
  const light = await colors();
  await page.emulateMedia({ colorScheme: "dark" });
  await expect.poll(async () => {
    const dark = await colors();
    return ["background", "syntax", "link"].filter((key) => dark[key] === light[key]);
  }).toEqual([]);
  const dark = await colors();

  await expect(option(dialog, "System")).toBeFocused();
  await page.keyboard.press("ArrowRight");
  await expect(option(dialog, "Light")).toBeChecked();
  await expect.poll(colors).toEqual(light);
  await page.keyboard.press("ArrowRight");
  await expect(option(dialog, "Dark")).toBeChecked();
  await page.emulateMedia({ colorScheme: "light" });
  await expect.poll(colors).toEqual(dark);
  await page.keyboard.press("Escape");
  await expect(account(page)).toBeFocused();

  await page.reload();
  await expect(keyword).toBeVisible();
  await preferences(page);
  await expect(option(dialog, "Dark")).toBeChecked();
  await expect.poll(colors).toEqual(dark);
  await option(dialog, "System").press("Space");
  await expect(option(dialog, "System")).toBeChecked();
  await expect.poll(colors).toEqual(light);
});

test("preferences still work for this page when storage is unavailable", async ({ page, signIn }) => {
  await page.addInitScript(() => Object.defineProperty(window, "localStorage", {
    get() { throw new DOMException("Storage unavailable", "SecurityError"); },
  }));
  await page.emulateMedia({ colorScheme: "light" });
  await signIn();
  const dialog = await preferences(page);
  await expect(option(dialog, "System")).toBeChecked();
  const root = page.locator("html");
  const light = await root.evaluate((el) => getComputedStyle(el).backgroundColor);
  await option(dialog, "Dark").press("Space");
  await expect(dialog.getByRole("status")).toHaveText("Preferences reset when you reload this browser.");
  await dialog.getByRole("button", { name: "Done" }).click();
  await expect(root).not.toHaveCSS("background-color", light);
  await preferences(page);
  await expect(option(dialog, "Dark")).toBeChecked();
  await page.reload();
  await expect(dialog).toBeVisible();
  await expect(option(dialog, "System")).toBeChecked();
  await expect(root).toHaveCSS("background-color", light);
});

async function spacing(page, height) {
  const rows = page.getByRole("row").filter({ has: page.getByRole("link") });
  await expect.poll(() => rows.evaluateAll(([first, second]) => {
    if (!second) return [];
    const a = first.getBoundingClientRect(), b = second.getBoundingClientRect();
    return [a.height, b.height, b.top - a.top];
  })).toEqual([height, height, height]);
}

test("short section labels preserve row alignment through the end of Activity", async ({ page, client, signIn }) => {
  const { id } = await client.send("GET", "/v1/drives/Field%20notes");
  await page.setViewportSize({ width: 640, height: 568 });
  await signIn();
  await page.goto(`${client.url}/activity/${id}`);
  const grid = page.getByRole("grid", { name: "Activity" });
  const heading = grid.locator(".heading").first();
  const entry = grid.locator(".row:not(.heading)").first();
  await expect(heading).toHaveCSS("height", "36px");
  await expect(entry).toHaveCSS("height", "48px");
  const start = await heading.boundingBox();
  expect((await entry.boundingBox()).y).toBe(start.y + start.height);
  await grid.evaluate((el) => { el.scrollTop = el.scrollHeight; });
  await expect.poll(() => grid.evaluate((el) => {
    const last = el.querySelector(".rows > :last-child");
    return last.getBoundingClientRect().bottom - last.parentElement.getBoundingClientRect().bottom;
  })).toBe(0);
});

test("changing spacing inside a file keeps its row visible on Back", async ({ page, client, signIn }) => {
  const drive = await client.drive(Object.fromEntries(Array.from({ length: 100 }, (_, i) => [`note-${i}.txt`, "hello"])));
  await signIn();
  await page.goto(drive.url());
  const last = row(page, "note-99.txt");
  await page.getByRole("grid").press("End");
  await expect(last).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(drive.url("note-99.txt"));
  const dialog = await preferences(page);
  await dialog.getByRole("combobox", { name: "Row spacing" }).selectOption("Spacious");
  await dialog.getByRole("button", { name: "Done" }).click();
  await page.goBack();
  await expect(last).toHaveAttribute("aria-selected", "true");
  await expect(last).toHaveCSS("height", "40px");
  await expect(last).toBeInViewport({ ratio: 1 });
});

for (const [view, compact, spacious] of [["files", 32, 40], ["search", 48, 56]]) {
  test(`row spacing in ${view} respects the keyboard, window resizing and reload`, async ({ page, client, signIn }) => {
    const drive = await client.drive(Object.fromEntries(Array.from({ length: 100 }, (_, i) => [`note-${i}.txt`, "hello"])));
    await signIn();
    await page.goto(drive.url("", view) + (view === "search" ? "?q=note" : ""));
    await spacing(page, compact);
    const desktop = page.viewportSize();
    const narrow = { width: 640, height: 720 };
    await page.setViewportSize(narrow);
    await spacing(page, compact);
    await page.setViewportSize(desktop);
    await spacing(page, compact);
    const grid = page.getByRole("grid");
    const last = page.getByRole("row", { selected: true });
    await grid.press("End");
    await expect(last).toBeFocused();
    await expect(last).toBeInViewport();
    const name = await last.getByRole("link").innerText();
    const dialog = await preferences(page);
    const density = dialog.getByRole("combobox", { name: "Row spacing" });
    await expect(density).toBeVisible();
    await expect(density).toHaveValue("Compact");
    await density.press("s");
    await expect(density).toHaveValue("Spacious");
    await dialog.getByRole("button", { name: "Done" }).click();
    await expect(last.getByRole("link")).toHaveText(name);
    await expect(last).toBeInViewport();
    await grid.press("Home");
    await spacing(page, spacious);
    await grid.press("End");
    await expect(last).toBeFocused();
    await expect(last).toBeInViewport();
    if (view === "files") await expect(row(page, "note-99.txt")).toBeFocused();
    await page.reload();
    await spacing(page, spacious);
    await page.setViewportSize(narrow);
    await spacing(page, spacious);
  });
}
