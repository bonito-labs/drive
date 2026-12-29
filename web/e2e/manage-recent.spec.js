import { drivesNav, expect, link, row, test } from "./helpers.js";

const recent = (page) => page.getByRole("region", { name: "Recently opened" });
const field = (page) => page.getByRole("searchbox");
const removeButton = (page, name) => recent(page).getByRole("button", { name: `Remove ${name} from recently opened`, exact: true });

async function visitFiles(page, drive, paths) {
  for (const path of paths) {
    await drivesNav(page).getByRole("link", { name: "Files", exact: true }).click();
    const parts = path.split("/");
    for (let i = 0; i < parts.length; i++) {
      await row(page, parts[i]).dblclick();
      await expect(page).toHaveURL(drive.url(parts.slice(0, i + 1).join("/")));
    }
    await expect(page.locator(".file-body, .folder").first()).toBeVisible();
  }
}

async function openDriveLink(page, other) {
  const nav = drivesNav(page);
  const choose = nav.getByRole("button", { name: "Switch drive…" });
  if (await choose.isVisible()) {
    await choose.click();
    await page.getByRole("searchbox", { name: "Filter drives" }).fill(other.name);
    await page.getByRole("dialog", { name: "My drives" }).getByRole("link").filter({ hasText: other.name }).click();
  } else {
    await nav.getByRole("link", { name: other.name, exact: true }).click();
  }
}

test("removing popover suggestions works with hover, Tab, Delete, Escape and keeps focus without writes", async ({ page, client, signIn, browserName }) => {
  const tab = browserName === "webkit" ? "Alt+Tab" : "Tab";
  await page.setViewportSize({ width: 640, height: 480 });
  const files = {
    "One.txt": "alpha",
    "Two.txt": "beta",
    "Three.txt": "gamma",
    "Four.txt": "delta",
    "Five.txt": "epsilon",
    "Six.txt": "zeta",
  };
  const drive = await client.drive(files);
  const original = Object.fromEntries(await Promise.all(
    Object.keys(files).map(async (name) => [name, await drive.stat(name)]),
  ));
  const writes = [];
  page.on("request", (req) => {
    if (req.method() !== "GET" && req.url().includes(drive.base)) writes.push(`${req.method()} ${req.url()}`);
  });
  await signIn();
  await page.goto(drive.url());
  await expect(link(page, "One.txt")).toBeVisible();
  await visitFiles(page, drive, ["One.txt", "Two.txt", "Three.txt", "Four.txt", "Five.txt", "Six.txt"]);
  await drivesNav(page).getByRole("link", { name: "Files", exact: true }).click();
  await expect(link(page, "One.txt")).toBeVisible();

  await field(page).click();
  const links = recent(page).getByRole("link");
  // Six items remembered, five displayed (newest first).
  await expect(links).toHaveText(["Six.txt", "Five.txt", "Four.txt", "Three.txt", "Two.txt"]);

  // Idle remove button stays hidden and non-destructive.
  const idleButton = removeButton(page, "Five.txt");
  await expect(idleButton).toHaveCSS("opacity", "0");
  await expect(idleButton).toHaveCSS("pointer-events", "none");

  // Hover reveals the neutral close action; clicking it keeps focus in the search input and popover open.
  await links.nth(1).hover();
  await expect(idleButton).toHaveCSS("opacity", "1");
  await expect(idleButton).toHaveCSS("pointer-events", "auto");
  const dangerColor = await page.evaluate(() => getComputedStyle(document.documentElement).getPropertyValue("--red").trim());
  const buttonColor = await idleButton.evaluate((el) => getComputedStyle(el).color);
  expect(buttonColor).not.toBe(dangerColor);
  await idleButton.click();
  await expect(field(page)).toBeFocused();
  await expect(links).toHaveText(["Six.txt", "Four.txt", "Three.txt", "Two.txt", "One.txt"]);

  // Popover does not overflow horizontally at 640px.
  expect(await recent(page).evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);

  // Arrow navigation and Escape still work.
  await field(page).press("ArrowDown");
  await expect(links.first()).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(field(page)).toBeFocused();
  await expect(recent(page)).toHaveCount(0);

  // Reopen, Tab to the remove button, Escape closes popover, then reopen and activate with Enter.
  await field(page).click();
  await field(page).press("ArrowDown");
  await expect(links.first()).toBeFocused();
  await page.keyboard.press(tab);
  await expect(removeButton(page, "Six.txt")).toBeFocused();
  await expect(removeButton(page, "Six.txt")).toHaveCSS("opacity", "1");
  await page.keyboard.press("Escape");
  await expect(field(page)).toBeFocused();
  await expect(recent(page)).toHaveCount(0);

  await field(page).click();
  await field(page).press("ArrowDown");
  await page.keyboard.press(tab);
  await page.keyboard.press("Enter");
  await expect(links).toHaveText(["Four.txt", "Three.txt", "Two.txt", "One.txt"]);
  await expect(links.first()).toBeFocused();

  // Delete on the last entry moves focus to the previous entry.
  await page.keyboard.press("ArrowUp");
  await expect(field(page)).toBeFocused();
  await field(page).press("ArrowDown");
  await page.keyboard.press("ArrowDown");
  await page.keyboard.press("ArrowDown");
  await page.keyboard.press("ArrowDown");
  await expect(links.last()).toHaveText("One.txt");
  await expect(links.last()).toBeFocused();
  await page.keyboard.press("Delete");
  await expect(links).toHaveText(["Four.txt", "Three.txt", "Two.txt"]);
  await expect(links.last()).toHaveText("Two.txt");
  await expect(links.last()).toBeFocused();

  // Deleting remaining items down to the final entry returns focus to the search input.
  await page.keyboard.press("Delete");
  await expect(links.last()).toHaveText("Three.txt");
  await expect(links.last()).toBeFocused();
  await page.keyboard.press("Delete");
  await expect(links.last()).toHaveText("Four.txt");
  await expect(links.last()).toBeFocused();
  await page.keyboard.press("Delete");
  await expect(recent(page)).toHaveCount(0);
  await expect(field(page)).toBeFocused();

  // No drive writes, and every file keeps its exact ID and bytes.
  expect(writes).toEqual([]);
  for (const [name, content] of Object.entries(files)) {
    expect((await drive.stat(name)).id).toBe(original[name].id);
    expect(await drive.read(name)).toBe(content);
  }

  // Visiting a removed file again brings it back.
  await row(page, "Six.txt").dblclick();
  await expect(page.getByText("zeta")).toBeVisible();
  await drivesNav(page).getByRole("link", { name: "Files", exact: true }).click();
  await field(page).click();
  await expect(links).toHaveText(["Six.txt"]);
});

test("search popover slides the 6th item in on last-slot removal and disambiguates duplicate names", async ({ page, client, signIn }) => {
  const drive = await client.drive({
    "One.txt": "1",
    "Two.txt": "2",
    "Three.txt": "3",
    "Four.txt": "4",
    "North/Map.txt": "north",
    "South/Map.txt": "south",
  });
  await signIn();
  await page.goto(drive.url());
  await expect(link(page, "One.txt")).toBeVisible();
  await visitFiles(page, drive, ["One.txt", "Two.txt", "Three.txt", "Four.txt", "North/Map.txt", "South/Map.txt"]);
  await drivesNav(page).getByRole("link", { name: "Files", exact: true }).click();

  await field(page).click();
  const links = recent(page).getByRole("link");
  // Double-clicking folders records them too: South/Map.txt, South, North/Map.txt, North, Four.txt (Three.txt is 6th).
  await expect(links).toHaveCount(5);
  await expect(links.nth(0)).toContainText("South");
  await expect(links.nth(2)).toContainText("North");
  await expect(links.last()).toHaveText("Four.txt");

  // Delete the last visible row (Four.txt); hidden 6th item (Three.txt) takes its slot and receives focus.
  await field(page).press("ArrowDown");
  for (let i = 0; i < 4; i++) await page.keyboard.press("ArrowDown");
  await expect(links.last()).toBeFocused();
  await page.keyboard.press("Delete");
  await expect(links.last()).toHaveText("Three.txt");
  await expect(links.last()).toBeFocused();

  // Removing one duplicate-named entry leaves the other intact without its folder suffix.
  const removeNorth = recent(page).getByRole("button", { name: "Remove Map.txt in North from recently opened", exact: true });
  await expect(recent(page).getByRole("button", { name: "Remove Map.txt in South from recently opened", exact: true })).toBeAttached();
  await links.nth(2).hover();
  await removeNorth.click();
  await expect(links.first()).toHaveText("Map.txt");
  await expect(links.filter({ hasText: "Map.txt" })).toHaveCount(1);
});

test("search page removal respects folder scope, drive isolation, and Show recent items", async ({ page, client, signIn }) => {
  const drive = await client.drive({
    "Desk/Plan.txt": "plans",
    "Desk/Notes.txt": "notes",
    "Other/Keep.txt": "keep",
  });
  const other = await client.drive({ "Timber.txt": "woods" });
  const writes = [];
  page.on("request", (req) => {
    if (req.method() !== "GET" && (req.url().includes(drive.base) || req.url().includes(other.base))) {
      writes.push(`${req.method()} ${req.url()}`);
    }
  });
  await signIn();
  await page.goto(other.url());
  await expect(link(page, "Timber.txt")).toBeVisible();
  await visitFiles(page, other, ["Timber.txt"]);

  // Switching to another drive never leaks visits from the previous drive.
  await openDriveLink(page, drive);
  await expect(link(page, "Desk")).toBeVisible();
  await field(page).click();
  await expect(recent(page)).toHaveCount(0);
  await page.keyboard.press("Escape");

  await visitFiles(page, drive, ["Other/Keep.txt", "Desk/Plan.txt", "Desk/Notes.txt"]);
  await page.goBack();
  await expect(page).toHaveURL(drive.url("Desk"));
  await page.getByRole("button", { name: "Folder actions" }).click();
  await page.getByRole("menuitem", { name: "Search this folder" }).click();
  const links = recent(page).getByRole("link");
  // Visiting Desk itself records Desk, which is outside Desk/ so only the files inside Desk appear.
  await expect(links).toHaveText(["Notes.txt", "Plan.txt"]);

  // Backspace removes the suggestion while the file stays on the drive.
  await links.first().focus();
  await page.keyboard.press("Backspace");
  await expect(links).toHaveText(["Plan.txt"]);
  await expect(links.first()).toBeFocused();

  // Widening to the whole drive keeps Other/Keep.txt (and visited folders) intact while Notes.txt stays removed.
  await page.getByRole("button", { name: "Search entire drive" }).click();
  await expect(links).toHaveText(["Desk", "Plan.txt", "Keep.txt", "Other"]);

  // Removing on the unscoped search page clears only the chosen item and keeps focus moving.
  await links.nth(1).hover();
  await removeButton(page, "Plan.txt").click();
  await expect(links).toHaveText(["Desk", "Keep.txt", "Other"]);
  await links.first().focus();
  await page.keyboard.press("Delete");
  await expect(links).toHaveText(["Keep.txt", "Other"]);
  await expect(links.first()).toBeFocused();
  await links.last().focus();
  await page.keyboard.press("Delete");
  await expect(links).toHaveText(["Keep.txt"]);
  await expect(links.first()).toBeFocused();

  // Removing the last item on the search page returns focus to search and restores the hint.
  await page.keyboard.press("Delete");
  await expect(recent(page)).toHaveCount(0);
  await expect(field(page)).toBeFocused();
  await expect(page.getByText("Search file names and text in this drive.")).toBeVisible();

  // Re-visit Keep.txt, then confirm turning off Show recent items hides and clears it.
  await visitFiles(page, drive, ["Other/Keep.txt"]);
  await drivesNav(page).getByRole("link", { name: "Files", exact: true }).click();
  await field(page).click();
  await expect(recent(page).getByRole("link")).toHaveText(["Keep.txt", "Other"]);
  await page.keyboard.press("Escape");
  await page.keyboard.press("Control+,");
  await page.getByRole("navigation", { name: "Settings" }).getByRole("link", { name: "Preferences" }).click();
  await page.getByRole("main", { name: "Preferences" }).getByRole("switch", { name: "Show recent items" }).click();
  await page.getByRole("main", { name: "Preferences" }).getByRole("button", { name: "Done" }).click();
  await field(page).click();
  await expect(recent(page)).toHaveCount(0);

  // Switching back to the other drive leaks nothing from the first drive.
  await openDriveLink(page, other);
  await expect(link(page, "Timber.txt")).toBeVisible();
  await field(page).click();
  await expect(recent(page)).toHaveCount(0);
  expect(writes).toEqual([]);
});

test("useOpenRecent preserves entry identity when moved after statID and ignores stale or modified clicks", async ({ page, client, signIn }) => {
  const drive = await client.drive({
    "North/Map.txt": "Birds",
    "Slow.txt": "Later",
  });
  const original = await drive.stat("North/Map.txt");
  const slow = await drive.stat("Slow.txt");
  await signIn();
  await page.goto(drive.url());
  await expect(link(page, "Slow.txt")).toBeVisible();
  await visitFiles(page, drive, ["North/Map.txt", "Slow.txt"]);
  await drivesNav(page).getByRole("link", { name: "Files", exact: true }).click();
  await field(page).click();

  // Stale statID reply after removing Slow.txt must not navigate or show an error toast.
  let releaseSlow;
  await page.route(`**${drive.base}/stat?id=${encodeURIComponent(slow.id)}`, async (route) => {
    await new Promise((resolve) => { releaseSlow = resolve; });
    await route.continue();
  }, { times: 1 });
  const slowLink = recent(page).getByRole("link", { name: "Slow.txt" });
  await slowLink.click();
  await expect.poll(() => Boolean(releaseSlow)).toBe(true);
  await slowLink.hover();
  await removeButton(page, "Slow.txt").click();
  await expect(recent(page).getByRole("link")).toHaveText(["Map.txt", "North"]);
  const resolved = page.waitForEvent("requestfinished", (request) => request.url().endsWith("/stat?id=" + encodeURIComponent(slow.id)));
  releaseSlow();
  await resolved;
  await expect(page).toHaveURL(drive.url());
  await expect(page.locator(".toast")).toHaveCount(0);

  // Modified click lets the browser handle the link without calling statID or navigating this tab.
  const mapLink = recent(page).getByRole("link", { name: "Map.txt" });
  const statCalls = [];
  const onRequest = (req) => {
    if (req.url().includes(`/stat?id=${encodeURIComponent(original.id)}`)) statCalls.push(req.url());
  };
  page.on("request", onRequest);
  const modifier = process.platform === "darwin" ? "Meta" : "Control";
  const popupPromise = page.context().waitForEvent("page", { timeout: 2_000 }).catch(() => null);
  await mapLink.click({ modifiers: [modifier] });
  const popup = await popupPromise;
  if (popup) await popup.close();
  expect(statCalls).toEqual([]);
  await expect(page).toHaveURL(drive.url());
  page.off("request", onRequest);

  // Race: North/Map.txt moves to Moved/Map.txt and a different file reuses North/Map.txt after statID resolves.
  if (!(await mapLink.isVisible())) await field(page).click();
  await page.route(`**${drive.base}/stat?id=${encodeURIComponent(original.id)}`, async (route) => {
    const response = await route.fetch();
    const stale = await response.json();
    expect(stale.path).toBe("North/Map.txt");
    await drive.commit([{ kind: "move", id: original.id, base: original.rev, to: "Moved/Map.txt" }]);
    await drive.write("North/Map.txt", "Impostor");
    await route.fulfill({ response, json: stale });
  }, { times: 1 });
  await mapLink.click();
  await expect(page).toHaveURL(drive.url("Moved/Map.txt"));
  await expect(page.getByText("Birds", { exact: true })).toBeVisible();
  await expect(page.getByText("Impostor")).toHaveCount(0);
  expect((await drive.stat("Moved/Map.txt")).id).toBe(original.id);
  expect((await drive.stat("North/Map.txt")).id).not.toBe(original.id);
  expect(await drive.read("North/Map.txt")).toBe("Impostor");
});
