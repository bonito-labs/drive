import { expect, showFileMode, test } from "./helpers.js";

const matches = (page) => page.getByRole("group", { name: "Matches in preview" });
const next = (page) => page.getByRole("button", { name: "Next match", exact: true });
const previous = (page) => page.getByRole("button", { name: "Previous match", exact: true });

async function search({ page, client, signIn }, path, body, query = "mercury") {
  const drive = await client.drive();
  await drive.write(path, body);
  await signIn();
  await page.goto(drive.url());
  await page.getByRole("searchbox").fill(query);
  await expect(page.getByRole("grid", { name: "Results" })).toContainText(path);
  return drive;
}

// Check the range itself. Its parent can be several screens tall.
async function visibleMatch(page, text) {
  await expect.poll(() => page.evaluate(() => {
    const range = [...(CSS.highlights.get("current-match") ?? [])][0];
    if (!range) return "";
    const hit = range.getBoundingClientRect();
    const pane = document.querySelector(".file-body").getBoundingClientRect();
    if (!hit.width || !hit.height || hit.top < pane.top || hit.bottom > pane.bottom || hit.left < pane.left || hit.right > pane.right) return "";
    return range.toString();
  })).toBe(text);
}

test("move between distant matches without leaving a log or editing the file", async ({ page, client, signIn }) => {
  const log = Array.from({ length: 5300 }, (_, i) => (
    i === 7 ? "mercury" : i === 4188 ? "x".repeat(400) + "MERCURY" : i === 5288 ? "Mercury" : "ok"
  )).join("\n");
  const drive = await search({ page, client, signIn }, "trace.log", log);
  await expect(matches(page)).toContainText("1 of 3");
  await visibleMatch(page, "mercury");
  await expect(page.getByRole("searchbox")).toBeFocused();
  await next(page).click();
  await visibleMatch(page, "MERCURY");
  await expect(next(page)).toBeFocused();
  await page.keyboard.press("Enter");
  await visibleMatch(page, "Mercury");
  await next(page).click();
  await visibleMatch(page, "mercury");
  await previous(page).click();
  await expect(matches(page)).toContainText("3 of 3");
  await visibleMatch(page, "Mercury");
  await page.getByRole("searchbox").fill("nothingmatches");
  await expect(matches(page)).toHaveCount(0);
  await expect.poll(() => page.evaluate(() => CSS.highlights.has("current-match") || CSS.highlights.has("found"))).toBe(false);
  expect(await drive.read("trace.log")).toBe(log);
});

test("a dense line has bounded highlights and every hit remains reachable", async ({ page, client, signIn }) => {
  await search({ page, client, signIn }, "journal.txt", "mercury ".repeat(615) + "Mercury");
  await expect(matches(page)).toContainText("1 of 616");
  expect(await page.evaluate(() => CSS.highlights.get("found").size)).toBeLessThanOrEqual(500);
  await previous(page).click();
  await expect(matches(page)).toContainText("616 of 616");
  await visibleMatch(page, "Mercury");
});

test("preview and source update the matches and changes drops the old selection", async ({ page, client, signIn }) => {
  await search({ page, client, signIn }, "Plan.md", "A [Mercury](mercury.md) mission.\n\nVisiting MERCURY again.");
  await expect(matches(page)).toContainText("1 of 2");
  await next(page).click();
  await visibleMatch(page, "MERCURY");
  await showFileMode(page, "Source");
  await expect(matches(page)).toContainText("1 of 3");
  await showFileMode(page, "Changes", "Source");
  await expect(matches(page)).toHaveCount(0);
  expect(await page.evaluate(() => CSS.highlights.has("current-match") || CSS.highlights.has("found"))).toBe(false);
  await showFileMode(page, "Preview", "Changes");
  await expect(matches(page)).toContainText("1 of 2");
});

test("a very common term can jump straight to its last match", async ({ page, client, signIn }) => {
  await page.setViewportSize({ width: 760, height: 720 });
  await page.emulateMedia({ colorScheme: "dark", reducedMotion: "reduce" });
  await search({ page, client, signIn }, "stream.txt", "ab".repeat(199999) + "AB", "ab");
  await expect(matches(page)).toContainText("1 of 200,000");
  await previous(page).click();
  await expect(matches(page)).toContainText("200,000 of 200,000");
  expect(await matches(page).evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  await visibleMatch(page, "AB");
  expect(await page.evaluate(() => CSS.highlights.get("found").size)).toBeLessThanOrEqual(500);
  await next(page).click();
  await visibleMatch(page, "ab");
});

test("showing more rows adds matches without resetting the current one", async ({ page, client, signIn }) => {
  const rows = ["Planet", "mercury", "MERCURY", ...Array(998).fill("Earth"), "Mercury"];
  await search({ page, client, signIn }, "data.csv", rows.join("\n"));
  await expect(matches(page)).toContainText("1 of 2");
  await next(page).click();
  await visibleMatch(page, "MERCURY");
  await page.getByRole("button", { name: "Show more", exact: true }).click();
  await expect(matches(page)).toContainText("2 of 3");
  await next(page).click();
  await visibleMatch(page, "Mercury");
});

test("long lines keep whole characters, copied text and matches across text nodes", async ({ page, client, signIn }) => {
  const length = 16 * 1024;
  const boundary = 4 * 1024;
  const graphemes = ["🐟", "e\u0301"].map((word) => "x".repeat(boundary - 1) + word);
  const source = [...graphemes, "x".repeat(length - 1) + "Mercury", "mercury", ""].join("\n");
  const drive = await search({ page, client, signIn }, "travel.txt", source);
  await expect(matches(page)).toContainText("1 of 2");
  await visibleMatch(page, "Mercury");
  expect(await page.evaluate(() => {
    const [range] = CSS.highlights.get("current-match");
    return range.startContainer !== range.endContainer;
  })).toBe(true);
  await next(page).click();
  await visibleMatch(page, "mercury");
  await page.goto(drive.url("travel.txt"));
  const code = page.locator(".code");
  await expect(code).toBeVisible();
  expect(await code.textContent()).toBe(source);
  expect(await code.locator(".src").evaluateAll((lines) => {
    const selection = getSelection();
    selection.setBaseAndExtent(lines[2], 0, lines[3], 0);
    return selection.toString();
  })).toBe("x".repeat(length - 1) + "Mercury\n");
  expect(await code.locator(".src").evaluateAll((lines) => lines.slice(0, 2).map((line) => line.firstChild.data.slice(-2)))).toEqual(["🐟", "e\u0301"]);
});
