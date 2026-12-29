import { expect, test } from "./helpers.js";

test("both ends of a long last line stay reachable after scrolling a log", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "tail.log": "ok\n".repeat(5999) + "w".repeat(250) + "\n" });
  await signIn();
  const body = page.locator(".file-body");
  const chunks = page.locator(".code > .line");
  const range = () => body.evaluate((el) => el.scrollWidth - el.clientWidth);
  const show = (chunk, block) => chunk.evaluate((el, block) => el.scrollIntoView({ block }), block);
  const reach = async (side) => {
    await body.evaluate((el, side) => { el.scrollLeft = side === "end" ? el.scrollWidth : 0; }, side);
    await expect.poll(() => chunks.last().evaluate((el, side) => {
      const view = el.closest(".file-body");
      const left = view.getBoundingClientRect().left + view.clientLeft;
      const line = el.querySelector(".src").getBoundingClientRect();
      const edge = (side === "end" ? line.right : line.left) - left;
      return edge >= -1 && edge <= view.clientWidth + 1;
    }, side)).toBe(true);
  };
  for (const width of [640, 1280]) {
    await page.setViewportSize({ width, height: 720 });
    await page.goto(drive.url("tail.log"));
    await expect(chunks).toHaveCount(30);

    await show(chunks.last(), "end");
    await expect(chunks.last()).toBeInViewport();
    await expect.poll(range).toBeGreaterThan(0);
    await reach("end");

    await show(chunks.first(), "start");
    await expect(chunks.first()).toBeInViewport();
    await expect.poll(range).toBeGreaterThan(0);

    await show(chunks.last(), "end");
    await expect(chunks.last()).toBeInViewport();
    await reach("end");
    await reach("start");
  }
});
