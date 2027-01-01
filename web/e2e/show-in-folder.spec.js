import { expect, test } from "./helpers.js";

const grid = (page, name = "Files") => page.getByRole("grid", { name, exact: true });
const result = (page, path) => grid(page, "Results").getByRole("row").filter({ has: page.getByTitle(path, { exact: true }) });
const selected = (page) => grid(page).getByRole("row", { selected: true });
const show = (page) => page.getByRole("button", { name: "Show in folder", exact: true });
const item = (page) => page.getByRole("menuitem", { name: "Show in folder", exact: true });

async function find(page, drive, text) {
  const url = drive.url("", "search") + "?q=" + encodeURIComponent(text);
  await page.goto(url);
  await expect(grid(page, "Results")).toBeVisible();
  return url;
}

test("show a match next to its siblings, then return to the same search hit and passage", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "A/x.txt": "foil", "B/x.txt": "foil and foil", "B/y.txt": "different" });
  await signIn();
  const url = await find(page, drive, "foil");
  await result(page, "B/x.txt").click();
  await page.getByRole("button", { name: "Next match" }).click();
  await show(page).press("Enter");
  await expect(page).toHaveURL(drive.url("B"));
  await expect(selected(page)).toContainText("x.txt");
  await expect(grid(page).getByRole("link", { name: "y.txt" })).toBeVisible();
  await expect(page.locator(".file-body .code")).toHaveText("foil and foil");
  await page.goBack();
  await expect(page).toHaveURL(url);
  await expect(result(page, "B/x.txt")).toHaveAttribute("aria-selected", "true");
  await expect(page.getByText("2 of 2 matches")).toBeVisible();
  await page.goForward();
  await expect(selected(page)).toContainText("x.txt");
});

test("a result menu follows a moved folder when its name is immediately reused", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "A/Print/old.txt": "original", "B/Print/new.txt": "replacement" });
  await signIn();
  await find(page, drive, "Print");
  const row = result(page, "A/Print");
  await row.click({ button: "right" });
  await expect(item(page)).toBeVisible();
  for (const [from, to] of [["A/Print", "Archive/Print"], ["B/Print", "A/Print"]]) {
    const { id, rev } = await drive.stat(from);
    await drive.commit([{ kind: "move", id, base: rev, to }]);
  }
  await item(page).click();
  await expect(page).toHaveURL(drive.url("Archive"));
  await expect(selected(page)).toContainText("Print");
  await expect(page.locator(".split-detail").getByRole("link", { name: "old.txt" })).toBeVisible();
  await expect(page.locator(".split-detail").getByRole("link", { name: "new.txt" })).toHaveCount(0);
});

test("a keyboard result can reveal an offscreen file in a later page", async ({ page, client, signIn }) => {
  const files = Object.fromEntries(Array.from({ length: 1050 }, (_, i) => ["Reports/line-" + i + ".txt", ""]));
  const drive = await client.drive({ ...files, "Reports/zebra.txt": "end" });
  await signIn();
  await page.setViewportSize({ width: 880, height: 460 });
  await find(page, drive, "zebra");
  await result(page, "Reports/zebra.txt").press("Shift+F10");
  await item(page).press("Enter");
  await expect(page).toHaveURL(drive.url("Reports"));
  await expect(selected(page)).toContainText("zebra.txt");
  await expect(selected(page)).toBeInViewport({ ratio: 1 });
  await expect(grid(page)).toHaveAttribute("aria-rowcount", "1052");
});

for (const width of [640, 1152]) {
  test(`a standalone file can show its location in the top folder at ${width}px`, async ({ page, client, signIn }) => {
    const drive = await client.drive({ "original.txt": "real", "other.txt": "next" });
    await signIn();
    await page.setViewportSize({ width, height: 568 });
    await page.goto(drive.url("original.txt"));
    await page.getByRole("button", { name: "More actions" }).click();
    await item(page).click();
    await expect(page).toHaveURL(drive.url());
    await expect(selected(page)).toHaveCount(1);
    await expect(selected(page)).toContainText("original.txt");
    await expect(selected(page)).toBeInViewport({ ratio: 1 });
    await page.goBack();
    await expect(page).toHaveURL(drive.url("original.txt"));
    await expect(page.locator(".file-body .code")).toHaveText("real");
  });
}

test("when the file went to Trash, a namesake is never selected", async ({ page, client, signIn, problems }) => {
  const drive = await client.drive({ "A/file.txt": "original" });
  await signIn();
  const url = await find(page, drive, "file.txt");
  await expect(page.locator(".file-body .code")).toHaveText("original");
  const { id, rev } = await drive.stat("A/file.txt");
  problems.allow(new RegExp("status of 404 .*/stat[?]id=" + id));
  await drive.commit([{ kind: "delete", id, base: rev }]);
  await drive.write("A/file.txt", "replacement");
  await show(page).click();
  await expect(page.getByText("This item is no longer available.")).toBeVisible();
  await expect(page).toHaveURL(url);
  await expect(grid(page)).toHaveCount(0);
});

test("a delayed location lookup cannot take someone away from the next search", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "A/start.txt": "old", "B/finish.txt": "new" });
  await signIn();
  await find(page, drive, "start");
  await expect(page.locator(".file-body .code")).toHaveText("old");
  const held = Promise.withResolvers();
  await page.route("**/stat?id=*", (route) => held.resolve(route), { times: 1 });
  await show(page).click();
  const route = await held.promise;
  await page.getByRole("searchbox").fill("finish");
  await expect(result(page, "B/finish.txt")).toBeVisible();
  await route.fulfill({ json: await drive.stat("A/start.txt") });
  await expect(page.locator(".file-body .code")).toHaveText("new");
  await expect(page).toHaveURL(drive.url("", "search") + "?q=finish");
});

test("keep the folder identity even if its path changes during the lookup", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "A/receipt.txt": "original", "B/receipt.txt": "replacement" });
  await signIn();
  await find(page, drive, "receipt");
  await result(page, "A/receipt.txt").click();
  await expect(page.locator(".file-body .code")).toHaveText("original");
  const entry = await drive.stat("A/receipt.txt");
  const held = Promise.withResolvers();
  await page.route("**/stat?id=" + entry.id, (route) => held.resolve(route), { times: 1 });
  await show(page).click();
  const route = await held.promise;
  for (const [from, to] of [["A", "Print"], ["B", "A"]]) {
    const { id, rev } = await drive.stat(from);
    await drive.commit([{ kind: "move", id, base: rev, to }]);
  }
  await route.fulfill({ json: entry });
  await expect(page).toHaveURL(drive.url("Print"));
  await expect(selected(page)).toContainText("receipt.txt");
  await expect(page.locator(".file-body .code")).toHaveText("original");
});

test("keep the user's new selection while loading the last page of neighbors", async ({ page, client, signIn }) => {
  const files = Object.fromEntries(Array.from({ length: 1010 }, (_, i) => ["Jobs/job-" + i + ".txt", ""]));
  const drive = await client.drive({ ...files, "Jobs/first.txt": "keep this", "Jobs/zebra.txt": "end" });
  await signIn();
  await find(page, drive, "zebra");
  const held = Promise.withResolvers();
  await page.route("**/entries?folder=Jobs&cursor=*", (route) => held.resolve(route), { times: 1 });
  await show(page).click();
  const route = await held.promise;
  await grid(page).getByRole("row").filter({ hasText: "first.txt" }).click();
  await route.continue();
  await expect(grid(page)).toHaveAttribute("aria-rowcount", "1013");
  await expect(selected(page)).toContainText("first.txt");
  await expect(selected(page)).toBeInViewport({ ratio: 1 });
  await expect(page.locator(".file-body .code")).toHaveText("keep this");
});
