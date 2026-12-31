import { drivesNav, expect, link, row, test, toast } from "./helpers.js";

test("putting an open file back retires its trash undo", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "plan.txt": "Wednesday" });
  await signIn();
  await page.goto(drive.url("plan.txt"));
  await expect(page.locator(".code")).toHaveText("Wednesday");
  await page.getByRole("button", { name: "More actions", exact: true }).click();
  await page.getByRole("menuitem", { name: "Move to trash" }).click();
  const moved = toast(page, "Moved plan.txt to the trash.");
  await expect(moved.getByRole("button", { name: "Undo" })).toBeVisible();
  await page.getByRole("button", { name: "Put it back" }).click();
  await expect(page.locator(".code")).toHaveText("Wednesday");
  await expect(moved).toHaveCount(0, { timeout: 1500 });
});

async function trash(page, name) {
  await row(page, name).click({ button: "right" });
  await page.getByRole("menuitem", { name: "Move to trash" }).click();
  await expect(link(page, name)).toHaveCount(0);
}

async function restoreElsewhere(drive, path) {
  const { entries } = await drive.client.send("GET", `${drive.base}/entries?recursive=true&deleted=true`);
  const { id, rev } = entries.find((entry) => entry.path === path);
  await drive.commit([{ kind: "restore", id, base: rev }]);
}

test("a dismissed trash undo stops taking Command-Z when that file comes back", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "first.txt": "one", "second.txt": "two" });
  await signIn();
  await page.goto(drive.url());
  await trash(page, "first.txt");
  await trash(page, "second.txt");
  await toast(page, "Moved second.txt").getByRole("button", { name: "Dismiss" }).click();
  await restoreElsewhere(drive, "second.txt");
  await expect(link(page, "second.txt")).toBeVisible();
  await page.keyboard.press("ControlOrMeta+z");
  await expect(link(page, "first.txt")).toBeVisible();
  expect(await drive.paths()).toEqual(["first.txt", "second.txt"]);
});

test("undo only puts back the rest of a batch, even if one file was deleted again", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "alpha.txt": "one", "beta.txt": "two" });
  await signIn();
  await page.goto(drive.url());
  await row(page, "alpha.txt").click();
  await row(page, "beta.txt").click({ modifiers: ["Shift"] });
  await page.getByRole("button", { name: "Move to trash" }).click();
  await expect(toast(page, "Moved 2 items to the trash.")).toBeVisible();
  await restoreElsewhere(drive, "alpha.txt");
  const remaining = toast(page, "Moved beta.txt to the trash.");
  await expect(remaining).toBeVisible();
  await trash(page, "alpha.txt");
  await remaining.getByRole("button", { name: "Undo" }).click();
  await expect(toast(page, "Put beta.txt back.")).toBeVisible();
  expect(await drive.paths()).toEqual(["beta.txt"]);
  await page.keyboard.press("ControlOrMeta+z");
  await expect(link(page, "alpha.txt")).toBeVisible();
  expect(await drive.paths()).toEqual(["alpha.txt", "beta.txt"]);
});

test("putting a file back in Trash keeps its newer Undo and the other drive’s deletion", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 404 .*\/files\/plan\.txt\?rev=1&id=/); // the preview may ask as the file is deleted
  const first = await client.drive({ "plan.txt": "one" });
  const other = await client.drive({ "plan.txt": "two" });
  const drives = await Promise.all([first, other].map((drive) => client.send("GET", drive.base)));
  await page.route("**/v1/drives", (route) => route.fulfill({ json: { drives } }));
  await signIn();
  await page.goto(first.url());
  await trash(page, "plan.txt");
  await drivesNav(page).getByRole("link", { name: other.name, exact: true }).click();
  await expect(page).toHaveURL(other.url());
  await trash(page, "plan.txt");
  await expect(toast(page, "Moved plan.txt")).toHaveCount(2);
  await drivesNav(page).getByRole("link", { name: "Trash", exact: true }).click();
  await page.getByRole("row").filter({ hasText: "plan.txt" }).click();
  await page.getByRole("button", { name: "Put back", exact: true }).click();
  await expect(toast(page, "Put back plan.txt.")).toBeVisible();
  await expect(page.getByRole("heading", { name: "The trash is empty" })).toBeVisible();
  await page.keyboard.press("ControlOrMeta+z");
  await expect(toast(page, "Moved plan.txt to the trash again.")).toBeVisible();
  await page.keyboard.press("ControlOrMeta+z");
  await expect(toast(page, "Put plan.txt back.")).toBeVisible();
  expect(await first.paths()).toEqual(["plan.txt"]);
  expect(await other.paths()).toEqual([]);
});
