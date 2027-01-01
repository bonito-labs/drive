import { drivesNav, expect, link, row, test } from "./helpers.js";

const preferences = (page) => page.getByRole("main", { name: "Preferences" });
const picker = (page, name) => preferences(page).getByRole("combobox", { name, exact: true });
const toggle = (page, name) => preferences(page).getByRole("switch", { name });
const done = (page) => preferences(page).getByRole("button", { name: "Done" });
const view = (page) => page.getByRole("button", { name: "View options" });
const files = (page) => page.getByRole("grid", { name: "Files" });

async function closePreferences(page) {
  await done(page).click();
  // Settings closes on popstate without changing the URL. Wait for the file
  // view before a reload or keyboard shortcut can act on the old entry.
  await expect(preferences(page)).toHaveCount(0);
}

async function open(page) {
  await page.keyboard.press("Control+,");
  await page.getByRole("navigation", { name: "Settings" }).getByRole("link", { name: "Preferences" }).click();
  await expect(preferences(page)).toBeVisible();
}

test("startup uses the same drive as My drives and leaves direct links alone", async ({ page, client, signIn }) => {
  const first = await client.drive({ "First.txt": "Work in progress" });
  const second = await client.drive({ "Plan.txt": "Brief" });
  await signIn();
  await page.goto(first.url("First.txt") + "?edit=1");
  const edit = page.getByRole("textbox", { name: "Text of First.txt" });
  await edit.fill("Unfinished changes");
  await open(page);
  await picker(page, "Drive").selectOption(second.id);
  await picker(page, "Open to").selectOption("activity");
  await page.getByRole("navigation", { name: "Settings" }).getByRole("link", { name: "My drives" }).click();
  const startup = page.getByRole("combobox", { name: "Open at startup" });
  await expect(startup).toHaveValue(second.id);
  await startup.selectOption(first.id);
  await page.getByRole("navigation", { name: "Settings" }).getByRole("link", { name: "Preferences" }).click();
  await expect(picker(page, "Drive")).toHaveValue(first.id);
  await picker(page, "Drive").selectOption(second.id);
  await closePreferences(page);
  await expect(edit).toHaveValue("Unfinished changes");
  expect(await first.read("First.txt")).toBe("Work in progress");
  await page.goto(client.url);
  await expect(page).toHaveURL(second.url("", "activity"));
  await page.goto(first.url("First.txt"));
  await expect(page).toHaveURL(first.url("First.txt"));
  await expect(page.getByText("Work in progress")).toBeVisible();
  await page.goto(first.url());
  await expect(link(page, "First.txt")).toBeVisible();
  await open(page);
  await picker(page, "Drive").selectOption("");
  await picker(page, "Open to").selectOption("files");
  await closePreferences(page);
  await page.goto(client.url);
  await expect(page).toHaveURL(first.url());
});

test("sorting from headers, View options and Preferences stays in sync and keeps the selected file", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Mango/": "", "Apricot.txt": "Longer than a plum", "Plum.txt": "Short" });
  await signIn();
  await page.goto(drive.url());
  const names = files(page).getByRole("link");
  await expect(names).toHaveText(["Mango", "Apricot.txt", "Plum.txt"]);
  await link(page, "Plum.txt").click();
  const header = (name) => files(page).getByRole("columnheader", { name });
  await header("When").getByRole("button").click();
  await open(page);
  await expect(picker(page, "Sort by")).toHaveValue("changed");
  await picker(page, "Sort by").selectOption("name");
  await toggle(page, "Folders first").click();
  await closePreferences(page);
  await expect(names).toHaveText(["Apricot.txt", "Mango", "Plum.txt"]);
  await expect(row(page, "Plum.txt")).toHaveAttribute("aria-selected", "true");
  await view(page).press("Enter");
  const option = (name) => page.getByRole("menuitemradio", { name, exact: true });
  await expect(option("A to Z")).toHaveAttribute("aria-checked", "true");
  await option("Z to A").press("Enter");
  await expect(header("Name")).toHaveAttribute("aria-sort", "descending");
  await expect(names).toHaveText(["Plum.txt", "Mango", "Apricot.txt"]);
  await header("Changed by").getByRole("button").click();
  await expect(header("Changed by")).toHaveAttribute("aria-sort", "ascending");
  await view(page).click();
  await option("Size").click();
  await view(page).click();
  await expect(option("Largest first")).toHaveAttribute("aria-checked", "true");
  await option("Smallest first").click();
  await view(page).click();
  await page.getByRole("menuitem", { name: "Show folders first" }).click();
  await view(page).click();
  await page.getByRole("menuitem", { name: "Preferences…" }).click();
  await expect(picker(page, "Sort by")).toHaveValue("-size");
  await expect(toggle(page, "Folders first")).toBeChecked();
  await closePreferences(page);
  await page.reload();
  await expect(names).toHaveText(["Mango", "Plum.txt", "Apricot.txt"]);
});

test("hiding the preview stops folder reads and keeps Quick Look and the list selection", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Proofs/Leaflet.md": "Approved", "Paper.txt": "Recycled" });
  await signIn();
  await page.goto(drive.url());
  await link(page, "Paper.txt").click();
  await expect(page.locator(".split-detail")).toContainText("Recycled");
  await open(page);
  await toggle(page, "Show preview pane").click();
  await closePreferences(page);
  await expect(page.locator(".split-detail")).toHaveCount(0);
  await expect(row(page, "Paper.txt")).toHaveAttribute("aria-selected", "true");
  await expect(files(page).getByRole("columnheader")).toHaveText(["Name", "Changed by", "When", "Size"]);
  const samples = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (url.pathname.endsWith("/entries") && url.searchParams.get("folder") === "Proofs") samples.push(url);
  });
  await link(page, "Proofs").click();
  await expect(row(page, "Proofs")).toHaveAttribute("aria-selected", "true");
  await open(page);
  const columns = preferences(page).locator("summary").filter({ hasText: "Columns" });
  await expect(columns).toContainText("All columns");
  await columns.press("Enter");
  const optional = preferences(page).getByRole("group", { name: "Optional columns" });
  await expect(optional).toBeInViewport({ ratio: 1 });
  for (const name of ["Changed by", "When", "Size"]) await optional.getByRole("checkbox", { name }).uncheck();
  await expect(columns).toContainText("Name only");
  await optional.getByRole("checkbox", { name: "Size" }).check();
  await expect(columns).toContainText("Name, Size");
  await columns.press("Space");
  await expect(optional).toBeHidden();
  await closePreferences(page);
  await expect(files(page).getByRole("columnheader")).toHaveText(["Name", "Size"]);
  expect(samples).toHaveLength(0);
  await row(page, "Proofs").press("Space");
  const look = page.getByRole("dialog", { name: "Quick look at Proofs" });
  await expect(look.getByRole("link", { name: "Leaflet.md" })).toBeVisible();
  expect(samples).toHaveLength(1);
  await page.keyboard.press("Escape");
  await page.reload();
  await expect(files(page).getByRole("columnheader")).toHaveText(["Name", "Size"]);
  await expect(page.locator(".split-detail")).toHaveCount(0);
  await link(page, "Paper.txt").click();
  await view(page).click();
  await page.getByRole("menuitem", { name: "Show preview pane" }).click();
  await expect(page.locator(".split-detail")).toContainText("Recycled");
  await expect(files(page).getByRole("columnheader")).toHaveText(["Name", "Size"]);
});

test("resetting pane and column widths leaves choices and work intact", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Notes.md": "A long article" });
  await signIn();
  await page.evaluate(() => {
    localStorage.setItem("bonito.sidebar", "260");
    localStorage.setItem("bonito.split", "610");
    localStorage.setItem("bonito.columns", JSON.stringify({ changed: 160 }));
    localStorage.setItem("bonito.sort", JSON.stringify({ by: "changed", reversed: true }));
    localStorage.setItem("bonito.preferences", JSON.stringify({ appearance: "Light", spacing: "Spacious" }));
  });
  await page.goto(drive.url());
  const changed = files(page).getByRole("columnheader", { name: "When" });
  await expect(changed).toHaveCSS("width", "160px");
  await expect(page.locator(".split-list")).toHaveCSS("width", "610px");
  await link(page, "Notes.md").click();
  await open(page);
  await expect(picker(page, "Sort by")).toHaveValue("-changed");
  await expect(picker(page, "Row spacing")).toHaveValue("Spacious");
  await preferences(page).getByRole("button", { name: "Reset widths" }).click();
  await expect(preferences(page).getByRole("status")).toHaveText("Widths reset.");
  await closePreferences(page);
  await expect(row(page, "Notes.md")).toHaveAttribute("aria-selected", "true");
  await expect(changed).toHaveCSS("width", "92px");
  await expect(page.locator(".split-list")).not.toHaveCSS("width", "610px");
  expect(await page.evaluate(() => ["sidebar", "split", "columns"].map((key) => localStorage.getItem("bonito." + key)))).toEqual([null, null, null]);
  await page.reload();
  await expect(changed).toHaveAttribute("aria-sort", "ascending");
  await expect(row(page, "Notes.md")).toHaveCSS("height", "40px");
});

for (const width of [640, 1024]) {
  test(`current-folder search at ${width}px can still reach the whole drive`, async ({ client, signIn, page }) => {
    const drive = await client.drive({ "Plans #1/Inside.txt": "Marble copy", "Plans #1 annex/Outside.txt": "Marble stone" });
    await page.setViewportSize({ width, height: 650 });
    await signIn();
    await page.goto(drive.url("Plans #1"));
    await expect(link(page, "Inside.txt")).toBeVisible();
    await open(page);
    await picker(page, "Look in").selectOption("folder");
    await closePreferences(page);
    await page.reload();
    await expect(link(page, "Inside.txt")).toBeVisible();
    if (width === 640) await page.getByRole("searchbox", { name: "Search in Plans #1" }).click();
    else await page.keyboard.press("Control+k");
    const search = page.getByRole("searchbox", { name: "Search in Plans #1" });
    await expect(search).toBeFocused();
    await search.fill("marble");
    await expect(page).toHaveURL(drive.url("Plans #1", "search") + "?q=marble");
    const results = page.getByRole("grid", { name: "Results" });
    await expect(results).toContainText("Inside.txt");
    await expect(results).not.toContainText("Outside.txt");
    await page.getByRole("button", { name: "Search entire drive" }).click();
    await expect(results).toContainText("Outside.txt");
    await page.goBack();
    await expect(page).toHaveURL(drive.url("Plans #1"));
    await row(page, "Inside.txt").dblclick();
    await expect(page.getByText("Marble copy")).toBeVisible();
    await page.keyboard.press("Control+k");
    await search.press("Escape");
    await expect(page).toHaveURL(drive.url("Plans #1/Inside.txt"));
    await search.fill("marble");
    await expect(results).toContainText("Inside.txt");
    await search.press("Escape");
    await expect(page).toHaveURL(drive.url("Plans #1/Inside.txt"));
    await drivesNav(page).getByRole("link", { name: "Files" }).click();
    await expect(page.getByRole("searchbox", { name: "Search this drive" })).toBeVisible();
  });
}

test("turning off recent items clears prior visits and forgets new ones", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Ad.md": "First draft", "Book.md": "Manuscript" });
  await signIn();
  await page.goto(drive.url());
  const recent = page.getByRole("region", { name: "Recently opened" });
  async function visit(name) {
    await row(page, name).dblclick();
    await expect(page).toHaveURL(drive.url(name));
    await expect(page.getByText(name === "Ad.md" ? "First draft" : "Manuscript")).toBeVisible();
    await page.goBack();
    await expect(link(page, name)).toBeVisible();
    await page.keyboard.press("Control+k");
    await expect(page.getByRole("searchbox")).toBeFocused();
  }
  async function switchRecent() {
    await page.keyboard.press("Escape");
    await open(page);
    await toggle(page, "Show recent items").click();
    await closePreferences(page);
  }
  await visit("Ad.md");
  await expect(recent.getByRole("link")).toHaveText(["Ad.md"]);
  await switchRecent();
  await visit("Book.md");
  await expect(recent).toHaveCount(0);
  await switchRecent();
  await page.keyboard.press("Control+k");
  await expect(page.getByRole("searchbox")).toBeFocused();
  await expect(recent).toHaveCount(0);
  await page.keyboard.press("Escape");
  await visit("Book.md");
  await expect(recent.getByRole("link")).toHaveText(["Book.md"]);
});

test("preference labels and values use the file list type and keep keyboard focus visible", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Cover.md": "Draft" });
  await signIn();
  await page.setViewportSize({ width: 1024, height: 740 });
  await page.goto(drive.url());
  const type = (node) => {
    const { fontFamily, fontSize, fontWeight, letterSpacing } = getComputedStyle(node);
    return { fontFamily, fontSize, fontWeight, letterSpacing };
  };
  const fileType = await link(page, "Cover.md").evaluate(type);
  await open(page);
  const panel = preferences(page);
  const driveChoice = picker(page, "Drive");
  for (const item of [panel.getByText("Show recent items", { exact: true }), driveChoice, picker(page, "Look in")]) {
    expect(await item.evaluate(type)).toEqual(fileType);
  }
  const system = panel.getByRole("radio", { name: "System" });
  await system.press("ArrowRight");
  const light = panel.getByRole("radio", { name: "Light" });
  await expect(light).toBeChecked();
  const themes = panel.getByRole("radiogroup", { name: "Appearance" });
  await expect(themes.locator(".choice-name .icon")).toHaveCount(0);
  await expect(themes.getByRole("radio", { checked: true })).toHaveAccessibleName("Light");
  const displays = await themes.locator(".theme-preview").evaluateAll((items) =>
    items.map((item) => getComputedStyle(item, "::after").boxShadow !== "none"));
  expect(displays).toEqual([false, true, false]);
  await expect(themes.locator("label:has(:checked) .choice-name")).toHaveText("Light");
  expect(await light.evaluate((el) => parseFloat(getComputedStyle(el.closest("label")).outlineWidth))).toBeGreaterThan(0);
  await light.press("Tab");
  await expect(driveChoice).toBeFocused();
  expect(await driveChoice.evaluate((el) => parseFloat(getComputedStyle(el).outlineWidth))).toBeGreaterThan(0);
  await expect(done(page)).toBeInViewport({ ratio: 1 });
});

test("long folder names leave room for View options and a single column of settings", async ({ page, client, signIn }) => {
  const folder = "Production " + "archive ".repeat(12) + "2026";
  const drive = await client.drive({ [folder + "/Order.txt"]: "Ready" });
  await signIn();
  await page.goto(drive.url(folder));
  await expect(link(page, "Order.txt")).toBeVisible();
  const location = page.getByRole("navigation", { name: "Location" }).getByRole("link", { name: folder });
  const actions = page.getByRole("button", { name: "Folder actions" });
  for (const width of [640, 800, 960, 1024, 1360]) {
    await page.setViewportSize({ width, height: 600 });
    await expect(actions).toBeInViewport({ ratio: 1 });
    await expect(location).toBeVisible();
    await expect.poll(async () => (await location.boundingBox()).x + (await location.boundingBox()).width - (await actions.boundingBox()).x).toBeLessThanOrEqual(0);
    await actions.click();
    await page.getByRole("menuitem", { name: "View options…" }).click();
    await page.getByRole("menuitem", { name: "Preferences…" }).click();
    const panel = preferences(page);
    const names = panel.getByRole("heading", { level: 2 });
    await expect(names).toHaveText(["Appearance", "Startup", "Search", "Files"]);
    const rects = await names.evaluateAll((headings) => headings.map((h) => h.getBoundingClientRect()));
    expect(rects.every(({ x, y }, i) => x === rects[0].x && (!i || y > rects[i - 1].y))).toBeTruthy();
    expect(await panel.locator(".settings").evaluate((el) => el.scrollWidth - el.clientWidth)).toBe(0);
    await done(page).scrollIntoViewIfNeeded();
    await expect(done(page)).toBeInViewport({ ratio: 1 });
    await closePreferences(page);
    await expect(page).toHaveURL(drive.url(folder));
    await expect(link(page, "Order.txt")).toBeVisible();
  }
});

test("a full-width file list keeps the actions for a group of selected files", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "First.txt": "One", "Second.txt": "Two", "Third.txt": "Three" });
  await signIn();
  await page.goto(drive.url());
  await view(page).click();
  await page.getByRole("menuitem", { name: "Hide preview pane" }).click();
  await link(page, "First.txt").click();
  await row(page, "First.txt").press("Shift+ArrowDown");
  const group = page.getByRole("group", { name: "Selected" });
  await expect(group.getByRole("status")).toContainText("2 items selected");
  await expect(group.getByRole("button", { name: "Download" })).toBeVisible();
  await group.getByRole("button", { name: "Move…" }).click();
  await expect(page.getByRole("dialog", { name: "Move 2 items" })).toBeVisible();
  await page.keyboard.press("Escape");
  await view(page).click();
  await page.getByRole("menuitem", { name: "Show preview pane" }).click();
  await expect(group).toHaveCount(0);
  await expect(page.locator(".split-detail").getByRole("status")).toHaveText("2 items selected");
  await view(page).click();
  await page.getByRole("menuitem", { name: "Hide preview pane" }).click();
  await page.setViewportSize({ width: 641, height: 480 });
  const trash = group.getByRole("button", { name: "Move to trash" });
  await expect(trash).toBeInViewport({ ratio: 1 });
  await trash.click();
  await expect(files(page).getByRole("link")).toHaveText(["Third.txt"]);
  await page.getByRole("button", { name: "Undo", exact: true }).click();
  await expect(files(page).getByRole("link")).toHaveText(["First.txt", "Second.txt", "Third.txt"]);
  expect(await drive.read("First.txt")).toBe("One");
  expect(await drive.read("Second.txt")).toBe("Two");
});
