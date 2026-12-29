import { drivesNav, expect, link, row, test } from "./helpers.js";

const pin = (page, name) => drivesNav(page).getByRole("link", { name, exact: true });
const actions = (page) => page.getByRole("button", { name: "Folder actions" });
const item = (page, name) => page.getByRole("menuitem", { name, exact: true });

async function switchTo(page, name) {
  const nav = drivesNav(page);
  const picker = nav.getByRole("button", { name: "Switch drive…" });
  if (!(await picker.isVisible())) return nav.getByRole("link", { name, exact: true }).click();
  await picker.click();
  const dialog = page.getByRole("dialog", { name: "My drives" });
  await dialog.getByRole("searchbox", { name: "Filter drives" }).fill(name);
  await dialog.getByRole("link").filter({ hasText: name }).click();
}

test("a keyboard pin follows the folder across visits, moves and renames", async ({ page, client, signIn, browserName }) => {
  const drive = await client.drive({ "Research/Expeditions/Plan.md": "Sample", "Reports/": "" });
  const other = await client.drive({ "Archive/": "" });
  await signIn();
  await page.goto(drive.url("Research"));
  await row(page, "Expeditions").focus();
  await page.keyboard.press("Shift+F10");
  await page.keyboard.press("p");
  await expect(item(page, "Pin to sidebar")).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(pin(page, "Expeditions")).toBeVisible();
  const folder = await drive.stat("Research/Expeditions");
  expect(await page.evaluate(() => Object.entries(localStorage).filter(([key]) => key.startsWith("bonito.pins.")).map(([, value]) => JSON.parse(value)))).toEqual([[folder.id]]);
  const opened = await page.evaluate(() => performance.timeOrigin);
  await switchTo(page, other.name);
  await expect(link(page, "Archive")).toBeVisible();
  await expect(pin(page, "Expeditions")).toHaveCount(0);
  await drive.commit([{ kind: "move", id: folder.id, base: folder.rev, to: "Reports/Notes #1" }]);
  await switchTo(page, drive.name);
  await expect(link(page, "Reports")).toBeVisible();
  expect(await page.evaluate(() => performance.timeOrigin)).toBe(opened);
  const saved = pin(page, "Notes #1");
  await expect(saved).toBeVisible();
  const parent = await drive.stat("Reports");
  await drive.commit([{ kind: "move", id: parent.id, base: parent.rev, to: "Archive" }]);
  await expect(saved).toHaveAttribute("href", new URL(drive.url("Archive/Notes #1")).pathname);
  await saved.press("Enter");
  await expect(link(page, "Plan.md")).toBeVisible();
  if (browserName === "chromium" && process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/places.png` });
  await actions(page).press("Enter");
  await item(page, "Unpin from sidebar").press("Enter");
  await expect(saved).toHaveCount(0);
  await page.reload();
  await expect(link(page, "Plan.md")).toBeVisible();
  await expect(drivesNav(page).getByText("Pinned")).toHaveCount(0);
});

test("a replacement at the same path never inherits a deleted folder's pin", async ({ page, client, signIn, problems }) => {
  const drive = await client.drive({ "Expeditions/": "" });
  await signIn();
  await page.goto(drive.url());
  await link(page, "Expeditions").click({ button: "right" });
  await item(page, "Pin to sidebar").click();
  await expect(pin(page, "Expeditions")).toBeVisible();
  const folder = await drive.stat("Expeditions");
  problems.allow(/404 .*\/stat\?id=/);
  await drive.commit([{ kind: "delete", id: folder.id, base: folder.rev }, { kind: "mkdir", path: "Expeditions" }]);
  await expect(pin(page, "Expeditions")).toHaveCount(0);
  expect(await page.evaluate(() => Object.keys(localStorage).filter((key) => key.startsWith("bonito.pins.")))).toEqual([]);
  await link(page, "Expeditions").click({ button: "right" });
  await expect(item(page, "Pin to sidebar")).toBeVisible();
});

test("pins stay private to each user, including a read-only viewer", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 401/);
  const drive = await client.drive({ "Plan/a.md": "Sample" });
  const { url: join } = await client.send("POST", `${drive.base}/invites`, { role: "viewer" });
  const url = drive.url("Plan");
  await signIn();
  await page.goto(url);
  await actions(page).click();
  await item(page, "Pin to sidebar").click();
  await expect(pin(page, "Plan")).toBeVisible();
  await page.getByRole("button", { name: /^You are/ }).click();
  await item(page, "Sign out").click();
  await expect(drivesNav(page)).toHaveCount(0);
  await expect(page).toHaveURL(client.url + "/");
  await page.goto(join);
  await page.getByLabel("Your name").fill(`Viewer ${drive.name}`);
  await page.getByRole("button", { name: "Join", exact: true }).click();
  await expect(drivesNav(page)).toBeVisible();
  await page.goto(url);
  await expect(page.getByText("Read only")).toBeVisible();
  await actions(page).click();
  await item(page, "Pin to sidebar").click();
  await expect(pin(page, "Plan")).toBeVisible();
});

test("a pinned folder is one click away in a narrow window", async ({ page, client, signIn }) => {
  await page.setViewportSize({ width: 640, height: 700 });
  const drive = await client.drive({ "Expeditions/Plan.md": "Sample" });
  await signIn();
  await page.goto(drive.url("Expeditions"));
  await actions(page).click();
  await item(page, "Pin to sidebar").click();
  await page.goto(drive.url());
  await expect(pin(page, "Expeditions")).toBeInViewport({ ratio: 1 });
  await pin(page, "Expeditions").click();
  await expect(link(page, "Plan.md")).toBeVisible();
  await expect(page.getByRole("dialog")).toHaveCount(0);
});
