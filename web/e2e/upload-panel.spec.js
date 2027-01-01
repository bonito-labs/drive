import { dialog, expect, link, row, test } from "./helpers.js";

const panel = (page) => page.getByRole("region", { name: "Uploads" });
const toggle = (page) => panel(page).locator(".uploads-toggle");

async function choose(page, files) {
  await page.getByRole("button", { name: "New", exact: true }).click();
  const [chooser] = await Promise.all([page.waitForEvent("filechooser"), page.getByRole("menuitem", { name: "Upload files…" }).click()]);
  await chooser.setFiles(files.map(([name, text]) => ({ name, mimeType: "text/plain", buffer: Buffer.from(text) })));
}

test("collapsing a busy upload frees space, preserves work and focus, and reopens via mouse and keyboard", async ({ page, client, signIn }) => {
  await page.setViewportSize({ width: 1280, height: 720 });
  const drive = await client.drive({ "notes.txt": "hello world", "sub/inside.txt": "inside" });
  await signIn();
  await page.goto(drive.url());
  await expect(link(page, "notes.txt")).toBeVisible();

  const release = Promise.withResolvers();
  const missing = `**${drive.base}/blocks/missing`;
  await page.route(missing, async (route) => {
    await release.promise;
    await route.continue();
  }, { times: 1 });

  try {
    await Promise.all([page.waitForRequest(missing), choose(page, [["large.txt", "x".repeat(90_000)]])]);
    await expect(panel(page).getByRole("progressbar")).toBeVisible();
    const expandedHeight = (await panel(page).boundingBox()).height;

    // Collapse with keyboard Enter and keep focus on the toggle.
    await toggle(page).focus();
    await page.keyboard.press("Enter");
    await expect(panel(page)).toHaveClass(/is-collapsed/);
    await expect(toggle(page)).toHaveAttribute("aria-expanded", "false");
    await expect(toggle(page)).toBeFocused();
    await expect(panel(page).getByRole("progressbar")).toBeVisible();
    await expect(panel(page)).toContainText("Uploading 1 file");
    const collapsedHeight = (await panel(page).boundingBox()).height;
    expect(collapsedHeight).toBeLessThan(expandedHeight);

    // Continue working in the drive while minimized; focus stays in the workspace.
    await row(page, "notes.txt").click();
    await expect(page.locator(".split-detail .file-body")).toContainText("hello world");
    await link(page, "sub").dblclick();
    await expect(link(page, "inside.txt")).toBeVisible();
    await expect(panel(page)).toHaveClass(/is-collapsed/);

    // Reopen via keyboard Space, then collapse via Escape inside the expanded panel.
    await toggle(page).focus();
    await page.keyboard.press("Space");
    await expect(panel(page)).not.toHaveClass(/is-collapsed/);
    await expect(toggle(page)).toHaveAttribute("aria-expanded", "true");
    await expect(toggle(page)).toBeFocused();

    await panel(page).getByRole("button", { name: "Stop" }).focus();
    await page.keyboard.press("Escape");
    await expect(panel(page)).toHaveClass(/is-collapsed/);
    await expect(toggle(page)).toBeFocused();

    // Reopen via mouse click.
    await toggle(page).click();
    await expect(panel(page)).not.toHaveClass(/is-collapsed/);
    await expect(panel(page).getByRole("button", { name: "Stop" })).toBeVisible();
  } finally {
    release.resolve();
  }

  await expect(panel(page)).toContainText("Done");
  expect(await drive.read("large.txt")).toBe("x".repeat(90_000));
});

test("minimized panel surfaces partial failures, inline retry feedback, and retry success", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 507/);
  const drive = await client.drive({ "notes/": "" });
  await signIn();
  await page.goto(drive.url());
  await expect(link(page, "notes")).toBeVisible();

  await choose(page, [["arrived.txt", "first"], ["notes", "local notes"]]);
  await dialog(page).getByRole("button", { name: "Replace" }).click();
  await expect(panel(page)).toContainText("1 file did not arrive");
  await expect(panel(page)).toContainText("1 saved");
  await expect(panel(page).getByRole("button", { name: "Try again" })).toHaveAttribute("title", "Retry only unfinished files");

  // Collapse the failed batch: failure count and inline Try again stay visible.
  await toggle(page).click();
  await expect(panel(page)).toHaveClass(/is-collapsed/);
  await expect(panel(page)).toContainText("1 failed");
  await expect(panel(page)).toContainText("1 saved");

  // First retry hits a temporary 507 error -> repeated failure feedback while minimized.
  await page.route(`**${drive.base}/commits`, (route) => route.fulfill({
    status: 507, json: { error: { code: "full", message: "The server is out of space." } },
  }), { times: 1 });
  const retryButton = panel(page).getByRole("button", { name: "Try again" });
  await retryButton.focus();
  await page.keyboard.press("Enter");
  await expect(dialog(page)).toBeVisible();
  await dialog(page).getByRole("button", { name: "Keep both" }).click();
  await expect(panel(page)).toHaveClass(/is-collapsed/);
  await expect(panel(page)).toContainText("Retry failed");

  // Second retry sends the already-chosen "notes 2" name and succeeds while minimized.
  await panel(page).getByRole("button", { name: "Try again" }).click();
  await expect(panel(page)).toContainText("Done");
  await expect(panel(page)).toContainText("Done after retry");
  await expect(toggle(page)).toBeFocused();
  expect(await drive.read("arrived.txt")).toBe("first");
  expect(await drive.read("notes 2")).toBe("local notes");
});

test("minimized panel surfaces pending Replace or Skip decisions without blocking them", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "report.txt": "existing" });
  await signIn();
  await page.goto(drive.url());
  await expect(link(page, "report.txt")).toBeVisible();

  const release = Promise.withResolvers();
  const missing = `**${drive.base}/blocks/missing`;
  await page.route(missing, async (route) => {
    await release.promise;
    await route.continue();
  }, { times: 1 });

  try {
    await Promise.all([page.waitForRequest(missing), choose(page, [["first.txt", "x".repeat(70_000)]])]);
    await expect(panel(page).getByRole("progressbar")).toBeVisible();
    await toggle(page).click();
    await expect(panel(page)).toHaveClass(/is-collapsed/);

    // Queue a second batch that will collide on report.txt once first.txt finishes.
    await choose(page, [["report.txt", "incoming"]]);
    await expect(panel(page)).toContainText("Uploading");
  } finally {
    release.resolve();
  }

  // While the modal Replace/Skip dialog is open, the background is inert; inspect DOM state directly.
  await expect(dialog(page)).toContainText("report.txt");
  const rawPanel = page.locator("section.uploads");
  await expect(rawPanel).toContainText("Choice needed");
  await expect(rawPanel).toContainText("1 name in use");
  // Decision dialog still works cleanly with keyboard.
  await dialog(page).getByRole("button", { name: "Skip" }).focus();
  await page.keyboard.press("Enter");
  await expect(dialog(page)).toHaveCount(0);
  await expect(panel(page)).not.toContainText("Choice needed");
  expect(await drive.read("report.txt")).toBe("existing");
});

test("a trashed destination requires opening the warning before retry, even if a new folder took its path", async ({ page, client, signIn, problems }) => {
  const drive = await client.drive({ "trip/map.txt": "original" });
  const folder = await drive.stat("trip");
  problems.allow(new RegExp(`status of 404 .*/stat\\?id=${folder.id}$`));
  await signIn();
  await page.goto(drive.url("trip"));
  await expect(link(page, "map.txt")).toBeVisible();

  const release = Promise.withResolvers();
  const missing = `**${drive.base}/blocks/missing`;
  await page.route(missing, async (route) => {
    await release.promise;
    await route.continue();
  }, { times: 1 });
  try {
    await Promise.all([page.waitForRequest(missing), choose(page, [["late.txt", "x".repeat(80_000)]])]);
    await toggle(page).click();
    await drive.commit([{ kind: "delete", id: folder.id, base: folder.rev }]);
    await drive.write("trip/map.txt", "replacement");
  } finally {
    release.resolve();
  }
  await expect(panel(page)).toContainText("Folder in Trash");
  await expect(panel(page).getByRole("button", { name: "Try again" })).toHaveCount(0);
  await toggle(page).click();
  await expect(panel(page).getByRole("link", { name: "Open the trash" })).toBeVisible();
  await expect(panel(page)).toContainText("Put it back, then try again");
  expect(await drive.paths()).toEqual(["trip/", "trip/map.txt"]);
  expect(await drive.read("trip/map.txt")).toBe("replacement");
});

test("stop from the keyboard, continue from the strip and start the next transfer expanded", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "keep.txt": "ok" });
  await signIn();
  await page.goto(drive.url());
  await expect(link(page, "keep.txt")).toBeVisible();
  const release = Promise.withResolvers();
  const missing = `**${drive.base}/blocks/missing`;
  await page.route(missing, async (route) => {
    await release.promise;
    await route.abort();
  }, { times: 1 });
  try {
    await Promise.all([page.waitForRequest(missing), choose(page, [["first.txt", "x".repeat(80_000)]])]);
    await panel(page).getByRole("button", { name: "Stop" }).press("Enter");
    await expect(panel(page)).toContainText("Stopped");
    await expect(toggle(page)).toBeFocused();
    await toggle(page).press("Enter");
  } finally {
    release.resolve();
  }
  await panel(page).getByRole("button", { name: "Continue" }).press("Enter");
  await expect(panel(page)).toContainText("Done");
  await expect(toggle(page)).toBeFocused();
  await panel(page).getByRole("button", { name: "Close" }).click();
  await expect(panel(page)).toHaveCount(0);
  await choose(page, [["second.txt", "second"]]);
  await expect(toggle(page)).toHaveAttribute("aria-expanded", "true");
  await expect(panel(page)).toContainText("Done");
  expect(await drive.read("first.txt")).toBe("x".repeat(80_000));
  expect(await drive.read("second.txt")).toBe("second");
});

for (const [width, height, folder] of [[640, 400, "Approved deliverables for the January launch"], [1280, 720, ""]]) {
  test(`compact strip fits cleanly at ${width}x${height} without horizontal overflow`, async ({ page, client, signIn }) => {
    await page.setViewportSize({ width, height });
    const drive = await client.drive({ [folder ? `${folder}/keep.txt` : "keep.txt"]: "ok" });
    await signIn();
    await page.goto(drive.url(folder));
    await expect(link(page, "keep.txt")).toBeVisible();

    const release = Promise.withResolvers();
    const missing = `**${drive.base}/blocks/missing`;
    await page.route(missing, async (route) => {
      await release.promise;
      await route.continue();
    }, { times: 1 });

    try {
      await Promise.all([page.waitForRequest(missing), choose(page, [["a-very-long-upload-filename-for-layout-check.txt", "x".repeat(80_000)]])]);
      await expect(panel(page).getByRole("progressbar")).toBeVisible();
      const destination = panel(page).getByRole("link", { name: folder || drive.name, exact: true });
      await expect(destination).toBeVisible();
      await expect(destination).toHaveAttribute("title", folder || drive.name);
      const fits = await destination.evaluate((el) => {
        const row = el.closest(".batch-name").getBoundingClientRect();
        const link = el.getBoundingClientRect();
        return link.left >= row.left - 1 && link.right <= row.right + 1;
      });
      expect(fits).toBe(true);
      await toggle(page).click();
      await expect(panel(page)).toHaveClass(/is-collapsed/);
      const box = await panel(page).boundingBox();
      expect(box.height).toBeLessThanOrEqual(72);
      expect(await page.evaluate(() => document.scrollingElement.scrollWidth)).toBe(Math.max(width, 640));
      await expect(toggle(page)).toBeInViewport({ ratio: 1 });
      await expect(page.getByRole("link", { name: "Files", exact: true })).toBeInViewport({ ratio: 1 });
    } finally {
      release.resolve();
    }

    await expect(panel(page)).toContainText("Done");
  });
}

test("the controls of the panel end on one line", async ({ page, client, signIn }) => {
  const drive = await client.drive({});
  await signIn();
  await page.goto(drive.url());
  await page.route(`**${drive.base}/blocks/missing`, () => {});
  await choose(page, [["report.txt", "x".repeat(90_000)]]);
  await panel(page).getByRole("button", { name: "Stop" }).click();
  const again = panel(page).getByRole("button", { name: "Continue" });
  await expect(again).toBeVisible();
  const end = (target) => target.evaluate((el) => el.getBoundingClientRect().right - parseFloat(getComputedStyle(el).paddingRight));
  const text = await end(again);
  const icon = await panel(page).getByRole("button", { name: "Close" }).locator("svg").evaluate((el) => el.getBoundingClientRect().right);
  expect(Math.abs(text - icon)).toBeLessThanOrEqual(4);
  expect(Math.abs(text - await panel(page).locator(".batch").evaluate((el) => el.getBoundingClientRect().right))).toBeLessThanOrEqual(1);
});
