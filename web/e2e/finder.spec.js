import { drivesNav, expect, link, rename, row, test } from "./helpers.js";

test.describe("like a Mac", () => {
  let drive;
  test.beforeEach(async ({ page, client, signIn }) => {
    drive = await client.drive({ "Design/a.txt": "a", "Hardware/BOM/parts.txt": "p", "Plans/": "", "Budget.csv": "x,1\n", "README.md": "# Read me\n", "Team.md": "# Team\n" });
    await signIn();
    await page.goto(drive.url());
    await expect(link(page, "Team.md")).toBeVisible();
  });

  const picked = (page) => page.getByRole("grid").locator("[aria-selected=true] .cell-name");
  const beside = (page, name) => page.getByRole("heading", { level: 2, name, exact: true });
  const look = (page) => page.getByRole("dialog", { name: /^Quick look/ });

  test("arrows select, Shift extends, Escape clears and typing finds", async ({ page }) => {
    await expect(page.getByRole("grid")).toBeFocused();
    await page.keyboard.press("ArrowDown");
    await expect(picked(page)).toHaveText(["Design"]);
    await page.keyboard.press("ArrowDown");
    await expect(picked(page)).toHaveText(["Hardware"]);
    await page.keyboard.press("Shift+ArrowDown");
    await expect(picked(page)).toHaveText(["Hardware", "Plans"]);
    await expect(page.getByText("2 items selected")).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(picked(page)).toHaveCount(0);
    await page.keyboard.type("tea");
    await expect(picked(page)).toHaveText(["Team.md"]);
  });

  test("a click previews, Space looks, and the arrows go on in quick look", async ({ page }) => {
    await link(page, "Budget.csv").click();
    await expect(picked(page)).toHaveText(["Budget.csv"]);
    await expect(beside(page, "Budget.csv")).toBeVisible();
    await expect(page).toHaveURL(drive.url());
    await page.keyboard.press(" ");
    await expect(look(page)).toBeVisible();
    await page.keyboard.press("ArrowDown");
    await expect(look(page)).toHaveAccessibleName("Quick look at README.md");
    await page.keyboard.press(" ");
    await expect(look(page)).toHaveCount(0);
    await page.keyboard.press("ArrowUp");
    await expect(picked(page)).toHaveText(["Budget.csv"]);
  });

  test("open, up and back keep the place", async ({ page }) => {
    await row(page, "Hardware").dblclick();
    await expect(page).toHaveURL(drive.url("Hardware"));
    await expect(link(page, "BOM")).toBeVisible();
    await page.keyboard.press("ArrowDown");
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(drive.url("Hardware/BOM"));
    await expect(link(page, "parts.txt")).toBeVisible();
    await page.keyboard.press("Meta+ArrowUp");
    await expect(page).toHaveURL(drive.url("Hardware"));
    await expect(picked(page)).toHaveText(["BOM"]);
    await page.goBack();
    await page.goBack();
    await page.goBack();
    await expect(page).toHaveURL(drive.url());
    await expect(picked(page)).toHaveText(["Hardware"]);
  });

  test("F2 and a slow second click rename where the name stands, and Command-Z takes it back", async ({ page }) => {
    await link(page, "Team.md").click();
    await page.keyboard.press("F2");
    await page.keyboard.type("Crew");
    await page.keyboard.press("Enter");
    await expect(link(page, "Crew.md")).toBeVisible();
    await expect(picked(page)).toHaveText(["Crew.md"]);
    await page.keyboard.press("Meta+z");
    await expect(link(page, "Team.md")).toBeVisible();
    // Longer than a double click takes.
    await page.waitForTimeout(700);
    await link(page, "Team.md").click();
    await expect(rename(page)).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(rename(page)).toHaveCount(0);
  });

  test("F2 works right after a name was typed to find it", async ({ page }) => {
    await page.keyboard.type("team");
    await expect(picked(page)).toHaveText(["Team.md"]);
    await page.keyboard.press("F2");
    await expect(rename(page)).toBeFocused();
  });

  test("a change elsewhere leaves the name being typed alone", async ({ page }) => {
    await link(page, "Team.md").click();
    await page.keyboard.press("F2");
    await page.keyboard.type("Crew");
    await drive.write("other.txt", "from someone else");
    await expect(link(page, "other.txt")).toBeVisible();
    await expect(rename(page)).toHaveValue("Crew.md");
  });

  test("Backspace deletes, the next row takes the keys, and Command-Z puts it back", async ({ page }) => {
    await link(page, "Budget.csv").click();
    await expect(page.getByRole("table", { name: "Data" })).toContainText("x");
    await page.keyboard.press("Backspace");
    await expect(link(page, "Budget.csv")).toHaveCount(0);
    await expect(row(page, "README.md")).toBeFocused();
    await page.keyboard.press("Meta+z");
    await expect(link(page, "Budget.csv")).toBeVisible();
  });

  test("a file dragged into a folder comes back with Command-Z", async ({ page }) => {
    await row(page, "Budget.csv").dragTo(row(page, "Plans"));
    await expect(link(page, "Budget.csv")).toHaveCount(0);
    expect(await drive.paths()).toContain("Plans/Budget.csv");
    await page.keyboard.press("Meta+z");
    await expect(link(page, "Budget.csv")).toBeVisible();
  });

  test("search keeps its query on the way back, and clearing it returns", async ({ page }) => {
    await page.keyboard.press("Meta+k");
    await page.keyboard.type("Team");
    await expect(page).toHaveURL(/\?q=Team$/);
    await expect(page.getByRole("grid", { name: "Results" })).toBeVisible();
    await page.keyboard.press("ArrowDown");
    await expect(page.getByRole("grid")).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(drive.url("Team.md"));
    await page.goBack();
    await expect(page.getByRole("searchbox")).toHaveValue("Team");
    await page.getByRole("searchbox").fill("");
    await expect(page).toHaveURL(drive.url());
  });

  test("Edit and Done come back to the list with the file selected", async ({ page }) => {
    await link(page, "Team.md").click();
    await expect(beside(page, "Team.md")).toBeVisible();
    await page.getByRole("button", { name: "Edit" }).click();
    await expect(page).toHaveURL(`${drive.url("Team.md")}?edit=1`);
    await page.getByRole("button", { name: "Done" }).click();
    await expect(page).toHaveURL(drive.url());
    await expect(picked(page)).toHaveText(["Team.md"]);
  });

  test("the sort order is kept", async ({ page }) => {
    const column = page.getByRole("columnheader", { name: "When" });
    await column.getByRole("button").click();
    await expect(column).toHaveAttribute("aria-sort", "descending");
    await page.reload();
    await expect(drivesNav(page)).toBeVisible();
    await expect(column).toHaveAttribute("aria-sort", "descending");
  });
});

test("the pane beside a group of selected items names them", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Docs/": "", "a.txt": "one", "b.txt": "three" });
  await signIn();
  await page.goto(drive.url());
  await page.getByRole("grid").focus();
  await page.keyboard.press("ControlOrMeta+a");
  const pane = page.locator(".split-detail");
  await expect(pane.getByRole("status")).toHaveText("3 items selected");
  await expect(pane.locator(".bar")).toContainText("1 folder · 2 files, 8 bytes");
  await expect(pane.getByRole("list", { name: "Selected items" }).locator("bdi")).toHaveText(["Docs", "a.txt", "b.txt"]);
  await expect(pane.getByRole("button", { name: "Move to trash" })).toBeVisible();
});
