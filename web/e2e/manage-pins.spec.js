import { drivesNav, expect, link, row, test, toast } from "./helpers.js";

const pinRows = (page) => drivesNav(page).locator(".pin-row");
const pinLinks = (page) => drivesNav(page).locator(".pin-row > a.place");
const pinLink = (page, name) => drivesNav(page).getByRole("link", { name, exact: true });
const pinMenuButton = (page, name) => drivesNav(page).getByRole("button", { name: `Actions for ${name}`, exact: true });
const menuItem = (page, name) => page.getByRole("menuitem", { name, exact: true });

async function seedPins(page, drive, ids) {
  const me = await page.evaluate(() => fetch("/v1/me").then((r) => r.json()));
  await page.evaluate(({ userID, driveID, ids }) => {
    localStorage.setItem(`bonito.pins.${userID}.${driveID}`, JSON.stringify(ids));
    dispatchEvent(new Event("bonito-pins"));
  }, { userID: me.user.id, driveID: drive.id, ids });
}

async function pinKeys(page) {
  return page.evaluate(() => Object.keys(localStorage).filter((key) => key.startsWith("bonito.pins.")));
}

async function switchTo(page, name) {
  const nav = drivesNav(page);
  const picker = nav.getByRole("button", { name: "Switch drive…" });
  if (!(await picker.isVisible())) return nav.getByRole("link", { name, exact: true }).click();
  await picker.click();
  const dialog = page.getByRole("dialog", { name: "My drives" });
  await dialog.getByRole("searchbox", { name: "Filter drives" }).fill(name);
  await dialog.getByRole("link").filter({ hasText: name }).click();
}

test("distinguishes duplicate names and duplicate ancestors while keeping unique pins quiet", async ({ page, client, signIn }) => {
  const drive = await client.drive({
    "Notes/root.md": "root",
    "Alpha/Notes/a.md": "a",
    "Beta/Notes/b.md": "b",
    "Team/Docs/Shared/s1.md": "s1",
    "Team/Archive/Docs/Shared/s2.md": "s2",
    "Unique/u.md": "u",
  });
  const paths = ["Notes", "Alpha/Notes", "Beta/Notes", "Team/Docs/Shared", "Team/Archive/Docs/Shared", "Unique"];
  const stats = await Promise.all(paths.map((p) => drive.stat(p)));
  await signIn();
  await page.goto(drive.url());
  await seedPins(page, drive, stats.map((s) => s.id));

  await expect(pinRows(page)).toHaveCount(6);
  // Unique pin keeps its plain name with no parent context.
  await expect(pinLink(page, "Unique")).toBeVisible();
  await expect(pinRows(page).filter({ hasText: "Unique" }).locator(".pin-place")).toHaveCount(0);

  // Duplicate names get distinct short parent labels, including root and duplicate ancestors.
  const notesContexts = await pinRows(page).filter({ has: page.locator('a.place > bdi', { hasText: /^Notes$/ }) }).locator(".pin-place").allTextContents();
  expect(notesContexts).toEqual([drive.name, "Alpha", "Beta"]);

  const sharedContexts = await pinRows(page).filter({ has: page.locator('a.place > bdi', { hasText: /^Shared$/ }) }).locator(".pin-place").allTextContents();
  expect(sharedContexts).toEqual(["Docs", "Archive"]);

  // Modified click stays an ordinary link click without client-side navigation.
  const unique = pinLink(page, "Unique");
  const prevented = await unique.evaluate((el) => {
    const event = new MouseEvent("click", { bubbles: true, cancelable: true, metaKey: true, ctrlKey: true });
    el.addEventListener("click", (e) => {
      if (e.defaultPrevented) return;
      e.preventDefault(); // stop the browser from actually opening a tab during synthetic dispatch
      el.dataset.unhandled = "yes";
    }, { once: true });
    el.dispatchEvent(event);
    return el.dataset.unhandled === "yes";
  });
  expect(prevented).toBe(true);
  await expect(page).toHaveURL(drive.url());

  // Ordinary click opens the folder.
  await unique.click();
  await expect(link(page, "u.md")).toBeVisible();
});

test("reorders and unpins 20 folders without rereading entries, restores focus, and persists across reload", async ({ page, client, signIn, browserName }) => {
  const tabKey = browserName === "webkit" ? "Alt+Tab" : "Tab";
  const names = Array.from({ length: 20 }, (_, i) => `Folder ${String(i + 1).padStart(2, "0")}`);
  const files = Object.fromEntries(names.map((name) => [`${name}/`, ""]));
  const drive = await client.drive(files);
  const stats = await Promise.all(names.map((name) => drive.stat(name)));

  await signIn();
  await page.goto(drive.url());
  await seedPins(page, drive, stats.map((s) => s.id));
  await expect(pinRows(page)).toHaveCount(20);

  let statCalls = 0;
  let commitCalls = 0;
  page.on("request", (req) => {
    if (req.url().includes("/stat?id=")) statCalls++;
    if (req.method() === "POST" && req.url().includes("/commits")) commitCalls++;
  });

  // First item cannot move up; last item cannot move down.
  await pinLink(page, "Folder 01").focus();
  await page.keyboard.press("Shift+F10");
  await expect(menuItem(page, "Move up")).toHaveAttribute("aria-disabled", "true");
  await expect(menuItem(page, "Move down")).toHaveAttribute("aria-disabled", "false");
  await page.keyboard.press("Escape");
  await expect(pinLink(page, "Folder 01")).toBeFocused();

  await pinLink(page, "Folder 20").focus();
  await page.keyboard.press("Shift+F10");
  await expect(menuItem(page, "Move down")).toHaveAttribute("aria-disabled", "true");
  await expect(menuItem(page, "Move up")).toHaveAttribute("aria-disabled", "false");
  await page.keyboard.press("Escape");
  await expect(pinLink(page, "Folder 20")).toBeFocused();

  // Reorder via hover/focus menu button and verify focus stays on the moved item's button.
  await pinLink(page, "Folder 03").focus();
  await page.keyboard.press(tabKey);
  await expect(pinMenuButton(page, "Folder 03")).toBeFocused();
  await page.keyboard.press("Enter");
  await menuItem(page, "Move up").click();
  await expect(pinLinks(page).nth(1)).toHaveText("Folder 03");
  await expect(pinMenuButton(page, "Folder 03")).toBeFocused();

  // Reorder via Shift+F10 on the link and verify focus stays on the moved item's link.
  await pinLink(page, "Folder 03").focus();
  await page.keyboard.press("Shift+F10");
  await menuItem(page, "Move down").click();
  await expect(pinLinks(page).nth(2)).toHaveText("Folder 03");
  await expect(pinLink(page, "Folder 03")).toBeFocused();

  // Move Folder 02 above Folder 01 via click on its menu button.
  await pinRows(page).nth(1).hover();
  await pinMenuButton(page, "Folder 02").click();
  await menuItem(page, "Move up").click();
  await expect(pinLinks(page).nth(0)).toHaveText("Folder 02");
  await expect(pinLinks(page).nth(1)).toHaveText("Folder 01");
  await expect(pinMenuButton(page, "Folder 02")).toBeFocused();

  // Unpin the first item and verify focus moves to its neighbor.
  await pinLink(page, "Folder 02").focus();
  await page.keyboard.press("Shift+F10");
  await menuItem(page, "Unpin from sidebar").click();
  await expect(pinRows(page)).toHaveCount(19);
  await expect(pinLink(page, "Folder 01")).toBeFocused();
  await expect(toast(page, "Unpinned from the sidebar.")).toBeVisible();

  // Zero rereads and zero server commits during reorder and unpin.
  expect(statCalls).toBe(0);
  expect(commitCalls).toBe(0);

  // Only the existing stable ID list key is stored.
  const keys = await pinKeys(page);
  expect(keys).toHaveLength(1);
  const stored = await page.evaluate((key) => JSON.parse(localStorage.getItem(key)), keys[0]);
  expect(stored).toEqual(stats.filter((_, i) => i !== 1).map((s) => s.id));

  // Order and removal persist across reload.
  await page.reload();
  await expect(pinRows(page)).toHaveCount(19);
  await expect(pinLinks(page).nth(0)).toHaveText("Folder 01");
  await expect(pinLinks(page).nth(1)).toHaveText("Folder 03");
});

test("unpinning the last pin restores focus to an adjacent sidebar place", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Solo/": "" });
  const solo = await drive.stat("Solo");
  await signIn();
  await page.goto(drive.url());
  await seedPins(page, drive, [solo.id]);
  await expect(pinLink(page, "Solo")).toBeVisible();

  await pinLink(page, "Solo").focus();
  await page.keyboard.press("Shift+F10");
  await menuItem(page, "Unpin from sidebar").click();
  await expect(drivesNav(page).getByText("Pinned")).toHaveCount(0);
  expect(await pinKeys(page)).toEqual([]);
  const focusedInNav = await page.evaluate(() => Boolean(document.activeElement?.closest('nav[aria-label="Drive"]')?.contains(document.activeElement) && document.activeElement.matches("a.place, button.place")));
  expect(focusedInNav).toBe(true);
});

test("Show in folder follows a moved pin and does not steal focus back to the sidebar", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Research/Expeditions/Plan.md": "Sample", "Archive/": "" });
  const folder = await drive.stat("Research/Expeditions");
  await signIn();
  await page.goto(drive.url());
  await seedPins(page, drive, [folder.id]);
  await expect(pinLink(page, "Expeditions")).toBeVisible();

  // Move the pinned folder and open Show in folder via right-click menu.
  await drive.commit([{ kind: "move", id: folder.id, base: folder.rev, to: "Archive/Field Notes" }]);
  await expect(pinLink(page, "Field Notes")).toBeVisible();
  await pinLink(page, "Field Notes").click({ button: "right" });
  await menuItem(page, "Show in folder").click();

  await expect(page).toHaveURL(drive.url("Archive"));
  await expect(row(page, "Field Notes")).toHaveAttribute("aria-selected", "true");
  // Moving focus to the workspace stays there even when pins update.
  await row(page, "Field Notes").focus();
  await drive.commit([{ kind: "move", id: folder.id, base: folder.rev + 1, to: "Archive/Renamed Notes" }]);
  await expect(pinLink(page, "Renamed Notes")).toBeVisible();
  await expect(row(page, "Renamed Notes")).toBeFocused();

  // Root-level pin also reveals at drive root without stealing focus.
  const archive = await drive.stat("Archive");
  await seedPins(page, drive, [archive.id]);
  await page.goto(drive.url("Archive/Renamed Notes"));
  await expect(link(page, "Plan.md")).toBeVisible();
  await pinLink(page, "Archive").click({ button: "right" });
  await menuItem(page, "Show in folder").click();
  await expect(page).toHaveURL(drive.url());
  await expect(row(page, "Archive")).toHaveAttribute("aria-selected", "true");
});

test("opening a pin preserves its ID through editID when a path is reused", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Alpha/Target/Real.md": "real", "Alpha/": "" });
  const target = await drive.stat("Alpha/Target");
  await signIn();
  await page.goto(drive.url());
  await seedPins(page, drive, [target.id]);
  await expect(pinLink(page, "Target")).toBeVisible();

  // After open() fetches the stale Alpha/Target path, move it and reuse Alpha/Target before fulfilling.
  let raced = false;
  await page.route(`**/v1/drives/${drive.id}/stat?id=${encodeURIComponent(target.id)}`, async (route) => {
    const response = await route.fetch();
    if (!raced) {
      raced = true;
      await drive.commit([
        { kind: "move", id: target.id, base: target.rev, to: "Alpha/Moved" },
        { kind: "put", path: "Alpha/Target/Wrong.md", content: { size: 5, inline: Buffer.from("wrong").toString("base64") } },
      ]);
      await route.fulfill({ response });
      return;
    }
    await route.fulfill({ response });
  });

  await pinLink(page, "Target").click();
  await expect(link(page, "Real.md")).toBeVisible();
  await expect(link(page, "Wrong.md")).toHaveCount(0);
  await expect(page).toHaveURL(drive.url("Alpha/Moved"));
  expect(await page.evaluate(() => history.state?.editID)).toBe(target.id);
});

test("storage failure leaves order and pins intact with an error toast", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "One/": "", "Two/": "" });
  const one = await drive.stat("One");
  const two = await drive.stat("Two");
  await signIn();
  await page.goto(drive.url());
  await seedPins(page, drive, [one.id, two.id]);
  await expect(pinRows(page)).toHaveCount(2);

  await page.evaluate(() => {
    const fail = () => { throw new DOMException("blocked", "QuotaExceededError"); };
    Storage.prototype.setItem = fail;
    Storage.prototype.removeItem = fail;
  });

  let statCalls = 0;
  page.on("request", (req) => { if (req.url().includes("/stat?id=")) statCalls++; });

  await pinLink(page, "One").focus();
  await page.keyboard.press("Shift+F10");
  await menuItem(page, "Move down").click();
  const errorToast = toast(page, "Allow storage on this device to change pinned folders.");
  await expect(errorToast).toBeVisible();
  await expect(pinLinks(page).nth(0)).toHaveText("One");
  await expect(pinLinks(page).nth(1)).toHaveText("Two");
  await expect(pinLink(page, "One")).toBeFocused();
  await errorToast.getByRole("button", { name: "Dismiss" }).click();

  await pinLink(page, "One").focus();
  await page.keyboard.press("Shift+F10");
  await menuItem(page, "Unpin from sidebar").click();
  await expect(errorToast).toBeVisible();
  await expect(pinRows(page)).toHaveCount(2);
  expect(statCalls).toBe(0);
});

test("keeps pin order separate across multiple drives", async ({ page, client, signIn }) => {
  const driveA = await client.drive({ "Alpha/": "", "Beta/": "" });
  const driveB = await client.drive({ "Gamma/": "" });
  const [alpha, beta, gamma] = await Promise.all([driveA.stat("Alpha"), driveA.stat("Beta"), driveB.stat("Gamma")]);
  await signIn();
  await page.goto(driveA.url());
  await seedPins(page, driveA, [alpha.id, beta.id]);
  await seedPins(page, driveB, [gamma.id]);
  await expect(pinLinks(page).nth(0)).toHaveText("Alpha");

  await pinLink(page, "Alpha").focus();
  await page.keyboard.press("Shift+F10");
  await menuItem(page, "Move down").click();
  await expect(pinLinks(page).nth(0)).toHaveText("Beta");

  await switchTo(page, driveB.name);
  await expect(pinRows(page)).toHaveCount(1);
  await expect(pinLink(page, "Gamma")).toBeVisible();

  await switchTo(page, driveA.name);
  await expect(pinRows(page)).toHaveCount(2);
  await expect(pinLinks(page).nth(0)).toHaveText("Beta");
  await expect(pinLinks(page).nth(1)).toHaveText("Alpha");
});

test("stays reachable and contained in a 640x400 window and standard viewport", async ({ page, client, signIn, browserName }) => {
  const tabKey = browserName === "webkit" ? "Alt+Tab" : "Tab";
  const drive = await client.drive({
    "Very Long Ancestor Alpha/Project Notes/a.md": "a",
    "Very Long Ancestor Beta/Project Notes/b.md": "b",
  });
  const [first, second] = await Promise.all([
    drive.stat("Very Long Ancestor Alpha/Project Notes"),
    drive.stat("Very Long Ancestor Beta/Project Notes"),
  ]);
  await page.setViewportSize({ width: 640, height: 400 });
  await signIn();
  await page.goto(drive.url());
  await seedPins(page, drive, [first.id, second.id]);
  await expect(pinRows(page)).toHaveCount(2);

  // Actions button is reachable via keyboard Tab and menu fits inside 640x400.
  const firstLink = pinLinks(page).nth(0);
  await firstLink.focus();
  await page.keyboard.press(tabKey);
  const button = pinRows(page).nth(0).locator(".pin-menu");
  await expect(button).toBeFocused();
  await expect(button).toHaveCSS("opacity", "1");
  await expect(button).toBeInViewport({ ratio: 1 });
  const navBox = await drivesNav(page).boundingBox();
  const rowBox = await pinRows(page).nth(0).boundingBox();
  expect(rowBox.x + rowBox.width).toBeLessThanOrEqual(navBox.x + navBox.width + 1);

  await page.keyboard.press("Enter");
  const menu = page.getByRole("menu");
  await expect(menu).toBeVisible();
  const menuBox = await menu.boundingBox();
  expect(menuBox.y).toBeGreaterThanOrEqual(0);
  expect(menuBox.y + menuBox.height).toBeLessThanOrEqual(400);
  await page.keyboard.press("Escape");
  await expect(button).toBeFocused();

  // Standard viewport keeps hover actions and duplicate context clean.
  await page.setViewportSize({ width: 1280, height: 720 });
  await page.locator("main").click();
  await expect(pinRows(page).nth(0).locator(".pin-menu")).toHaveCSS("opacity", "0");
  await pinRows(page).nth(0).hover();
  await expect(pinRows(page).nth(0).locator(".pin-menu")).toHaveCSS("opacity", "1");
});

test("an open pin menu uses the latest order from another window", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "One/": "", "Two/": "", "Three/": "" });
  const ids = await Promise.all(["One", "Two", "Three"].map(async (name) => (await drive.stat(name)).id));
  await signIn();
  await page.goto(drive.url());
  await seedPins(page, drive, ids);
  await expect(pinLinks(page)).toHaveText(["One", "Two", "Three"]);
  const second = await page.context().newPage();
  try {
    await second.goto(drive.url());
    await expect(pinLinks(second)).toHaveText(["One", "Two", "Three"]);
    await pinLink(page, "Two").press("Shift+F10");
    const up = menuItem(page, "Move up");
    await expect(up).toBeVisible();
    await seedPins(second, drive, [ids[2], ids[1], ids[0]]);
    await expect(pinLinks(page)).toHaveText(["Three", "Two", "One"]);
    await up.click();
    await expect(pinLinks(page)).toHaveText(["Two", "Three", "One"]);
    await expect(pinLinks(second)).toHaveText(["Two", "Three", "One"]);
  } finally {
    await second.close();
  }
});

test("an interrupted pin refresh survives local reordering", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "First/": "", "Second/": "" });
  const first = await drive.stat("First");
  const second = await drive.stat("Second");
  await signIn();
  await page.goto(drive.url());
  await seedPins(page, drive, [first.id, second.id]);
  await expect(pinLinks(page)).toHaveText(["First", "Second"]);
  const pending = Promise.withResolvers();
  await page.route(`**${drive.base}/stat?id=${encodeURIComponent(first.id)}`, (route) => pending.resolve(route), { times: 1 });
  await drive.commit([{ kind: "move", id: first.id, base: first.rev, to: "Renamed" }]);
  const route = await pending.promise;
  try {
    await pinLink(page, "Second").press("Shift+F10");
    await menuItem(page, "Move up").click();
    await expect(pinLinks(page)).toHaveText(["Second", "Renamed"]);
  } finally {
    await route.continue();
  }
});
