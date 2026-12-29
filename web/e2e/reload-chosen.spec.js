import { expect, link, test } from "./helpers.js";

test.use({ viewport: { width: 640, height: 740 } });

const move = async (drive, from, to) => {
  const { id, rev } = await drive.stat(from);
  await drive.commit([{ kind: "move", id, base: rev, to }]);
};
const replace = async (drive, from, to, text) => {
  await move(drive, from, to);
  await drive.write(from, text);
};
// Keeps the open page from following a move on its own before it is reloaded.
const stall = (page, drive) => page.route(`**${drive.base}/changes?*`, () => {});
const body = (page) => page.locator(".file-body .code");
const button = (page, name) => page.getByRole("button", { name, exact: true });
const state = (page) => page.evaluate(() => history.state);

async function openFromSearch(page, drive, name) {
  await page.goto(drive.url("", "search") + "?q=needle");
  await link(page, name).dblclick();
  await expect(page).toHaveURL(drive.url(name));
  await expect(body(page)).toContainText("needle");
}

test("Forward after a reload and Back keeps the chosen file", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "note.txt": "needle original" });
  const { id } = await drive.stat("note.txt");
  await signIn();
  await openFromSearch(page, drive, "note.txt");
  await page.reload();
  await expect(body(page)).toHaveText("needle original");
  await page.goBack();
  await expect(link(page, "note.txt")).toBeVisible();
  await replace(drive, "note.txt", "kept.txt", "needle replacement");
  await page.goForward();
  await expect(page).toHaveURL(drive.url("kept.txt"));
  await expect(body(page)).toHaveText("needle original");
  expect((await state(page)).editID).toBe(id);
});

test("a reload keeps the chosen file and only its ID, with no highlight or search words", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "note.txt": "needle original" });
  const { id } = await drive.stat("note.txt");
  await stall(page, drive);
  await signIn();
  await openFromSearch(page, drive, "note.txt");
  expect((await state(page)).visit).toBeTruthy();
  await replace(drive, "note.txt", "kept.txt", "needle replacement");
  await page.reload();
  await expect(page).toHaveURL(drive.url("kept.txt"));
  await expect(body(page)).toHaveText("needle original");
  const after = await state(page);
  expect(Object.keys(after).filter((key) => after[key] !== undefined).sort()).toEqual(["at", "editID"]);
  expect(after.editID).toBe(id);
  expect(await page.evaluate(() => CSS.highlights.has("current-match") || CSS.highlights.has("found"))).toBe(false);
  await expect(page.getByRole("group", { name: "Matches in preview" })).toHaveCount(0);
  expect(await page.evaluate(() => JSON.stringify([localStorage, sessionStorage, history.state]).toLowerCase().includes("needle"))).toBe(false);
});

test("a reload during Edit saves to the chosen file", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "note.txt": "needle original" });
  await stall(page, drive);
  await signIn();
  await openFromSearch(page, drive, "note.txt");
  await button(page, "Edit").click();
  await expect(page.getByRole("textbox", { name: /^Text of / })).toHaveValue("needle original");
  await replace(drive, "note.txt", "kept.txt", "needle replacement");
  await page.reload();
  await expect(page).toHaveURL(drive.url("kept.txt") + "?edit=1");
  await page.getByRole("textbox", { name: /^Text of / }).fill("needle edited");
  await button(page, "Save").click();
  await expect(page.getByRole("status").filter({ hasText: /^Saved$/ })).toBeVisible();
  expect(await drive.read("kept.txt")).toBe("needle edited");
  expect(await drive.read("note.txt")).toBe("needle replacement");
});

test("a reload keeps a chosen folder", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Needle/first.txt": "a" });
  await stall(page, drive);
  await signIn();
  await page.goto(drive.url("", "search") + "?q=Needle");
  await page.getByRole("grid", { name: "Results" }).getByRole("row").filter({ has: page.getByTitle("Needle", { exact: true }) })
    .getByRole("link").dblclick();
  await expect(link(page, "first.txt")).toBeVisible();
  await move(drive, "Needle", "Kept");
  await drive.write("Needle/second.txt", "b");
  await page.reload();
  await expect(page).toHaveURL(drive.url("Kept"));
  await expect(link(page, "first.txt")).toBeVisible();
  await expect(link(page, "second.txt")).toHaveCount(0);
});

test("the typed address and a link still resolve by the current path", async ({ page, client, context, signIn }) => {
  const drive = await client.drive({ "note.txt": "needle original" });
  await signIn();
  await openFromSearch(page, drive, "note.txt");
  await page.reload();
  await expect(body(page)).toHaveText("needle original");
  await replace(drive, "note.txt", "kept.txt", "needle replacement");

  const other = await context.newPage();
  await other.goto(drive.url("note.txt"));
  await expect(body(other)).toHaveText("needle replacement");
  await other.goto(drive.url());
  await link(other, "note.txt").dblclick();
  await expect(body(other)).toHaveText("needle replacement");
  await other.close();

  await page.goto(drive.url("note.txt"));
  await expect(page).toHaveURL(drive.url("note.txt"));
  await expect(body(page)).toHaveText("needle replacement");
});

test("another drive with the same path is read by path", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "note.txt": "needle first drive" });
  const second = await client.drive({ "note.txt": "needle second drive" });
  await signIn();
  await openFromSearch(page, drive, "note.txt");
  await page.reload();
  await page.goto(second.url("note.txt"));
  await expect(body(page)).toHaveText("needle second drive");
  expect((await state(page)).editID).toBeUndefined();
  await page.reload();
  await expect(body(page)).toHaveText("needle second drive");
});

test("a restored page after another account signs in shows only what that account may open", async ({ page, client, context, signIn, problems }) => {
  const secret = await client.drive({ "note.txt": "needle secret" });
  const shared = await client.drive({ "open.txt": "shared" });
  const { url } = await client.send("POST", shared.base + "/invites", { role: "editor" });
  await signIn();
  await openFromSearch(page, secret, "note.txt");
  await page.goto("about:blank");
  await move(secret, "note.txt", "renamed-in-private.txt");
  await context.clearCookies();
  const other = await context.newPage();
  await other.goto(url);
  await other.getByLabel("Your name").fill(`Reload guest ${shared.name}`);
  await other.getByRole("button", { name: "Join", exact: true }).click();
  await expect(link(other, "open.txt")).toBeVisible();
  await other.close();

  problems.allow(/status of 40[134]/);
  await page.goBack();
  await expect(page.getByText("You cannot open this drive")).toBeVisible();
  await expect(page).toHaveURL(secret.url("note.txt"));
  await expect(page.locator("body")).not.toContainText("secret");
  await expect(page.locator("body")).not.toContainText("renamed-in-private");
});
