import { expect, test } from "./helpers.js";

test.use({ seed: "empty" });

async function collision(drive, name, left, right) {
  const { rev } = await drive.stat(name);
  await drive.write(name, left + "\n");
  const { copy } = await drive.client.send("PUT", `${drive.base}/files/${name}?base=${rev}&on_conflict=copy`, right + "\n");
  return copy;
}

// Hold only the list. Opening the file, comparing the two versions and resolving
// the conflict from another client all use the real server.
async function holdVersions(page, drive, action) {
  const pause = Promise.withResolvers();
  let waiting = false;
  await page.route((url) => url.pathname === `${drive.base}/entries` && url.searchParams.get("glob") === "* (conflict *", async (route) => {
    waiting = true;
    await pause.promise;
    await route.continue();
  }, { times: 1 });
  try {
    await action(() => expect.poll(() => waiting).toBe(true));
  } finally {
    pause.resolve();
  }
}

test("Enter opens this copy even if an unrelated conflict heads the delayed list", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "plan.txt": "Monday", "chart.txt": "First" });
  const copy = await collision(drive, "plan.txt", "Tuesday", "Wednesday");
  await collision(drive, "chart.txt", "Second", "Third");
  const { seq } = await client.send("GET", drive.base);
  const target = drive.url(`conflict/${copy.id}`, "needs");
  const compare = page.locator(".reading-bar .version-link");
  await signIn();
  await holdVersions(page, drive, async (waiting) => {
    await page.goto(drive.url(copy.path), { waitUntil: "domcontentloaded" });
    await waiting();
    await compare.press("Enter");
    await expect(page).toHaveURL(/\/needs\//);
  });

  const rows = page.getByRole("grid", { name: "Needs you" }).getByRole("row").filter({ has: page.locator(".name") });
  await expect(rows.first()).toContainText("chart.txt");
  const detail = page.locator(".needs-detail");
  await expect(detail.locator(".line.add .src")).toHaveText("Wednesday");
  await expect(detail.locator(".line.del .src")).toHaveText("Tuesday");
  await expect(page).toHaveURL(target);
  await page.goBack();
  await expect(compare).toHaveJSProperty("href", target);
  expect((await client.send("GET", drive.base)).seq).toBe(seq);
});

test("a narrow window stays on the chosen conflict when it is settled while the list loads", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "plan.txt": "Monday", "chart.txt": "First" });
  const copy = await collision(drive, "plan.txt", "Tuesday", "Wednesday");
  const other = await collision(drive, "chart.txt", "Second", "Third");
  const target = drive.url(`conflict/${copy.id}`, "needs");
  await page.setViewportSize({ width: 640, height: 844 });
  await signIn();
  await holdVersions(page, drive, async (waiting) => {
    await page.goto(drive.url(copy.path), { waitUntil: "domcontentloaded" });
    await waiting();
    await page.locator(".reading-bar .version-link").press("Enter");
    await expect(page).toHaveURL(/\/needs\//);
    expect(page.url()).toBe(target);
    await drive.commit([{ kind: "delete", id: copy.id, base: copy.rev }]);
  });
  await expect(page.getByRole("heading", { name: "This is settled" })).toBeVisible();
  await expect(page.getByRole("group", { name: "Which to keep" })).toHaveCount(0);
  await expect(page).toHaveURL(target);
  expect(await drive.read(other.path)).toBe("Third\n");
});
