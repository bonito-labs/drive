import { expect, test } from "./helpers.js";

const move = async (drive, ...pairs) => {
  for (const [from, to] of pairs) {
    const { id, rev } = await drive.stat(from);
    await drive.commit([{ kind: "move", id, base: rev, to }]);
  }
};
// Files made in one commit share a revision, so only their IDs tell them apart once their folders trade places.
const swap = (drive) => move(drive, ["A", "hold"], ["B", "A"], ["hold", "B"]);
const results = (page) => page.getByRole("grid", { name: "Results" });
const result = (page, path) => results(page).getByRole("row").filter({ has: page.getByTitle(path, { exact: true }) });
const preview = (page) => page.locator(".split-detail");
const opened = (page) => page.locator(".app > main");
const text = (pane) => pane.locator(".file-body .code");

const ways = {
  "the preview's Open": async (page) => {
    await preview(page).getByRole("button", { name: "More actions", exact: true }).click();
    await page.getByRole("menuitem", { name: /^Open/ }).click();
  },
  "double-click": (page, row) => row.dblclick(),
  Enter: (page) => page.keyboard.press("Enter"),
};

async function search(page, drive, query, signIn) {
  await page.setViewportSize({ width: 1180, height: 700 });
  await signIn();
  await page.goto(drive.url("", "search") + `?q=${query}`);
}

for (const [way, open] of Object.entries(ways)) {
  test(`${way} reaches the previewed file after two folders trade places`, async ({ page, client, signIn }) => {
    const drive = await client.drive({ "A/x.txt": "needle alpha", "B/x.txt": "needle bravo" });
    expect((await drive.stat("A/x.txt")).rev).toBe((await drive.stat("B/x.txt")).rev);
    await search(page, drive, "needle", signIn);
    const row = result(page, "B/x.txt");
    await expect(row).toBeVisible();
    await swap(drive);
    await row.click();
    await expect(text(preview(page))).toHaveText("needle bravo");
    await open(page, row);
    await expect(page).toHaveURL(drive.url("A/x.txt"));
    await expect(text(opened(page))).toHaveText("needle bravo");
  });

  test(`${way} reaches the previewed file before the page hears of the trade, and after Forward`, async ({ page, client, signIn }) => {
    const drive = await client.drive({ "A/x.txt": "needle alpha", "B/x.txt": "needle bravo" });
    const resume = Promise.withResolvers();
    await page.route(`**${drive.base}/changes?*`, async (route) => {
      await resume.promise;
      await route.continue().catch(() => {});
    });
    try {
      await search(page, drive, "x.txt", signIn);
      const row = result(page, "B/x.txt");
      await row.click();
      await expect(text(preview(page))).toHaveText("needle bravo");
      await swap(drive);
      await open(page, row);
      await expect(page).toHaveURL(drive.url("A/x.txt"));
      await expect(text(opened(page))).toHaveText("needle bravo");
      resume.resolve();
      await page.goBack();
      await expect(result(page, "A/x.txt")).toHaveAttribute("aria-selected", "true");
      await swap(drive);
      await page.goForward();
      await expect(page).toHaveURL(drive.url("B/x.txt"));
      await expect(text(opened(page))).toHaveText("needle bravo");
    } finally {
      resume.resolve();
    }
  });

  test(`${way} does not open a new file under a deleted result's name`, async ({ page, client, signIn, problems }) => {
    problems.allow(/status of 404 .*\/stat\?id=/);
    const drive = await client.drive({ "Boat 1.txt": "needle first", "Boat 2.txt": "needle old" });
    await search(page, drive, "boat", signIn);
    const row = result(page, "Boat 2.txt");
    await row.click();
    await expect(text(preview(page))).toHaveText("needle old");
    const { id, rev } = await drive.stat("Boat 2.txt");
    await drive.commit([{ kind: "delete", id, base: rev }]);
    await drive.write("Boat 2.txt", "needle new");
    await expect(preview(page).getByText("This file is in the trash")).toBeVisible();
    if (way === "the preview's Open") return expect(preview(page).getByRole("button", { name: "More actions", exact: true })).toHaveCount(0);
    await open(page, row);
    await expect(opened(page).getByText("There is nothing here")).toBeVisible();
    await expect(opened(page)).not.toContainText("needle new");
  });
}

test("a folder result previews and opens the chosen folder after a trade", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "A/box/alpha.txt": "a", "B/box/bravo.txt": "b" });
  await search(page, drive, "box", signIn);
  const row = result(page, "B/box");
  await expect(row).toBeVisible();
  // Let the first preview follow the temporary name before that name disappears.
  const alpha = preview(page).getByRole("link", { name: "alpha.txt" });
  await expect(alpha).toBeVisible();
  await move(drive, ["A", "hold"]);
  await expect(alpha).toHaveAttribute("href", new URL(drive.url("hold/box/alpha.txt")).pathname);
  await move(drive, ["B", "A"], ["hold", "B"]);
  await row.click();
  await expect(preview(page).getByRole("link", { name: "bravo.txt" })).toBeVisible();
  await row.dblclick();
  await expect(page).toHaveURL(drive.url("A/box"));
  await expect(page.getByRole("grid").getByRole("link", { name: "bravo.txt", exact: true })).toBeVisible();
});

test("a slow answer for one result cannot replace the next one", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "A/x.txt": "needle alpha", "B/x.txt": "needle bravo" });
  const { id } = await drive.stat("A/x.txt");
  await search(page, drive, "x.txt", signIn);
  await expect(text(preview(page))).toHaveText(/needle/);
  await result(page, "B/x.txt").click();
  await expect(text(preview(page))).toHaveText("needle bravo");
  const resume = Promise.withResolvers();
  await page.route((url) => url.pathname === `${drive.base}/stat` && url.searchParams.get("id") === id, async (route) => {
    await resume.promise;
    await route.continue().catch(() => {});
  });
  const asked = page.waitForRequest((request) => request.url().includes(`/stat?id=${id}`));
  await result(page, "A/x.txt").click();
  await asked;
  await result(page, "B/x.txt").dblclick();
  await expect(page).toHaveURL(drive.url("B/x.txt"));
  resume.resolve();
  await page.waitForLoadState("networkidle").catch(() => {});
  await expect(page).toHaveURL(drive.url("B/x.txt"));
  await expect(text(opened(page))).toHaveText("needle bravo");
});

test("a result's link still names a path, and Command-click only selects", async ({ page, context, client, signIn }) => {
  const drive = await client.drive({ "A/x.txt": "needle alpha", "B/x.txt": "needle bravo" });
  await search(page, drive, "x.txt", signIn);
  const row = result(page, "B/x.txt");
  const link = row.getByRole("link");
  await expect(link).toHaveAttribute("href", new URL(drive.url("B/x.txt")).pathname);
  await swap(drive);
  await link.click({ modifiers: ["ControlOrMeta"] });
  await expect(row).toHaveAttribute("aria-selected", "true");
  await expect(text(preview(page))).toHaveText("needle bravo");
  await expect(page).toHaveURL(drive.url("", "search") + "?q=x.txt");
  expect(context.pages()).toHaveLength(1);
  const tab = await context.newPage();
  await tab.goto(drive.url("B/x.txt"));
  await expect(text(opened(tab))).toHaveText("needle alpha");
});
