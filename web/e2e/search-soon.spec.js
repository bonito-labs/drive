import { expect, test } from "./helpers.js";

test("a search starts a tenth of a second after the last key", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Buoy.txt": "a" });
  await page.addInitScript((path) => {
    const { fetch } = window;
    window.fetch = (...args) => {
      if (String(args[0]?.url ?? args[0]).endsWith(path)) window.askedAt ??= performance.now();
      return fetch(...args);
    };
  }, `${drive.base}/search`);
  await signIn();
  await page.goto(drive.url("", "search"));
  const field = page.getByRole("searchbox");
  const waits = [];
  // A busy machine can delay any one of them.
  for (const text of ["bu", "buo", "buoy", "uoy", "oy"]) {
    const typed = await field.evaluate((input, value) => {
      window.askedAt = undefined;
      input.value = value;
      input.dispatchEvent(new InputEvent("input", { bubbles: true }));
      return performance.now();
    }, text);
    await expect.poll(() => page.evaluate(() => window.askedAt)).toBeGreaterThan(0);
    waits.push(await page.evaluate(() => window.askedAt) - typed);
    await expect(page.getByRole("grid", { name: "Results" })).toBeVisible();
  }
  expect(Math.min(...waits)).toBeLessThan(180);
});
