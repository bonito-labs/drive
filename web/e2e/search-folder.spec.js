import { expect, test } from "./helpers.js";

const start = (page) => page.getByRole("menuitem", { name: "Search this folder" });
const widen = (page) => page.getByRole("button", { name: "Search entire drive" });
const folder = "Surveys/West #2 + 10%";

for (const width of [640, 1031]) {
  test(`folder search narrows names and content together at ${width}px`, async ({ client, signIn, page }) => {
    await page.setViewportSize({ width, height: 660 });
    const drive = await client.drive({
      [`${folder}/notes/Reed.txt`]: "Samples",
      [`${folder}/notes/Observations.txt`]: "Reed beds near the pier",
      [`${folder} annex/Reed.txt`]: "Reed beds outside this folder",
    });
    await signIn();
    await page.goto(drive.url(folder));
    await page.getByRole("button", { name: "Folder actions" }).click();
    await start(page).click();
    const field = page.getByRole("searchbox");
    await expect(field).toBeFocused();
    await expect(widen(page)).toBeInViewport({ ratio: 1 });
    await expect(widen(page)).toHaveText("West #2 + 10%");
    await field.fill("reed");
    const result = page.getByRole("grid", { name: "Results" });
    await expect(result.getByText("Observations.txt")).toBeVisible();
    await expect(result.getByText("Reed.txt")).toHaveCount(1);
    await expect(result).not.toContainText("annex");
    await expect(page).toHaveURL(drive.url(folder, "search") + "?q=reed");
    await widen(page).click();
    await expect(field).toHaveValue("reed");
    await expect(field).toBeFocused();
    await expect(result).toContainText("outside this folder");
    await expect(widen(page)).toHaveCount(0);
    await page.goBack();
    await expect(page).toHaveURL(drive.url(folder));
  });
}

test("folder context search also scopes literal matches and exits to the source list", async ({ page, signIn, client }) => {
  const drive = await client.drive({ "Desk/a.txt": "x := 42", "Desktop/b.txt": "outside := 15" });
  await signIn();
  await page.goto(drive.url());
  await page.getByRole("link", { name: "Desk", exact: true }).click({ button: "right" });
  await start(page).click();
  const field = page.getByRole("searchbox");
  const grep = page.waitForRequest((r) => r.url().endsWith("/grep"));
  await field.fill(":=");
  expect((await grep).postDataJSON().folder).toBe("Desk");
  const result = page.getByRole("grid", { name: "Results" });
  await expect(result.getByText("a.txt")).toBeVisible();
  await expect(result).not.toContainText("outside");
  await field.fill("");
  await expect(widen(page)).toBeVisible();
  await field.press("Escape");
  await expect(page).toHaveURL(drive.url());
});

test("each file appears once, with its matching text and the folder that tells it apart", async ({ page, signIn, client }) => {
  const path = folder + "/Wetland restoration surveys in the delta";
  const drive = await client.drive({
    [`${path}/East/2026/Reed.md`]: "Reed beds by the river\n\nSecond reed survey",
    [`${path}/West/2026/Reed.md`]: "Report",
    [`${path}/North/Notes.md`]: "Reed beds by the sea",
  });
  await signIn();
  await page.goto(drive.url(path, "search") + "?q=reed");
  const grid = page.getByRole("grid", { name: "Results" });
  await expect(grid).toContainText("by the river");
  await expect(grid).toContainText("by the sea");
  const named = grid.getByRole("row").filter({ hasText: "Reed.md" });
  await expect(named).toHaveCount(2);
  for (const width of [640, 800, 1031, 1440]) {
    await page.setViewportSize({ width, height: 720 });
    for (const name of ["East", "West"]) {
      const label = named.getByText(name, { exact: true }).filter({ visible: true });
      await expect(label).toBeInViewport();
      expect(await label.evaluate((el) => {
        const box = el.getBoundingClientRect();
        const clip = el.parentElement.getBoundingClientRect();
        return box.left >= clip.left && box.right <= clip.right && el.parentElement.scrollWidth <= el.parentElement.clientWidth;
      })).toBe(true);
    }
    await expect(widen(page)).toBeInViewport({ ratio: 1 });
  }
  await named.filter({ hasText: "East" }).click();
  await expect(page.getByRole("group", { name: "Matches in preview" })).toContainText("1 of 2");
});
