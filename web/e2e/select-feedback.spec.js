import { expect, link, row, test, toast } from "./helpers.js";

const button = (scope, name) => scope.getByRole("button", { name, exact: true });

for (const [width, height] of [[1152, 720], [640, 400]]) {
  test(`stacked move warnings leave Move and Trash usable at ${width} × ${height}`, async ({ page, client, signIn, problems }) => {
    problems.allow(/status of 409 .*commits/);
    const drive = await client.drive({ "notes.txt": "hello", "plan.txt": "plan", "Work/": "", "Reports/": "" });
    await page.setViewportSize({ width, height });
    await signIn();
    await page.goto(drive.url());
    await button(page, "View options").click();
    await page.getByRole("menuitem", { name: "Hide preview pane" }).click();
    await link(page, "notes.txt").click();
    await row(page, "notes.txt").press("Shift+ArrowDown");
    const bar = page.getByRole("group", { name: "Selected" });
    const move = button(bar, "Move…");
    const dialog = page.getByRole("dialog");

    for (const path of ["Work", "Reports"]) {
      const { id, rev } = await drive.stat(path);
      await move.press("Enter");
      await button(dialog, path).click();
      await expect(button(dialog, "Move here")).toBeEnabled();
      await page.route(`**${drive.base}/commits`, async (route) => {
        await drive.commit([{ kind: "move", id, base: rev, to: `Former ${path}` }, { kind: "mkdir", path }]);
        await route.continue();
      }, { times: 1 });
      await button(dialog, "Move here").click();
      await expect(toast(page, `The folder ${path} was renamed`)).toBeVisible();
    }

    const alerts = toast(page, "renamed, moved or deleted");
    await expect(alerts).toHaveCount(2);
    await expect(bar).toContainText("2 items selected");
    const last = await alerts.last().boundingBox();
    expect(last.y + last.height).toBeLessThanOrEqual((await bar.boundingBox()).y);
    await move.click();
    await button(dialog, "Cancel").click();
    await button(bar, "Move to trash").click();
    await button(toast(page, "Moved 2 items to the trash."), "Undo").click();
    await expect(link(page, "notes.txt")).toBeVisible();
    expect(await drive.read("notes.txt")).toBe("hello");
    expect(await drive.read("plan.txt")).toBe("plan");
  });
}
