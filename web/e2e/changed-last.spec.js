import { expect, test } from "./helpers.js";

const changed = (page) => page.getByRole("region", { name: "Recently changed" });

async function move(drive, from, to) {
  const { id, rev } = await drive.stat(from);
  await drive.commit([{ kind: to ? "move" : "delete", id, base: rev, to }]);
}

test("changed files have live paths, most recent first, even after a folder rename", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Old/report.md": "original", "Tmp/gone.md": "gone" });
  await move(drive, "Old", "Archive");
  await move(drive, "Tmp");
  await drive.write("Old/report.md", "replacement");
  await drive.write("Today.md", "newest");
  await signIn();
  await page.goto(drive.url());
  const links = changed(page).getByRole("link");
  await expect(links).toHaveCount(3);
  await expect(links.first()).toContainText("Today.md");
  const target = changed(page).getByRole("link", { name: /report.md.*Archive/ });
  await expect(target).toHaveAttribute("href", new URL(drive.url("Archive/report.md")).pathname);
  await target.click();
  await expect(page).toHaveURL(drive.url("Archive/report.md"));
  await expect(page.getByText("original", { exact: true })).toBeVisible();
});

test("the filename survives when the preview is narrow", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "North/log.md": "# Wind", "South/log.md": "# Tide", "Stations.csv": "name" });
  await signIn();
  await page.goto(drive.url());
  const links = changed(page).getByRole("link");
  await expect(links).toHaveCount(3);
  for (const width of [641, 780, 1031, 1440]) {
    await page.setViewportSize({ width, height: 680 });
    await expect.poll(() => links.evaluateAll((rows) => rows.every((row) => {
      const name = row.querySelector("bdi");
      return name.clientWidth >= name.scrollWidth && name.clientWidth > 0 && row.scrollWidth <= row.clientWidth;
    }))).toBe(true);
    await expect(changed(page).getByText("North", { exact: true })).toBeVisible();
    await expect(changed(page).getByText("South", { exact: true })).toBeVisible();
  }
});

test("an outdated preview follows the file rather than a replacement", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "notes.md": "# Original" });
  await signIn();
  const wait = Promise.withResolvers();
  await page.route("**" + drive.base + "/changes?*", async (route) => {
    await wait.promise;
    await route.continue();
  });
  try {
    await page.goto(drive.url());
    const link = changed(page).getByRole("link", { name: /notes.md/ });
    await expect(link).toBeVisible();
    await move(drive, "notes.md", "renamed.md");
    await drive.write("notes.md", "# Replacement");
    await link.click();
    await expect(page).toHaveURL(drive.url("renamed.md"));
    await expect(page.getByRole("heading", { name: "Original" })).toBeVisible();
  } finally {
    wait.resolve();
  }
});

test("a bulk import only sends a dozen recent links and no history", async ({ page, client, signIn }) => {
  const rows = Object.fromEntries(Array.from({ length: 1000 }, (_, n) => ["Batch/report " + n + ".md", "report"]));
  const drive = await client.drive(rows);
  const reads = [];
  page.on("response", (response) => {
    const path = new URL(response.url()).pathname;
    if (path === drive.base + "/history" || path === drive.base + "/recent") reads.push(response);
  });
  await signIn();
  await page.goto(drive.url());
  await expect(changed(page).getByRole("link")).toHaveCount(12);
  expect(reads).toHaveLength(1);
  expect((await reads[0].json()).files).toHaveLength(12);
  expect((await reads[0].body()).length).toBeLessThan(10_000);
});
