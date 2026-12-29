import { expect, test, toast } from "./helpers.js";

test("a file blocking a former folder leaves only that part of a restore in the trash", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 409 .*\/commits/);
  const blocked = "team/projects/reports/notes.txt";
  const drive = await client.drive({ [blocked]: "old notes", "plan.txt": "original" });
  const remove = async (path) => {
    const { id, rev } = await drive.stat(path);
    await drive.commit([{ kind: "delete", id, path, base: rev }]);
  };
  await remove(blocked);
  await remove("plan.txt");
  const folder = await drive.stat("team/projects");
  await drive.commit([{ kind: "move", id: folder.id, path: folder.path, base: folder.rev, to: "archive" }]);
  await drive.write("team/projects", "replacement");
  await drive.write("plan.txt", "new plan");

  await signIn();
  await page.goto(drive.url("", "trash"));
  const grid = page.getByRole("grid", { name: "Deleted files and folders" });
  await expect(grid).toHaveAttribute("aria-rowcount", "3");
  await grid.focus();
  await page.keyboard.press("ControlOrMeta+a");
  let commits = 0;
  page.on("request", (request) => {
    if (request.url().endsWith("/commits")) commits++;
  });
  await page.getByRole("button", { name: "Put back", exact: true }).click();
  const back = toast(page, "Put back 1 of 2 items.");
  await expect(back).toBeVisible();
  await expect(toast(page, "Rename team/projects and try again.")).toBeVisible();
  await expect(back).toContainText("plan 2.txt");
  await expect(grid).toHaveAttribute("aria-rowcount", "2");
  await expect(grid).toContainText("notes.txt");
  expect(commits).toBe(3); // Two collisions and one successful commit.
  expect(await drive.read("plan 2.txt")).toBe("original");
  await back.getByRole("button", { name: "Undo" }).click();
  await expect(grid).toHaveAttribute("aria-rowcount", "3");
  expect(await drive.read("plan.txt")).toBe("new plan");
  expect(await drive.read("team/projects")).toBe("replacement");
  expect(await drive.paths()).not.toContain("plan 2.txt");
});
