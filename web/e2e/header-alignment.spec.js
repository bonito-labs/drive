import { expect, test } from "./helpers.js";

test("a Settings page keeps its button clear of Close", async ({ page, client, signIn }) => {
  const drive = await client.drive({});
  await page.setViewportSize({ width: 1280, height: 800 });
  await signIn();
  await page.goto(drive.url("", "access"));
  const box = page.getByRole("dialog");
  const action = await box.getByRole("button", { name: "Connect an agent" }).boundingBox();
  const close = await box.getByRole("button", { name: /^Close/ }).boundingBox();
  expect(action.x + action.width).toBeLessThan(close.x);
});

test("every screen starts its title in the same place", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Plan.md": "# Plan\n" });
  await page.setViewportSize({ width: 1280, height: 800 });
  await signIn();
  const starts = [];
  for (const [view, title] of [["files", ".crumb[aria-current]"], ["activity", ".bar-title"], ["needs", ".bar-title"]]) {
    await page.goto(drive.url("", view));
    const heading = page.locator(`.split-list .bar ${title}`).first();
    await expect(heading).toBeVisible();
    starts.push(await heading.evaluate((el) => el.getBoundingClientRect().left + parseFloat(getComputedStyle(el).paddingLeft)));
  }
  expect(new Set(starts).size).toBe(1);
});

for (const width of [1280, 900]) {
  test(`the sidebar keeps one left and one right edge at ${width}px`, async ({ page, client, signIn }) => {
    const drive = await client.drive({ "Plan.md": "# Plan\n" });
    await page.setViewportSize({ width, height: 800 });
    await signIn();
    await page.goto(drive.url());
    await expect(page.getByRole("button", { name: "Create a drive" })).toBeVisible();
    const edges = await page.evaluate(() => {
      const input = document.querySelector(".search input");
      const style = getComputedStyle(input);
      const box = (selector) => [...document.querySelectorAll(selector)].map((el) => {
        const range = document.createRange();
        range.selectNodeContents(el);
        return (el.matches("svg") ? el : range).getBoundingClientRect();
      });
      return {
        left: [input.getBoundingClientRect().left + parseFloat(style.borderLeftWidth) + parseFloat(style.paddingLeft),
          ...box(".side .place > :nth-child(2)").map((rect) => rect.left)],
        right: box(".side kbd, .side-head .icon-button svg, .me > .icon").map((rect) => rect.right),
      };
    });
    for (const side of Object.values(edges)) {
      expect(side.length).toBeGreaterThan(2);
      expect(Math.max(...side) - Math.min(...side), JSON.stringify(edges)).toBeLessThan(.6);
    }
  });
}

test("a notice starts its words under the title and ends its button at the same margin", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Plan.md": "# Plan\n" });
  await page.setViewportSize({ width: 1280, height: 800 });
  await signIn();
  await page.goto(drive.url("Plan.md", "activity"));
  const notice = page.locator(".notice");
  const button = notice.getByRole("link", { name: "Show everything" });
  await expect(button).toBeVisible();
  const [strip, words, action] = await Promise.all([notice, notice.locator("> :first-child"), button].map((el) => el.boundingBox()));
  expect(words.x - strip.x).toBe(16);
  expect(strip.x + strip.width - action.x - action.width).toBe(16);
});
