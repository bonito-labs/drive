import { expect, row, test, toggleHistory } from "./helpers.js";

const MINE = "bravo, edited\n";
const files = { "A/x.txt": "needle alpha", "B/x.txt": "needle bravo" };
const button = (at, name) => at.getByRole("button", { name, exact: true });
const box = (page) => page.getByRole("textbox", { name: /^Text of / });
const preview = (page) => page.locator(".split-detail");
const opened = (page) => page.locator(".app > main");
const text = (pane) => pane.locator(".file-body .code");
const isStat = (drive, id) => (url) => url.pathname === `${drive.base}/stat` && url.searchParams.get("id") === id;

const swap = async (drive) => {
  for (const [from, to] of [["A", "hold"], ["B", "A"], ["hold", "B"]]) {
    const { id, rev } = await drive.stat(from);
    await drive.commit([{ kind: "move", id, base: rev, to }]);
  }
};
const replace = async (drive) => {
  const { id, rev } = await drive.stat("B/x.txt");
  await drive.commit([{ kind: "delete", id, base: rev }]);
  await drive.write("B/x.txt", "needle new");
};

const lists = {
  search: {
    url: (drive) => drive.url("", "search") + "?q=x.txt",
    row: (page) => page.getByRole("grid", { name: "Results" }).getByRole("row").filter({ has: page.getByTitle("B/x.txt", { exact: true }) }),
  },
  folder: { url: (drive) => drive.url("B"), row: (page) => row(page, "x.txt") },
};

/** Previews B/x.txt on a page that hears of no change until `resume`. */
async function choose(page, drive, list, signIn) {
  const { promise, resolve: resume } = Promise.withResolvers();
  await page.route(`**${drive.base}/changes?*`, async (route) => {
    await promise;
    await route.continue().catch(() => {});
  });
  await page.setViewportSize({ width: 1180, height: 700 });
  await signIn();
  await page.goto(list.url(drive));
  await list.row(page).click();
  await expect(text(preview(page))).toHaveText("needle bravo");
  return resume;
}

for (const [name, list] of Object.entries(lists)) {
  test(`Edit in a ${name} preview reads and saves the previewed file after a trade the page missed`, async ({ page, client, signIn }) => {
    const drive = await client.drive(files);
    const { id } = await drive.stat("B/x.txt");
    const resume = await choose(page, drive, list, signIn);
    try {
      await swap(drive);
      await button(preview(page), "Edit").click();
      await expect(page).toHaveURL(drive.url("A/x.txt") + "?edit=1");
      await expect(box(page)).toHaveValue("needle bravo");
      await box(page).fill(MINE);
      await button(page, "Save").click();
      await expect.poll(() => drive.read("A/x.txt")).toBe(MINE);
      expect((await drive.stat("A/x.txt")).id).toBe(id);
      expect(await drive.read("B/x.txt")).toBe("needle alpha");
      await button(page, "Done").click();
      await expect(page).toHaveURL(list.url(drive));
    } finally {
      resume();
    }
  });

  test(`Edit in a ${name} preview does not edit a new file under a deleted one's name`, async ({ page, client, signIn, problems }) => {
    problems.allow(/status of 404 .*\/stat\?id=/);
    const drive = await client.drive(files);
    const resume = await choose(page, drive, list, signIn);
    try {
      await replace(drive);
      await button(preview(page), "Edit").click();
      await expect(opened(page).getByText("There is nothing here")).toBeVisible();
      await expect(box(page)).toHaveCount(0);
      await expect(button(page, "Save")).toHaveCount(0);
      const again = page.waitForResponse((answer) => answer.url().includes("/stat?id=") && answer.status() === 404);
      resume();
      await again;
      await expect(opened(page).getByText("There is nothing here")).toBeVisible();
      expect(await drive.read("B/x.txt")).toBe("needle new");
    } finally {
      resume();
    }
  });

  test(`Edit in a ${name} preview saves in place when nothing moved`, async ({ page, client, signIn }) => {
    const drive = await client.drive(files);
    await signIn();
    await page.setViewportSize({ width: 1180, height: 700 });
    await page.goto(list.url(drive));
    await list.row(page).click();
    await expect(text(preview(page))).toHaveText("needle bravo");
    await page.keyboard.press("ControlOrMeta+e");
    await expect(page).toHaveURL(drive.url("B/x.txt") + "?edit=1");
    await box(page).fill(MINE);
    await button(page, "Save").click();
    await expect.poll(() => drive.read("B/x.txt")).toBe(MINE);
    expect(await drive.read("A/x.txt")).toBe("needle alpha");
    await button(page, "Done").click();
    await expect(page).toHaveURL(list.url(drive));
    await expect(text(preview(page))).toHaveText(MINE.trim());
  });
}

for (const [change, act] of Object.entries({ trade: swap, replacement: replace })) {
  test(`words typed before the page learns of a ${change} stay with the previewed file`, async ({ page, client, signIn, problems }) => {
    problems.allow(/status of 404 .*\/stat\?id=/);
    const drive = await client.drive(files);
    const { id } = await drive.stat("B/x.txt");
    const resume = await choose(page, drive, lists.search, signIn);
    const found = Promise.withResolvers();
    await page.route(isStat(drive, id), async (route) => {
      await found.promise;
      await route.continue().catch(() => {});
    });
    try {
      await act(drive);
      await button(preview(page), "Edit").click();
      await expect(box(page)).toHaveValue("needle bravo");
      await box(page).fill(MINE);
      found.resolve();
      if (change === "trade") {
        await expect(page).toHaveURL(drive.url("A/x.txt") + "?edit=1");
        await expect(box(page)).toHaveValue(MINE);
        await button(page, "Save").click();
        await expect.poll(() => drive.read("A/x.txt")).toBe(MINE);
        expect(await drive.read("B/x.txt")).toBe("needle alpha");
      } else {
        await expect(opened(page).getByText("There is nothing here")).toBeVisible();
        expect(await drive.read("B/x.txt")).toBe("needle new");
        const { changes } = await drive.client.send("GET", `${drive.base}/history?id=${id}&limit=1`);
        await drive.commit([{ kind: "restore", id, base: changes[0].entry.rev, to: "recovered.txt" }]);
        await page.goto(drive.url("recovered.txt") + "?edit=1");
        await expect(box(page)).toHaveValue(MINE);
      }
    } finally {
      found.resolve();
      resume();
    }
  });
}

test("Edit and Done on a file opened from search stay with it after a trade the page missed", async ({ page, client, signIn }) => {
  const drive = await client.drive(files);
  const { id } = await drive.stat("B/x.txt");
  const resume = await choose(page, drive, lists.search, signIn);
  try {
    await lists.search.row(page).dblclick();
    await expect(text(opened(page))).toHaveText("needle bravo");
    await swap(drive);
    await button(page, "Edit").click();
    await expect(box(page)).toHaveValue("needle bravo");
    await box(page).fill(MINE);
    await button(page, "Save").click();
    await expect.poll(() => drive.read("A/x.txt")).toBe(MINE);
    expect((await drive.stat("A/x.txt")).id).toBe(id);
    expect(await drive.read("B/x.txt")).toBe("needle alpha");
    await button(page, "Done").click();
    await expect(box(page)).toHaveCount(0);
    await expect(text(opened(page))).toHaveText(/bravo/);
    resume();
    await expect(page).toHaveURL(drive.url("A/x.txt"));
    await expect(text(opened(page))).toHaveText(MINE.trim());
  } finally {
    resume();
  }
});

test("Open in a folder preview follows the file when its folder has moved", async ({ page, client, signIn }) => {
  const drive = await client.drive(files);
  const resume = await choose(page, drive, lists.folder, signIn);
  try {
    await swap(drive);
    await button(preview(page), "More actions").click();
    await page.getByRole("menuitem", { name: /^Open/ }).click();
    await expect(page).toHaveURL(drive.url("A/x.txt"));
    await expect(text(opened(page))).toHaveText("needle bravo");
  } finally {
    resume();
  }
});

for (const earlier of [true, false]) {
  test(`Forward keeps the search result after selecting ${earlier ? "an earlier version" : "Back to now"}`, async ({ page, client, signIn }) => {
    const drive = await client.drive(files);
    const { rev } = await drive.stat("B/x.txt");
    await drive.write("B/x.txt", "updated bravo");
    await page.setViewportSize({ width: 1180, height: 700 });
    await signIn();
    await page.goto(lists.search.url(drive));
    await lists.search.row(page).dblclick();
    await expect(text(opened(page))).toHaveText("updated bravo");
    await toggleHistory(page);
    await page.getByRole("complementary", { name: "History" }).getByRole("listitem").last().getByRole("button").click();
    await expect(text(opened(page))).toHaveText("needle bravo");
    if (!earlier) {
      await button(page, "Back to now").click();
      await expect(text(opened(page))).toHaveText("updated bravo");
    }
    await page.goBack();
    await expect(lists.search.row(page)).toBeVisible();
    await swap(drive);
    await page.goForward();
    await expect(page).toHaveURL(drive.url("A/x.txt") + (earlier ? `?v=${rev}` : ""));
    await expect(text(opened(page))).toHaveText(earlier ? "needle bravo" : "updated bravo");
  });
}
