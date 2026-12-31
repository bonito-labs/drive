import { expect, link, test } from "./helpers.js";

test("a deep path fits beside New and keeps every ancestor in reach", async ({ page, client, signIn }) => {
  const path = "Operations/Manufacturing/United States/Illinois/Chicago/Packaging/December/Receipts";
  const drive = await client.drive({ [`${path}/Invoice.csv`]: "id\n1\n" });
  await page.setViewportSize({ width: 900, height: 600 });
  await signIn();
  await page.goto(drive.url(path));
  await expect(link(page, "Invoice.csv")).toBeVisible();
  const crumbs = page.getByRole("navigation", { name: "Location" });
  const current = crumbs.getByRole("link", { name: "Receipts" });
  await expect(current).toHaveAttribute("title", "Receipts");
  const add = page.getByRole("button", { name: "New", exact: true });
  const box = await current.boundingBox();
  expect(box.x + box.width).toBeLessThanOrEqual((await add.boundingBox()).x);
  await expect(crumbs.getByRole("link", { name: "December" })).toBeVisible();
  await crumbs.getByRole("button", { name: "Parent folders" }).press("Enter");
  await page.keyboard.press("i");
  await expect(page.getByRole("menuitem", { name: "Illinois" })).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(link(page, "Chicago")).toBeVisible();
});

test("a window that changes its width leaves the path quiet", async ({ page, client, signIn }) => {
  const path = "Operations/Manufacturing/United States/Illinois/Chicago/Packaging";
  const drive = await client.drive({ [`${path}/Invoice.md`]: "# Invoice\n" });
  await signIn();
  await page.goto(drive.url(`${path}/Invoice.md`));
  const crumbs = page.getByRole("navigation", { name: "Location" });
  await expect(crumbs.getByRole("link", { name: "Invoice.md" })).toBeVisible();
  const shown = async () => crumbs.getByRole("link").count();
  const counts = new Set();
  for (const width of [640, 1280, 800, 1700, 960, 1100, 1440, 720]) {
    await page.setViewportSize({ width, height: 720 });
    await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));
    counts.add(await shown());
  }
  expect(counts.size).toBeGreaterThan(2);
});

test("a parent folder stays readable beside a short name", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Design/Renders/front.txt": "x" });
  await page.setViewportSize({ width: 1000, height: 700 });
  await signIn();
  await page.goto(drive.url("Design/Renders"));
  const parent = page.getByRole("navigation", { name: "Location" }).getByRole("link", { name: "Design" });
  await expect(parent).toBeVisible();
  await expect.poll(() => parent.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
});
