import { dialog, expect, link, row, test, toast } from "./helpers.js";

const button = (page, name) => dialog(page).getByRole("button", { name, exact: true });
const move = (page) => button(page, "Move here");
const folders = (url) => url.pathname.endsWith("/folders");

async function open(page, drive, start = "") {
  await page.goto(drive.url(start));
  await row(page, "notes.txt").click({ button: "right" });
  await page.getByRole("menuitem", { name: "Move to…" }).click();
  await expect(dialog(page)).toBeVisible();
}

async function replaceFolder(drive, path) {
  const { id, rev } = await drive.stat(path);
  await drive.commit([{ kind: "move", id, base: rev, to: "former" }, { kind: "mkdir", path }]);
}

test("a slow or failed folder cannot receive a move or show its predecessor's rows", async ({ page, client, signIn, problems }) => {
  const drive = await client.drive({ "notes.txt": "here", "Work/Reports/": "", "Elsewhere/": "" });
  await signIn();
  problems.allow(/status of 500/);
  let release;
  const wait = new Promise((done) => { release = done; });
  let first = true;
  await page.route(folders, async (route) => {
    if (first && new URL(route.request().url()).searchParams.get("folder") === "Work") {
      first = false;
      await wait;
      await route.fulfill({ status: 500, json: { code: "internal", message: "Folder temporarily unavailable." } });
    } else await route.continue();
  });
  await open(page, drive);
  await expect(button(page, "Elsewhere")).toBeVisible();
  const lists = [];
  page.on("request", (request) => {
    const { pathname, searchParams } = new URL(request.url());
    // The sidebar counts conflict copies in the background, sometimes this late.
    if (pathname.endsWith("/entries") && searchParams.get("glob") !== "* (conflict *") lists.push(request.url());
  });
  await button(page, "Work").click();
  await expect(move(page)).toBeDisabled();
  await expect(button(page, "Elsewhere")).toHaveCount(0);
  await page.keyboard.press("Enter");
  release();
  await expect(button(page, "Try again")).toBeVisible();
  await expect(move(page)).toBeDisabled();
  await button(page, "Try again").click();
  await expect(button(page, "Reports")).toBeVisible();
  await expect(button(page, "Reports").locator("[data-kind=folder]")).toBeVisible();
  await expect(move(page)).toBeEnabled();
  expect(lists).toEqual([]);
  await move(page).click();
  await expect(link(page, "notes.txt")).toHaveCount(0);
  expect(await drive.read("Work/notes.txt")).toBe("here");
});

test("filter a long list on a narrow screen and enter a destination by keyboard", async ({ page, client, signIn }) => {
  const files = { "notes.txt": "here", "Field notes/": "" };
  for (let i = 1; i <= 16; i++) files[`Folder ${i}/`] = "";
  const drive = await client.drive(files);
  await signIn();
  await open(page, drive);
  await page.setViewportSize({ width: 640, height: 568 });
  const filter = dialog(page).getByRole("searchbox", { name: "Filter folders" });
  await filter.fill("qzx");
  await expect(dialog(page)).toContainText("No matching folders.");
  await filter.fill("FIELD");
  await expect(button(page, "Field notes")).toBeVisible();
  await filter.press("ArrowDown");
  await expect(button(page, "Field notes")).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(dialog(page)).toContainText("No subfolders.");
  await expect(filter).toHaveCount(0);
  await expect(move(page)).toBeInViewport({ ratio: 1 });
  expect(await dialog(page).evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  await move(page).click();
  await expect(toast(page, "Moved")).toBeVisible();
  expect(await drive.read("Field notes/notes.txt")).toBe("here");
});

test("browse past a page of files and restart if the drive changed between pages", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "notes.txt": "here", "Reports/": "" });
  await signIn();
  const requests = [];
  await page.route(folders, async (route) => {
    const url = new URL(route.request().url());
    requests.push([url.searchParams.get("id"), url.searchParams.get("cursor")]);
    if (requests.length === 3) return route.continue();
    const page = requests.length === 1
      ? { id: "root", entries: [], seq: 1, cursor: "n" }
      : { id: "root", entries: [{ id: "old", name: "Gone", path: "Gone" }], seq: 2 };
    await route.fulfill({ json: page });
  });
  await open(page, drive);
  await expect(button(page, "Reports")).toBeVisible();
  await expect(button(page, "Gone")).toHaveCount(0);
  expect(requests).toEqual([["root", null], ["root", "n"], ["root", null]]);
});

test("the chosen destination cannot be replaced during the move", async ({ page, client, signIn, problems }) => {
  const drive = await client.drive({ "notes.txt": "here", "Work/": "" });
  await signIn();
  problems.allow(/status of (404|409)/);
  await open(page, drive);
  await button(page, "Work").click();
  await expect(move(page)).toBeEnabled();
  await page.route("**/commits", async (route) => {
    await replaceFolder(drive, "Work");
    await route.continue();
  }, { times: 1 });
  await move(page).click();
  await expect(toast(page, "renamed, moved or deleted")).toBeVisible();
  expect(await drive.read("notes.txt")).toBe("here");
  expect(await drive.paths()).toEqual(["Work/", "former/", "notes.txt"]);
});

test("Undo cannot put a file into a different folder with the original name", async ({ page, client, signIn, problems }) => {
  const drive = await client.drive({ "Work/notes.txt": "here" });
  await signIn();
  problems.allow(/status of (404|409)/);
  await open(page, drive, "Work");
  await button(page, drive.name).click();
  await move(page).click();
  const undo = toast(page, "Moved").getByRole("button", { name: "Undo" });
  await expect(undo).toBeVisible();
  await page.route("**/commits", async (route) => {
    await replaceFolder(drive, "Work");
    await route.continue();
  }, { times: 1 });
  await undo.click();
  await expect(toast(page, "renamed, moved or deleted")).toBeVisible();
  expect(await drive.read("notes.txt")).toBe("here");
  expect(await drive.paths()).toEqual(["Work/", "former/", "notes.txt"]);
});

for (const height of [800, 480, 400]) {
  test(`the folder list ends on a whole row in a window ${height}px high`, async ({ page, client, signIn }) => {
    const drive = await client.drive({ "Note.md": "Line", ...Object.fromEntries(Array.from({ length: 14 }, (_, i) => [`Folder ${String(i + 1).padStart(2, "0")}/a.md`, ""])) });
    await page.setViewportSize({ width: 640, height });
    await signIn();
    await page.goto(drive.url());
    await row(page, "Note.md").click({ button: "right" });
    await page.getByRole("menuitem", { name: "Move to…" }).click();
    const list = page.getByRole("group", { name: "Subfolders" });
    await expect(list.getByRole("button")).toHaveCount(14);
    const cut = await list.evaluate((el) => el.clientHeight % el.querySelector("button").offsetHeight);
    expect(cut).toBe(0);
    await expect(page.getByRole("button", { name: "Move here" })).toBeInViewport({ ratio: 1 });
  });
}
