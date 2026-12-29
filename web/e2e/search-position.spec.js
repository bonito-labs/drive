import { expect, row, test } from "./helpers.js";

test("the third match stays in view through Open, Back and Forward", async ({ page, client, signIn }) => {
  await page.setViewportSize({ width: 1180, height: 700 });
  const log = Array.from({ length: 12 }, (_, i) => "ok\n".repeat(500) + (i === 2 ? "MERCURY\n" : i === 3 ? "Mercury\n" : "mercury\n")).join("");
  const drive = await client.drive({ "trace.log": log });
  const search = drive.url("", "search") + "?q=mercury";
  const file = drive.url("trace.log");
  const matches = page.getByRole("group", { name: "Matches in preview" });
  const next = page.getByRole("button", { name: "Next match" });

  async function atMatch(url, number) {
    await expect(page).toHaveURL(url);
    await expect(page.getByRole("grid", { name: "Results" })).toHaveCount(url === search ? 1 : 0);
    await expect(matches).toContainText(`${number} of 12`);
    await expect.poll(() => page.locator(".file-body:visible").evaluate((pane) => {
      const [range] = CSS.highlights.get("current-match") ?? [];
      if (!range || !pane.contains(range.startContainer)) return "";
      const hit = range.getBoundingClientRect();
      const view = pane.getBoundingClientRect();
      if (!hit.width || !hit.height || hit.top < Math.max(0, view.top) || hit.bottom > Math.min(innerHeight, view.bottom)
        || hit.left < Math.max(0, view.left) || hit.right > Math.min(innerWidth, view.right)) return "";
      return range.toString();
    })).toBe(number === 3 ? "MERCURY" : "Mercury");
    expect(await page.evaluate(() => JSON.stringify([localStorage, sessionStorage, history.state]).toLowerCase().includes("mercury"))).toBe(false);
  }

  await signIn();
  await page.goto(search);
  await expect(matches).toContainText("1 of 12");
  await next.click();
  await next.click();
  await atMatch(search, 3);
  await row(page, "trace.log").dblclick();
  await atMatch(file, 3);
  await page.goBack();
  await atMatch(search, 3);
  await page.goForward();
  await atMatch(file, 3);

  await next.click();
  await atMatch(file, 4);
  await page.goBack();
  await atMatch(search, 4);
  await page.getByRole("button", { name: "More actions", exact: true }).click();
  await page.getByRole("menuitem", { name: /^Open/ }).click();
  await atMatch(file, 4);
});

test("Search further keeps the selected match when opening the file", async ({ page, client, signIn }) => {
  await page.setViewportSize({ width: 1180, height: 700 });
  const drive = await client.drive({ "loop.go": "count := 1\n".repeat(101) });
  const matches = page.getByRole("group", { name: "Matches in preview" });
  const next = page.getByRole("button", { name: "Next match" });
  const more = page.getByRole("button", { name: "Search further" });

  await signIn();
  await page.goto(drive.url("", "search") + "?q=%3A%3D");
  await expect(matches).toContainText("1 of 101");
  await next.click();
  await next.click();
  await expect(matches).toContainText("3 of 101");
  await more.click();
  await expect(more).toHaveCount(0);
  await expect(matches).toContainText("3 of 101");
  await page.getByRole("button", { name: "More actions", exact: true }).click();
  await page.getByRole("menuitem", { name: /^Open/ }).click();
  await expect(page).toHaveURL(drive.url("loop.go"));
  await expect(matches).toContainText("3 of 101");
});
