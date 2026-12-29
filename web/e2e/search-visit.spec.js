import { expect, link, row, test, toggleHistory } from "./helpers.js";

async function visibleHit(page, text) {
  await expect.poll(() => page.locator(".file-body:visible").evaluate((pane) => {
    const [range] = CSS.highlights.get("current-match") ?? [];
    if (!range || !pane.contains(range.startContainer)) return "";
    const hit = range.getBoundingClientRect();
    const view = pane.getBoundingClientRect();
    if (!hit.width || !hit.height || hit.top < Math.max(0, view.top) || hit.bottom > Math.min(innerHeight, view.bottom)
      || hit.left < Math.max(0, view.left) || hit.right > Math.min(innerWidth, view.right)) return "";
    return range.toString();
  })).toBe(text);
}

async function noHit(page) {
  expect(await page.evaluate(() => CSS.highlights.has("current-match") || CSS.highlights.has("found"))).toBe(false);
}

for (const width of [1180, 640]) {
  test(`opening a search result keeps the matching line in view at ${width}px`, async ({ page, client, signIn }) => {
    await page.setViewportSize({ width, height: 700 });
    const name = "Étude #3.txt";
    const path = `Logs/${name}`;
    const drive = await client.drive({
      "Logs/café.txt": "Notes",
      [path]: "ok\n".repeat(4200) + "🐟 CAFÉ at sunset\n" + "ok\n".repeat(500),
      "Outside.txt": "café elsewhere",
    });
    const file = drive.url(path);
    const search = drive.url("Logs", "search") + "?q=caf%C3%A9";
    const results = page.getByRole("grid", { name: "Results" });
    const field = page.getByRole("searchbox");
    const result = row(page, name);
    await signIn();
    await page.goto(drive.url("Logs", "search"));
    await field.fill("café");
    await expect(result.locator(".under mark")).toHaveText("CAFÉ");
    await expect(link(page, name)).toHaveAttribute("href", new URL(file).pathname);

    for (const again of [false, true]) {
      if (!again) await result.click();
      await visibleHit(page, "CAFÉ");
      if (again) {
        await page.getByRole("button", { name: "More actions", exact: true }).click();
        await page.getByRole("menuitem", { name: /^Open/ }).click();
      } else await result.dblclick();
      await expect(page).toHaveURL(file);
      await expect(results).not.toBeAttached();
      await visibleHit(page, "CAFÉ");
      expect(await page.evaluate(() => JSON.stringify([localStorage, sessionStorage, history.state]).toLowerCase().includes("café"))).toBe(false);
      if (again) break;
      await page.goBack();
      await expect(page).toHaveURL(search);
      await expect(field).toHaveValue("café");
      await expect(page.getByRole("button", { name: "Search entire drive" })).toHaveText("Logs");
      await expect(result).toHaveAttribute("aria-selected", "true");
      await expect(results).not.toContainText("Outside.txt");
    }

    await page.reload();
    await expect(page.locator(".file-body .code")).toContainText("CAFÉ");
    await noHit(page);
  });
}

test("Forward restores a literal match but a new name-only visit does not", async ({ page, client, signIn }) => {
  await page.setViewportSize({ width: 640, height: 700 });
  const name = "trace.txt";
  const drive = await client.drive({ [name]: "x := 1\n" + "ok\n".repeat(1500) + "y := 2" });
  await signIn();
  await page.goto(drive.url("", "search"));
  const field = page.getByRole("searchbox");
  await field.fill(":=");
  await link(page, name).dblclick();
  await visibleHit(page, ":=");
  await page.getByRole("button", { name: "Next match" }).click();
  await expect(page.getByRole("group", { name: "Matches in preview" })).toContainText("2 of 2");
  await visibleHit(page, ":=");
  await page.goBack();
  await expect(field).toHaveValue(":=");
  await page.goForward();
  await visibleHit(page, ":=");
  await page.goBack();
  await field.fill("trace");
  await expect(row(page, name).locator(".name mark")).toHaveText("trace");
  await link(page, name).dblclick();
  await expect(page.locator(".file-body .code")).toContainText("x := 1");
  await noHit(page);
});

for (const replace of [false, true]) {
  test(`a stale hit opens the original file without highlights after ${replace ? "a move and path reuse" : "an edit"}`, async ({ page, client, signIn }) => {
    await page.setViewportSize({ width: 640, height: 700 });
    const name = "boat.txt";
    const drive = await client.drive({ [name]: "old boat" });
    await signIn();
    await page.goto(drive.url("", "search") + "?q=boat");
    await expect(row(page, name).locator(".under mark")).toHaveText("boat");
    if (replace) {
      const { id, rev } = await drive.stat(name);
      await drive.commit([{ kind: "move", id, base: rev, to: "other.txt" }]);
    }
    await drive.write(name, "new boat");
    await link(page, name).dblclick();
    await expect(page).toHaveURL(drive.url(replace ? "other.txt" : name));
    await expect(page.locator(".file-body .code")).toContainText(replace ? "old boat" : "new boat");
    await noHit(page);
  });
}

test("opening and editing a search result follows the chosen file after a folder swap", async ({ page, client, signIn }) => {
  await page.setViewportSize({ width: 640, height: 700 });
  const drive = await client.drive({ "A/x.txt": "needle alpha", "B/x.txt": "needle bravo" });
  const chosen = await drive.stat("B/x.txt");
  const other = await drive.stat("A/x.txt");
  expect(chosen.rev).toBe(other.rev);
  await signIn();
  await page.goto(drive.url("", "search") + "?q=needle");
  const result = page.getByRole("grid", { name: "Results" }).getByRole("row").filter({ has: page.getByTitle("B/x.txt", { exact: true }) });
  await expect(result).toContainText("needle bravo");
  for (const [from, to] of [["A", "hold"], ["B", "A"], ["hold", "B"]]) {
    const { id, rev } = await drive.stat(from);
    await drive.commit([{ kind: "move", id, base: rev, to }]);
  }
  await result.getByRole("link").dblclick();
  await expect(page).toHaveURL(drive.url("A/x.txt"));
  await expect(page.locator(".file-body .code")).toContainText("needle bravo");
  await noHit(page);
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  await page.getByRole("textbox", { name: /^Text of / }).fill("bravo edited");
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await expect(page.getByRole("status").filter({ hasText: /^Saved$/ })).toBeVisible();
  expect((await drive.stat("A/x.txt")).id).toBe(chosen.id);
  expect(await drive.read("A/x.txt")).toBe("bravo edited");
  expect((await drive.stat("B/x.txt")).id).toBe(other.id);
  expect(await drive.read("B/x.txt")).toBe("needle alpha");
});

test("moving a folder redirects to the new path without carrying the hit", async ({ page, client, signIn }) => {
  await page.setViewportSize({ width: 640, height: 700 });
  const drive = await client.drive({ "Logs/notes.txt": "The red boat" });
  await signIn();
  await page.goto(drive.url("", "search") + "?q=boat");
  await link(page, "notes.txt").dblclick();
  await visibleHit(page, "boat");
  const { id, rev } = await drive.stat("Logs");
  await drive.commit([{ kind: "move", id, base: rev, to: "Archive" }]);
  await expect(page).toHaveURL(drive.url("Archive/notes.txt"));
  await expect(page.locator(".file-body .code")).toContainText("red boat");
  await noHit(page);
});

test("an earlier version has no match from the current version", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "boat.txt": "old boat" });
  await drive.write("boat.txt", "new boat");
  await signIn();
  await page.goto(drive.url("", "search") + "?q=boat");
  await expect(row(page, "boat.txt").locator(".under")).toContainText("new boat");
  await row(page, "boat.txt").dblclick();
  await expect(page).toHaveURL(drive.url("boat.txt"));
  await visibleHit(page, "boat");
  await toggleHistory(page);
  await page.getByRole("complementary", { name: "History" }).getByRole("listitem").last().getByRole("button").click();
  await expect(page.locator(".file-body .code")).toContainText("old boat");
  await noHit(page);
});
