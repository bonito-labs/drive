import { dialog, expect, link, newFolder, rename, row, test, toast } from "./helpers.js";

test.describe("changing things", () => {
  let drive;
  test.beforeEach(async ({ page, client, signIn, problems }) => {
    // The preview can still be asking for a folder when it is renamed or goes to the trash.
    problems.allow(/status of 404 .*\/entries\?folder=/);
    drive = await client.drive({ "docs/": "", "alpha.txt": "a", "beta.txt": "b", "gamma.txt": "g", "delta.txt": "d" });
    await signIn();
    await page.goto(drive.url());
    await expect(link(page, "gamma.txt")).toBeVisible();
  });

  const picked = (page) => page.getByRole("grid").locator("[aria-selected=true] .cell-name");
  const menu = async (page, name, item) => {
    await row(page, name).click({ button: "right" });
    await page.getByRole("menuitem", { name: item }).click();
  };

  test("new folder and rename, with taken and bad names", async ({ page, problems }) => {
    problems.allow(/status of 409/);
    await newFolder(page);
    await expect(rename(page)).toBeFocused();
    await rename(page).fill("docs");
    await page.keyboard.press("Enter");
    await expect(toast(page, "already")).toBeVisible();
    await rename(page).fill("a/b");
    await page.keyboard.press("Enter");
    await expect(toast(page, "slash")).toBeVisible();
    await rename(page).fill("plans");
    await page.keyboard.press("Enter");
    await expect(link(page, "plans")).toBeVisible();

    await menu(page, "alpha.txt", "Rename");
    await rename(page).fill("beta.txt");
    await page.keyboard.press("Enter");
    await expect(toast(page, "already")).toBeVisible();
    await rename(page).fill("..");
    await page.keyboard.press("Enter");
    await expect(toast(page, "..")).toBeVisible();
    await rename(page).fill("omega.txt");
    await page.keyboard.press("Enter");
    await expect(link(page, "omega.txt")).toBeVisible();
    expect(await drive.paths()).toEqual(["beta.txt", "delta.txt", "docs/", "gamma.txt", "omega.txt", "plans/"]);
  });

  test("undo takes a new folder away only while it is empty", async ({ page }) => {
    const create = async (name) => {
      await newFolder(page);
      await rename(page).fill(name);
      await page.keyboard.press("Enter");
      await expect(link(page, name)).toBeVisible();
    };
    await create("empty");
    await page.keyboard.press("ControlOrMeta+z");
    await expect(link(page, "New folder")).toBeVisible();
    await page.keyboard.press("ControlOrMeta+z");
    await expect(toast(page, "The new folder is gone again.")).toBeVisible();
    await expect(link(page, "New folder")).toHaveCount(0);

    await create("plans");
    await drive.write("plans/theirs.txt", "from a colleague");
    await page.keyboard.press("ControlOrMeta+z");
    await expect(link(page, "New folder")).toBeVisible();
    await page.keyboard.press("ControlOrMeta+z");
    await expect(toast(page, "no longer empty")).toBeVisible();
    expect(await drive.read("New folder/theirs.txt")).toBe("from a colleague");
  });

  test("move by dragging a row, with undo", async ({ page }) => {
    await row(page, "alpha.txt").dragTo(row(page, "docs"));
    await expect(link(page, "alpha.txt")).toHaveCount(0);
    expect(await drive.paths()).toContain("docs/alpha.txt");
    await toast(page, "Moved alpha.txt to docs.").getByRole("button", { name: "Undo" }).click();
    await expect(link(page, "alpha.txt")).toBeVisible();
    expect(await drive.paths()).toContain("alpha.txt");
  });

  test("move by dialog", async ({ page }) => {
    await menu(page, "beta.txt", "Move to…");
    await expect(page.locator(".code")).toHaveText("b");
    await dialog(page).getByRole("button", { name: "docs" }).click();
    await dialog(page).getByRole("button", { name: "Move here" }).click();
    await expect(link(page, "beta.txt")).toHaveCount(0);
    expect(await drive.paths()).toContain("docs/beta.txt");
  });

  test("trash with undo, and a folder asks first", async ({ page }) => {
    await menu(page, "alpha.txt", "Move to trash");
    await expect(link(page, "alpha.txt")).toHaveCount(0);
    await toast(page, "to the trash").getByRole("button", { name: "Undo" }).click();
    await expect(link(page, "alpha.txt")).toBeVisible();
    await menu(page, "docs", "Move to trash");
    await dialog(page).getByRole("button", { name: "Cancel" }).click();
    await expect(link(page, "docs")).toBeVisible();
    await menu(page, "docs", "Move to trash");
    await dialog(page).getByRole("button", { name: "Move to trash" }).click();
    await expect(link(page, "docs")).toHaveCount(0);
    expect(await drive.paths()).toEqual(["alpha.txt", "beta.txt", "delta.txt", "gamma.txt"]);
  });

  test("select with shift-click and command-click, then trash them together", async ({ page }) => {
    await row(page, "alpha.txt").click();
    await row(page, "delta.txt").click({ modifiers: ["Shift"] });
    await expect(picked(page)).toHaveText(["alpha.txt", "beta.txt", "delta.txt"]);
    await row(page, "gamma.txt").click({ modifiers: [process.platform === "darwin" ? "Meta" : "Control"] });
    await expect(page.getByText("4 items selected")).toBeVisible();
    await page.getByRole("button", { name: "Move to trash" }).click();
    await expect(link(page, "gamma.txt")).toHaveCount(0);
    expect(await drive.paths()).toEqual(["docs/"]);
    await toast(page, "Moved 4 items").getByRole("button", { name: "Undo" }).click();
    await expect(link(page, "gamma.txt")).toBeVisible();
  });

  test("keyboard only", async ({ page }) => {
    const focused = page.locator("[role=row]:focus .cell-name");
    await page.keyboard.press("ArrowDown");
    await expect(focused).toHaveText("docs");
    await page.keyboard.press("ArrowDown");
    await expect(focused).toHaveText("alpha.txt");
    await page.keyboard.press("End");
    await expect(focused).toHaveText("gamma.txt");
    await page.keyboard.press("Home");
    await expect(focused).toHaveText("docs");
    await page.keyboard.type("de");
    await expect(focused).toHaveText("delta.txt");
    await page.keyboard.press("Shift+ArrowUp");
    await expect(picked(page)).toHaveText(["beta.txt", "delta.txt"]);
    await page.keyboard.press("Escape");
    await expect(picked(page)).toHaveCount(0);
    await page.keyboard.press("ControlOrMeta+a");
    await expect(page.getByText("5 items selected")).toBeVisible();
    await page.keyboard.press("Escape");

    await page.keyboard.type("be");
    await page.keyboard.press("F2");
    await expect(rename(page)).toHaveValue("beta.txt");
    await page.keyboard.type("bravo");
    await page.keyboard.press("Enter");
    await expect(link(page, "bravo.txt")).toBeVisible();
    await expect(picked(page)).toHaveText(["bravo.txt"]);
    await expect(page.locator(".split-detail .src")).toHaveText("b");

    await page.keyboard.press("Delete");
    await expect(link(page, "bravo.txt")).toHaveCount(0);
    await expect(page.locator(".list:focus, .list :focus")).toHaveCount(1);

    await page.keyboard.press("Home");
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(drive.url("docs"));

    await page.keyboard.press("/");
    await expect(page.getByRole("searchbox")).toBeFocused();
    await page.keyboard.type("gamma");
    await expect(page).toHaveURL(new RegExp(`/search/${drive.id}\\?q=gamma`));
    await page.keyboard.press("Escape");
    await expect(page).toHaveURL(drive.url("docs"));
  });

  test("Escape closes a file and a dialog", async ({ page }) => {
    await link(page, "alpha.txt").dblclick();
    await expect(page).toHaveURL(drive.url("alpha.txt"));
    await expect(page.locator(".code")).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(page).toHaveURL(drive.url());
    await page.getByRole("button", { name: "New", exact: true }).click();
    await page.getByRole("menuitem", { name: "New note…" }).click();
    await expect(dialog(page)).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(dialog(page)).toHaveCount(0);
  });
});
