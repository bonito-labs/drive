import { drivesNav, expect, link, row, test } from "./helpers.js";

const recent = (page) => page.getByRole("region", { name: "Recently opened" });
const field = (page) => page.getByRole("searchbox");

test("opening search keeps it private to the drive and uses the local keyboard shortcut", async ({ client, signIn, page }) => {
  const drive = await client.drive({ "Coast.txt": "Salt marshes" });
  const other = await client.drive({ "Forest.txt": "Redwoods" });
  await page.addInitScript(() => Object.defineProperty(navigator, "platform", { value: "Win32" }));
  await signIn();
  await page.goto(drive.url("Coast.txt"));
  await expect(page.getByText("Salt marshes")).toBeVisible();
  await expect(field(page)).toHaveAttribute("aria-keyshortcuts", "Control+k");
  await expect(page.locator(".search kbd")).toHaveText("Ctrl K");
  await drivesNav(page).getByRole("link", { name: "Files" }).click();
  await field(page).click();
  await expect(recent(page)).toContainText("Coast.txt");
  await page.keyboard.press("Escape");
  const nav = drivesNav(page);
  const choose = nav.getByRole("button", { name: "Switch drive…" });
  if (await choose.isVisible()) {
    await choose.click();
    await page.getByRole("searchbox", { name: "Filter drives" }).fill(other.name);
    await page.getByRole("dialog", { name: "My drives" }).getByRole("link").filter({ hasText: other.name }).click();
  } else await nav.getByRole("link", { name: other.name, exact: true }).click();
  await expect(link(page, "Forest.txt")).toBeVisible();
  await field(page).click();
  await expect(recent(page)).toHaveCount(0);
});

test("a late response cannot take the place of a newer choice", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "A.txt": "First", "B.txt": "Second" });
  await signIn();
  await page.goto(drive.url());
  for (const name of ["A.txt", "B.txt"]) {
    await row(page, name).dblclick();
    await expect(page).toHaveURL(drive.url(name));
    await page.goBack();
  }
  await field(page).click();
  const links = recent(page).getByRole("link");
  await expect(links).toHaveText(["B.txt", "A.txt"]);
  const pending = [];
  await page.route(/\/stat\?id=/, (route) => pending.push(route));
  await links.first().click();
  await links.last().click();
  await expect.poll(() => pending.length).toBe(2);
  const finished = page.waitForResponse((response) => response.url() === pending[0].request().url());
  await pending[0].continue();
  await finished;
  await pending[1].continue();
  await expect(page).toHaveURL(drive.url("A.txt"));
  await expect(page.getByText("First")).toBeVisible();
});

test("jump back from search without remembering previews or typing a name", async ({ client, signIn, page }) => {
  const drive = await client.drive({ "README.md": "# Sample", "Coast.txt": "Salt marshes", "Notes/": "" });
  await signIn();
  await page.goto(drive.url());
  await expect(page.getByRole("heading", { name: "Sample" })).toBeVisible();
  await row(page, "Coast.txt").click();
  await page.keyboard.press("Control+k");
  await expect(field(page)).toBeFocused();
  await expect(recent(page)).toHaveCount(0);
  await field(page).press("Escape");
  await row(page, "Coast.txt").dblclick();
  await expect(page.getByText("Salt marshes")).toBeVisible();
  await page.goBack();
  await row(page, "Notes").dblclick();
  await expect(page).toHaveURL(drive.url("Notes"));
  await page.keyboard.press("Control+k");
  const links = recent(page).getByRole("link");
  await expect(links).toHaveText(["Coast.txt"]);
  await field(page).press("ArrowDown");
  await expect(links.first()).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(field(page)).toBeFocused();
  await expect(recent(page)).toHaveCount(0);
  await expect(page).toHaveURL(drive.url("Notes"));
  await page.keyboard.press("Control+k");
  await field(page).press("Enter");
  await expect(page).toHaveURL(drive.url("Coast.txt"));
  await field(page).click();
  await expect(links).toHaveText(["Notes"]);
  await field(page).fill("Sample");
  await expect(recent(page)).toHaveCount(0);
  await expect(link(page, "README.md")).toBeVisible();
});

test("opened files follow their IDs through renames and replacements in another tab", async ({ client, signIn, page }) => {
  const drive = await client.drive({ "North/Map.txt": "Birds", "South/Map.txt": "Deer" });
  await signIn();
  await page.goto(drive.url("North/Map.txt"));
  await expect(page.getByText("Birds")).toBeVisible();
  await drivesNav(page).getByRole("link", { name: "Files" }).click();
  await row(page, "South").dblclick();
  await row(page, "Map.txt").dblclick();
  await expect(page.getByText("Deer")).toBeVisible();
  await drivesNav(page).getByRole("link", { name: "Files" }).click();
  await field(page).click();
  const links = recent(page).getByRole("link").filter({ hasText: "Map.txt" });
  await expect(links).toHaveCount(2);
  await expect(links.nth(0)).toContainText("South");
  await expect(links.nth(1)).toContainText("North");
  const north = await drive.stat("North");
  await drive.commit([{ kind: "move", id: north.id, base: north.rev, to: "Delta #2" }]);
  await expect(links.nth(1)).toContainText("Delta #2");
  const south = await drive.stat("South/Map.txt");
  await drive.commit([{ kind: "delete", id: south.id, base: south.rev }]);
  await drive.write("South/Map.txt", "Different");
  await expect(links).toHaveCount(1);
  await links.first().click();
  await expect(page).toHaveURL(drive.url("Delta #2/Map.txt"));
  await expect(page.getByText("Birds")).toBeVisible();
  await expect(recent(page)).toHaveCount(0);
});

for (const width of [640, 1031]) {
  test(`empty search at ${width}px stays inside its folder and forgets visits on reload`, async ({ client, signIn, page }) => {
    await page.setViewportSize({ width, height: 540 });
    const drive = await client.drive({ "Desk/Plan.txt": "Plans", "Desktop/A.txt": "First" });
    await signIn();
    await page.goto(drive.url("Desktop/A.txt"));
    await expect(page.getByText("First")).toBeVisible();
    await drivesNav(page).getByRole("link", { name: "Files" }).click();
    for (const name of ["Desk", "Plan.txt"]) await row(page, name).dblclick();
    await expect(page.getByText("Plans")).toBeVisible();
    await page.goBack();
    await page.getByRole("button", { name: "Folder actions" }).click();
    await page.getByRole("menuitem", { name: "Search this folder" }).click();
    await expect(recent(page).getByRole("link")).toHaveText(["Plan.txt"]);
    await page.keyboard.press("Control+k");
    await expect(field(page)).toBeFocused();
    await page.getByRole("button", { name: "Search entire drive" }).click();
    await expect(recent(page).getByRole("link", { name: "A.txt" })).toBeVisible();
    await page.reload();
    await expect(field(page)).toBeVisible();
    await expect(recent(page)).toHaveCount(0);
    await expect(page.getByText("Search file names and text in this drive.")).toBeVisible();
  });
}
