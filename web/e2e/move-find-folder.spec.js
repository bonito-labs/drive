import { dialog, expect, row, test, toast } from "./helpers.js";

const button = (page, name) => dialog(page).getByRole("button", { name, exact: true });
const move = (page) => button(page, "Move here");
const findToggle = (page) => dialog(page).getByRole("button", { name: "Find folder", exact: true });
const browseToggle = (page) => dialog(page).getByRole("button", { name: "Browse", exact: true });
const findBox = (page) => dialog(page).getByRole("searchbox", { name: "Find folder" });
const up = (page) => dialog(page).getByRole("button", { name: "Parent folder", exact: true });
// The sidebar counts conflict copies in the background at any time.
const isEntries = (url) => url.pathname.endsWith("/entries") && url.searchParams.get("glob") !== "* (conflict *";

async function openMove(page, drive, name, start = "") {
  await page.goto(drive.url(start));
  await row(page, name).click({ button: "right" });
  await page.getByRole("menuitem", { name: "Move to…" }).click();
  await expect(dialog(page)).toBeVisible();
}

async function replaceFolder(drive, path, movedTo = "former") {
  const { id, rev } = await drive.stat(path);
  await drive.commit([{ kind: "move", id, base: rev, to: movedTo }, { kind: "mkdir", path }]);
  return id;
}

async function readBytes(client, drive, path) {
  const res = await fetch(`${client.url}${drive.base}/files/${path.split("/").map(encodeURIComponent).join("/")}`, {
    headers: { Authorization: `Bearer ${client.token}` },
  });
  expect(res.ok).toBe(true);
  return Buffer.from(await res.arrayBuffer());
}

test("find deep duplicate-named folders, disambiguate parent paths, inspect before commit, and preserve bytes", async ({ page, client, signIn }) => {
  const payload = "héllo — café\nline 2\n✓\u0000raw";
  const drive = await client.drive({
    "notes.txt": payload,
    "Client A/2026/Reports/": "",
    "Client B/2026/Reports/": "",
    "Archive/2026/Reports/": "",
    "Other/Nested/Folder/": "",
  });
  const beforeBytes = await readBytes(client, drive, "notes.txt");
  const target = await drive.stat("Client B/2026/Reports");

  const entriesCalls = [];
  const commitBodies = [];
  await signIn();
  await openMove(page, drive, "notes.txt");
  page.on("request", (req) => {
    const url = new URL(req.url());
    if (isEntries(url)) entriesCalls.push(url.search);
    if (url.pathname.endsWith("/commits") && req.method() === "POST") commitBodies.push(req.postDataJSON());
  });
  await button(page, "Other").click();
  await expect(button(page, "Nested")).toBeVisible();
  await up(page).click();
  await expect(button(page, "Other")).toBeVisible();
  expect(entriesCalls).toEqual([]);

  await findToggle(page).click();
  await expect(findBox(page)).toBeFocused();
  await expect(move(page)).toBeDisabled();
  await findBox(page).fill("Reports");
  await findBox(page).press("Enter");

  const results = dialog(page).getByRole("group", { name: "Matching folders" });
  await expect(results.getByRole("button")).toHaveCount(3);
  await expect(results.getByRole("button", { name: /Archive\/2026/ })).toBeVisible();
  await expect(results.getByRole("button", { name: /Client A\/2026/ })).toBeVisible();
  await expect(results.getByRole("button", { name: /Client B\/2026/ })).toBeVisible();
  await expect(move(page)).toBeDisabled();
  expect(commitBodies).toEqual([]);
  expect(entriesCalls.length).toBe(1);

  // Select via keyboard: ArrowDown moves into results, Enter inspects (never commits).
  await findBox(page).press("ArrowDown");
  await expect(results.getByRole("button").nth(0)).toBeFocused();
  await page.keyboard.press("End");
  await expect(results.getByRole("button").nth(2)).toBeFocused();
  await page.keyboard.press("Enter");

  await expect(dialog(page).getByRole("navigation", { name: "Folder" })).toContainText("Client B");
  await expect(dialog(page).getByRole("navigation", { name: "Folder" })).toContainText("Reports");
  await expect(move(page)).toBeEnabled();
  expect(commitBodies).toEqual([]);

  await move(page).click();
  await expect(toast(page, "Moved")).toBeVisible();
  expect(commitBodies.length).toBe(1);
  expect(commitBodies[0].ops[0].folder).toBe(target.id);
  expect(commitBodies[0].ops[0].to).toBe("Client B/2026/Reports/notes.txt");
  const afterBytes = await readBytes(client, drive, "Client B/2026/Reports/notes.txt");
  expect(afterBytes.equals(beforeBytes)).toBe(true);
});

test("keyboard shortcuts, escape layering, up traversal, and compact 640x400 / 1280x800 layout", async ({ page, client, signIn }) => {
  const deep = "Workspace/Department/Project-Long-Name-One/Quarter-Two/Subfolder-Alpha/Target-Destination";
  const drive = await client.drive({ "notes.txt": "keep", [`${deep}/`]: "" });
  await signIn();
  await page.setViewportSize({ width: 640, height: 400 });
  await openMove(page, drive, "notes.txt");

  await expect(up(page)).toBeDisabled();
  await page.keyboard.press("Control+k");
  await expect(findBox(page)).toBeFocused();

  // Escape exits Find mode first and returns focus to Find folder toggle.
  await page.keyboard.press("Escape");
  await expect(dialog(page)).toBeVisible();
  await expect(findToggle(page)).toBeFocused();

  await findToggle(page).click();
  await findBox(page).fill("Target-Destination");
  await findBox(page).press("Enter");
  const results = dialog(page).getByRole("group", { name: "Matching folders" });
  await expect(results.getByRole("button")).toHaveCount(1);
  expect(await dialog(page).evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  await expect(move(page)).toBeInViewport({ ratio: 1 });
  await expect(browseToggle(page)).toBeInViewport({ ratio: 1 });

  await results.getByRole("button").first().click();
  await expect(move(page)).toBeEnabled();
  await expect(up(page)).toBeEnabled();
  await expect(move(page)).toBeInViewport({ ratio: 1 });
  await expect(button(page, "Cancel")).toBeInViewport({ ratio: 1 });
  expect(await dialog(page).evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);

  await page.setViewportSize({ width: 1280, height: 800 });
  await expect(move(page)).toBeInViewport({ ratio: 1 });
  expect(await dialog(page).evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);

  await page.keyboard.press("Alt+ArrowUp");
  await expect(dialog(page).getByRole("navigation", { name: "Folder" })).toContainText("Subfolder-Alpha");
  await expect(button(page, "Target-Destination")).toBeVisible();

  await page.keyboard.press("Escape");
  await expect(dialog(page)).toHaveCount(0);
});

test("blocks moving a folder into itself or descendants, allows sibling prefix matches", async ({ page, client, signIn }) => {
  const drive = await client.drive({
    "Projects/2026/Reports/": "",
    "Projects/Notes/": "",
    "Projects Archive/Reports/": "",
  });
  await signIn();
  await openMove(page, drive, "Projects");

  await findToggle(page).click();
  await findBox(page).fill("Reports");
  await findBox(page).press("Enter");

  const results = dialog(page).getByRole("group", { name: "Matching folders" });
  await expect(results.getByRole("button", { name: /Projects\/2026/ })).toBeDisabled();
  await expect(results.getByRole("button", { name: /Projects\/2026/ })).toContainText("Inside selection");
  await expect(results.getByRole("button", { name: /Projects Archive/ })).toBeEnabled();

  await findBox(page).fill("Projects");
  await expect(results.getByRole("button")).toHaveCount(0);
  await findBox(page).press("Enter");
  await expect(results.getByRole("button", { name: /This folder/ })).toBeDisabled();
  await expect(results.getByRole("button", { name: /Projects Archive/ })).toBeEnabled();

  await results.getByRole("button", { name: /Projects Archive/ }).click();
  await expect(move(page)).toBeEnabled();
});

test("stale search responses cannot overwrite a newer query and editing clears old results", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "notes.txt": "keep", "Alpha/": "", "Beta/": "" });
  await signIn();
  const started = Promise.withResolvers(), release = Promise.withResolvers(), answered = Promise.withResolvers();
  await page.route((url) => isEntries(url) && url.searchParams.has("glob"), async (route) => {
    const response = await route.fetch();
    started.resolve();
    await release.promise;
    try {
      await route.fulfill({ response });
    } finally {
      answered.resolve();
    }
  }, { times: 1 });
  await openMove(page, drive, "notes.txt");
  await findToggle(page).click();
  const results = dialog(page).getByRole("group", { name: "Matching folders" });
  try {
    await findBox(page).fill("Alpha");
    await findBox(page).press("Enter");
    await started.promise;
    await findBox(page).fill("Beta");
    await findBox(page).press("Enter");
    await expect(results.getByRole("button", { name: /Beta/ })).toBeVisible();
  } finally {
    release.resolve();
  }
  await answered.promise;
  await expect(results.getByRole("button", { name: /Alpha/ })).toHaveCount(0);
  await expect(results.getByRole("button", { name: /Beta/ })).toBeVisible();

  await findBox(page).fill("Betax");
  await expect(results.getByRole("button")).toHaveCount(0);
});

test("the chosen destination stays visible past a long parent and search can be resumed", async ({ page, client, signIn }) => {
  const file = "Production ".repeat(22) + "2026.txt";
  const path = "Project ".repeat(25) + "North/2026/Reports";
  const drive = await client.drive({ [file]: "here", [`${path}/`]: "", "South/2026/Reports/": "" });
  await signIn();
  await page.setViewportSize({ width: 640, height: 400 });
  await openMove(page, drive, file);
  await findToggle(page).click();
  await findBox(page).fill("2026/Reports");
  await findBox(page).press("Enter");
  const results = dialog(page).getByRole("group", { name: "Matching folders" });
  await results.getByRole("button", { name: /North/ }).click();
  await expect(move(page)).toBeEnabled();
  const destination = dialog(page).getByRole("navigation").locator('[aria-current="true"]');
  await expect(destination).toHaveText("Reports");
  await expect(destination).toBeInViewport({ ratio: 1 });
  await expect(move(page)).toBeInViewport({ ratio: 1 });
  await findToggle(page).click();
  await expect(findBox(page)).toHaveValue("2026/Reports");
  await results.getByRole("button", { name: /South/ }).click();
  await expect(destination).toBeInViewport({ ratio: 1 });
  await move(page).click();
  await expect(toast(page, "Moved")).toBeVisible();
  expect(await drive.read(`South/2026/Reports/${file}`)).toBe("here");
});

test("returning from Find keeps the destination ID even after a parent was replaced", async ({ page, client, signIn, problems }) => {
  const drive = await client.drive({ "notes.txt": "stay", "Work/Target/": "" });
  await signIn();
  problems.allow(/status of 409 .*\/folders/);
  await openMove(page, drive, "notes.txt");
  await button(page, "Work").click();
  await button(page, "Target").click();
  await expect(move(page)).toBeEnabled();
  // Going up loads the parent by path for the first time.
  await up(page).click();
  await expect(button(page, "Target")).toBeVisible();
  await findToggle(page).click();
  const stale = page.waitForResponse((response) => {
    const url = new URL(response.url());
    return url.pathname.endsWith("/folders") && url.searchParams.get("folder") === "Work" && response.status() === 409;
  });
  const id = await replaceFolder(drive, "Work");
  expect(new URL((await stale).url()).searchParams.get("id")).toBe(id);
  await findBox(page).press("Escape");
  await expect(dialog(page).getByRole("alert")).toBeVisible();
  await expect(move(page)).toBeDisabled();
  await expect(button(page, "Target")).toHaveCount(0);
  await up(page).click();
  await button(page, "former").click();
  await expect(button(page, "Target")).toBeVisible();
  await move(page).click();
  await expect(toast(page, "Moved")).toBeVisible();
  expect(await drive.read("former/notes.txt")).toBe("stay");
});

test("bounded search caps displayed results and stops after max pages", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "notes.txt": "keep", "Reports/": "" });
  await signIn();
  await openMove(page, drive, "notes.txt");
  let pageCount = 0;
  let mode = "cap";
  await page.route((url) => isEntries(url) && url.searchParams.has("glob"), async (route) => {
    pageCount++;
    if (mode === "cap") {
      const entries = Array.from({ length: 55 }, (_, i) => ({
        id: `f-${i}`, name: `Match ${i}`, path: `Deep/Match ${i}`, kind: "folder",
      }));
      await route.fulfill({ json: { entries, cursor: "more" } });
    } else {
      await route.fulfill({ json: { entries: [{ id: `p-${pageCount}`, name: `Only ${pageCount}`, path: `Only ${pageCount}`, kind: "folder" }], cursor: `c-${pageCount}` } });
    }
  });

  await findToggle(page).click();
  await findBox(page).fill("Match");
  await findBox(page).press("Enter");
  const results = dialog(page).getByRole("group", { name: "Matching folders" });
  await expect(results.getByRole("button")).toHaveCount(50);
  await expect(dialog(page)).toContainText("Showing the first 50 matches");
  expect(pageCount).toBe(1);

  pageCount = 0;
  mode = "pages";
  await findBox(page).fill("Only");
  await findBox(page).press("Enter");
  await expect(dialog(page)).toContainText("Search stopped early");
  expect(pageCount).toBe(5);
});

test("overlong query is rejected client-side without listing the drive", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "notes.txt": "keep", "Work/": "" });
  const entriesCalls = [];
  await signIn();
  await openMove(page, drive, "notes.txt");
  page.on("request", (req) => { if (isEntries(new URL(req.url()))) entriesCalls.push(req.url()); });
  await findToggle(page).click();
  await findBox(page).fill("a".repeat(256));
  await findBox(page).press("Enter");
  await expect(dialog(page).getByRole("alert")).toContainText("too long");
  expect(entriesCalls).toEqual([]);
});

for (const replace of [false, true]) {
  test(`search result destination refuses to redirect when ${replace ? "replaced at same path" : "renamed"}`, async ({ page, client, signIn, problems }) => {
    const drive = await client.drive({ "notes.txt": "stay", "Work/Target/": "" });
    problems.allow(replace ? /status of 409 .*\/folders/ : /status of 404 .*\/folders/);
    await signIn();
    await openMove(page, drive, "notes.txt");
    await findToggle(page).click();
    await findBox(page).fill("Target");
    await findBox(page).press("Enter");
    const result = dialog(page).getByRole("group", { name: "Matching folders" }).getByRole("button", { name: /Target/ });
    await expect(result).toBeVisible();

    if (replace) {
      await replaceFolder(drive, "Work/Target", "Work/OldTarget");
    } else {
      const { id, rev } = await drive.stat("Work/Target");
      await drive.commit([{ kind: "move", id, base: rev, to: "Work/Renamed" }]);
    }

    await result.click();
    await expect(dialog(page).getByRole("alert")).toBeVisible();
    await expect(move(page)).toBeDisabled();
    await button(page, "Try again").click();
    await expect(dialog(page).getByRole("alert")).toBeVisible();
    await expect(move(page)).toBeDisabled();
    expect(await drive.read("notes.txt")).toBe("stay");
  });
}

test("special characters and unicode folder names search safely without corrupting file bytes", async ({ page, client, signIn }) => {
  const content = "exact bytes: 0123456789 \u2603 café\n";
  const drive = await client.drive({
    "notes.txt": content,
    "Deep/Café [1] a+b/": "",
  });
  const beforeBytes = await readBytes(client, drive, "notes.txt");
  await signIn();
  await openMove(page, drive, "notes.txt");
  await findToggle(page).click();
  await findBox(page).fill("café [1]");
  await findBox(page).press("Enter");
  const result = dialog(page).getByRole("group", { name: "Matching folders" }).getByRole("button", { name: /Café \[1\] a\+b/ });
  await expect(result).toBeVisible();
  await result.click();
  await expect(move(page)).toBeEnabled();
  await move(page).click();
  await expect(toast(page, "Moved")).toBeVisible();
  const afterBytes = await readBytes(client, drive, "Deep/Café [1] a+b/notes.txt");
  expect(afterBytes.equals(beforeBytes)).toBe(true);
});

test("grant folder picker stays independent without Move Find folder controls", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Invoices/": "" });
  await signIn();
  await page.goto(drive.url("", "access"));
  await page.getByRole("button", { name: "Connect an agent" }).click();
  await dialog(page).getByRole("combobox", { name: "Access to" }).selectOption("folder");
  await expect(findToggle(page)).toHaveCount(0);
  await expect(up(page)).toHaveCount(0);
});
