import { expect, test } from "./helpers.js";

const sentence = "The team reviews every request during the weekly meeting, records the decision in the shared notes and then tells the person who asked what will happen next and when they can expect to hear more about it.";
const columns = ["Component", "Description", "Requirement", "Responsibility", "Availability", "Maintenance", "Performance", "Configuration"];
const line = (cells) => `| ${cells.join(" | ")} |`;
const table = (...rows) => [rows[0], rows[0].map(() => "---"), ...rows.slice(1)].map(line).join("\n");
const notes = (...fields) => [
  `---\n${[`description: ${sentence}`, ...fields].join("\n")}\n---`,
  table(["Area", "Notes"], ["Responsibility", sentence], ["Maintenance", sentence]),
  table(columns, columns.map(() => "ordinary"), columns.toReversed()),
].join("\n\n");

const splitWords = (article) => article.evaluate((el) => {
  const split = [];
  for (const cell of el.querySelectorAll("th, td")) {
    const walk = document.createTreeWalker(cell, NodeFilter.SHOW_TEXT);
    for (let node = walk.nextNode(); node; node = walk.nextNode()) {
      for (const { 0: word, index } of node.data.matchAll(/\S+/g)) {
        const range = document.createRange();
        range.setStart(node, index);
        range.setEnd(node, index + word.length);
        const tops = [...range.getClientRects()].filter((rect) => rect.width > 0).map((rect) => Math.round(rect.top));
        if (new Set(tops).size > 1) split.push(word);
      }
    }
  }
  return split;
});

const sideways = (page) => page.locator(".file-body").evaluate((el) =>
  ({ scrolls: getComputedStyle(el).overflowX, over: Math.max(0, el.scrollWidth - el.clientWidth) }));

test("words in tables and front matter stay whole at every width", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "notes.md": notes() });
  await signIn();
  for (const width of [1440, 1031, 800, 640]) {
    await page.setViewportSize({ width, height: 658 });
    await page.goto(drive.url("notes.md"));
    const article = page.getByRole("article");
    await expect(article).toBeVisible();
    await expect(article.locator("table")).toHaveCount(3);
    expect(await splitWords(article), `split words at ${width}`).toEqual([]);
    expect(await sideways(page), `sideways scroll at ${width}`).toEqual({ scrolls: "auto", over: 0 });
  }
});

test("a wide table scrolls by keyboard and a long address still wraps", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "notes.md": notes(`homepage: https://example.com/${"a".repeat(200)}`) });
  await signIn();
  await page.setViewportSize({ width: 640, height: 658 });
  await page.goto(drive.url("notes.md"));
  const article = page.getByRole("article");
  await expect(article).toBeVisible();
  const wide = article.locator(".md-table").filter({ has: page.getByRole("columnheader", { name: "Configuration" }) });
  expect(await wide.evaluate((el) => el.scrollWidth - el.clientWidth)).toBeGreaterThan(0);
  await wide.focus();
  await expect(wide).toBeFocused();
  await page.keyboard.down("ArrowRight");
  try {
    await expect.poll(() => wide.evaluate((el) => el.scrollLeft)).toBeGreaterThan(0);
  } finally {
    await page.keyboard.up("ArrowRight");
  }
  expect(await article.locator(".front").evaluate((el) => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(0);
  expect((await sideways(page)).over).toBe(0);
});
