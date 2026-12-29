import { expect, test } from "./helpers.js";

test("a long log scrolls sideways only as far as its lines reach", async ({ page, client, signIn }) => {
  const short = "ok\n".repeat(6000);
  const drive = await client.drive({ "short.log": short, "wide.log": "w".repeat(250) + "\n" + short });
  await signIn();
  const body = page.locator(".file-body");
  const range = () => body.evaluate((el) => el.scrollWidth - el.clientWidth);
  for (const width of [1280, 640]) {
    await page.setViewportSize({ width, height: 720 });
    await page.goto(drive.url("short.log"));
    const chunks = page.locator(".code > .line");
    await expect(chunks).toHaveCount(30);
    expect(await range()).toBe(0);
    await chunks.last().scrollIntoViewIfNeeded();
    await expect(chunks.last()).toBeInViewport();
    expect(await range()).toBe(0);

    await page.goto(drive.url("wide.log"));
    const first = chunks.first();
    await expect(first).toBeInViewport();
    await expect.poll(range).toBeGreaterThan(0);
    const past = () => first.evaluate((el) => el.closest(".file-body").scrollWidth - el.querySelector(".src").offsetWidth - el.querySelector(".no").offsetWidth);
    await expect.poll(async () => Math.abs(await past())).toBeLessThanOrEqual(2);
  }
});
