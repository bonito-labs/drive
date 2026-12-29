import { dialog, expect, link, showFileMode, test, toggleHistory } from "./helpers.js";

test.use({ seed: "empty" });

const path = "recommendation.txt";
const notice = (page) => page.locator(".file-body .notice.warn");
const unknown = "The original writer and source files for this restored version are unknown.";

async function recommend(drive, source, base, mod_time) {
  const { id, rev } = await drive.stat(source);
  const bytes = Buffer.from("Buy fewer");
  const { results } = await drive.client.send("POST", `${drive.base}/commits`, {
    key: crypto.randomUUID(), reads: [{ id, rev }],
    ops: [{ kind: "put", path, base, mod_time, content: { inline: bytes.toString("base64"), size: bytes.length } }],
  });
  return results[0].entry;
}

// Two independent writes match the restored bytes, timestamp and mode.
async function restored(client, deleted = false) {
  const drive = await client.drive({ "prices.txt": "10", "stock.txt": "5" });
  const first = await recommend(drive, "prices.txt", 0);
  await drive.write("prices.txt", "20");
  const { entry } = await drive.write(path, "Wait");
  const second = await recommend(drive, "stock.txt", entry.rev, first.mod_time);
  const before = deleted
    ? (await drive.commit([{ kind: "delete", id: first.id, base: second.rev }])).results[0].entry
    : (await drive.write(path, "Check again")).entry;
  const { results } = await drive.commit([{ kind: "restore", id: first.id, base: before.rev, restore_rev: first.rev }]);
  const current = results[0].entry;
  const result = await client.send("GET", `${drive.base}/inputs?id=${current.id}&rev=${current.rev}`);
  expect(result).toMatchObject({ incomplete: true, inputs: [], changed: false });
  return { drive, first, current };
}

test("a restored recommendation with two possible writers explains why its sources are unknown", async ({ page, client, signIn }) => {
  const { drive, first } = await restored(client);
  await signIn();
  await page.goto(drive.url(path));
  await expect(notice(page)).toHaveText(unknown);
  await expect(notice(page).locator("button, a")).toHaveCount(0);
  await toggleHistory(page);
  await expect(page.locator(".made-from")).toHaveCount(0);
  await page.locator("button.version").last().click();
  await expect(page).toHaveURL(`${drive.url(path)}?v=${first.rev}`);
  await expect(notice(page)).toContainText("prices.txt, which this was made from, has changed since.");
  await notice(page).getByRole("button", { name: "See what changed" }).click();
  await expect(dialog(page).locator(".line.add .src")).toHaveText("20\n");
  await dialog(page).getByRole("button", { name: "Close", exact: true }).click();
  await page.getByRole("button", { name: "Back to now" }).click();
  await expect(notice(page)).toHaveText(unknown);
  await page.setViewportSize({ width: 640, height: 568 });
  await page.reload();
  await expect(notice(page)).toHaveText(unknown);
  await expect(page.locator(".file-body .code")).toHaveText("Buy fewer\n");
  expect(await page.locator(".file-body").evaluate((node) => node.scrollWidth <= node.clientWidth)).toBe(true);
});

test("putting back the same bytes asks about the restore, not the last matching write", async ({ page, client, signIn }) => {
  const { drive, current } = await restored(client, true);
  await signIn();
  const asked = page.waitForRequest(/\/inputs\?/);
  await page.goto(drive.url(path));
  expect(new URL((await asked).url()).searchParams.get("rev")).toBe(String(current.rev));
  await expect(notice(page)).toHaveText(unknown);
});

async function holdOrigin(page, drive, current) {
  const hold = Promise.withResolvers();
  const pending = Promise.withResolvers();
  const delivered = Promise.withResolvers();
  await page.route((url) => url.pathname === drive.base + "/inputs" && url.searchParams.get("rev") === String(current.rev), async (route) => {
    const response = await route.fetch();
    pending.resolve();
    await hold.promise;
    delivered.resolve(route.fulfill({ response }));
  }, { times: 1 });
  return { pending: pending.promise, hold, delivered: delivered.promise };
}

test("switching versions while sources load keeps the new lookup live", async ({ page, client, signIn }) => {
  const { drive, current } = await restored(client);
  await signIn();
  const { pending, hold, delivered } = await holdOrigin(page, drive, current);
  try {
    await page.goto(drive.url(path));
    await pending;
    await showFileMode(page, "Changes");
    await toggleHistory(page);
    await page.locator("button.version").last().click();
    await expect(notice(page)).toContainText("prices.txt");
  } finally {
    hold.resolve();
  }
  await delivered;
  await drive.write("prices.txt", "10");
  await expect(page.locator(".made-from")).toHaveText("Made from prices.txt");
  await expect(notice(page)).toHaveCount(0);
});

test("a late answer for the old file cannot label a new file at its path", async ({ page, client, signIn }) => {
  const { drive, current } = await restored(client);
  await page.setViewportSize({ width: 760, height: 844 });
  await signIn();
  await page.goto(drive.url());
  const { pending, hold, delivered } = await holdOrigin(page, drive, current);
  try {
    await link(page, path).dblclick();
    await pending;
    await page.goBack();
    await expect(link(page, path)).toBeVisible();
    await drive.commit([{ kind: "move", id: current.id, base: current.rev, to: "saved.txt" }]);
    const { entry: replacement } = await drive.write(path, "Plain replacement");
    expect(replacement.id).not.toBe(current.id);
    await expect(link(page, "saved.txt")).toBeVisible();
    const answered = page.waitForResponse((r) => r.url().includes("/inputs?") && new URL(r.url()).searchParams.get("id") === replacement.id);
    await link(page, path).dblclick();
    expect(await (await answered).json()).toMatchObject({ inputs: [], changed: false });
  } finally {
    hold.resolve();
  }
  await delivered;
  await expect(page.locator(".file-body .code")).toHaveText("Plain replacement\n");
  await toggleHistory(page);
  await expect(page.locator(".versions li")).toHaveCount(1);
  await expect(page.locator(".made-from")).toHaveCount(0);
  await expect(notice(page)).toHaveCount(0);
});

test("a unique restore follows the known source and notices a later change", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "prices.txt": "10" });
  const first = await recommend(drive, "prices.txt", 0);
  const { entry } = await drive.write(path, "Hold");
  await drive.commit([{ kind: "restore", id: first.id, base: entry.rev, restore_rev: first.rev }]);
  await signIn();
  await page.goto(drive.url(path));
  await toggleHistory(page);
  await expect(page.locator(".made-from")).toHaveText("Made from prices.txt");
  await drive.write("prices.txt", "30");
  await expect(notice(page)).toContainText("prices.txt, which this was made from, has changed since.");
  await expect(page.locator(".made-from")).toHaveCount(0);
  await page.reload();
  await expect(notice(page)).toContainText("prices.txt");
  await notice(page).getByRole("button", { name: "See what changed" }).click();
  await expect(dialog(page).locator(".line.add .src")).toHaveText("30\n");
});
