import { expect, showFileMode, test, toast, toggleHistory } from "./helpers.js";

test("history, changes, compare, restore and undo", async ({ page, client, signIn }) => {
  const drive = await client.drive();
  for (const text of ["one\n", "one\ntwo\n", "one\ntwo\nthree\n"]) await drive.write("v.txt", text);
  await signIn();
  await page.goto(drive.url("v.txt"));
  const history = page.getByRole("complementary", { name: "History" });
  await expect(history).toHaveCount(0);
  await toggleHistory(page);
  await expect(history.getByRole("listitem")).toHaveCount(3);
  await toggleHistory(page);
  await expect(history).toHaveCount(0);
  await toggleHistory(page);

  const version = (i) => history.getByRole("listitem").nth(i).getByRole("button");
  await expect(version(0)).toHaveAttribute("aria-current", "true");
  await version(1).click();
  await expect(version(1)).toHaveAttribute("aria-current", "true");
  await expect(page.getByText(/^Version from /)).toBeVisible();
  await expect(page.locator(".code .line")).toHaveCount(2);
  await version(2).click();
  await expect(page.locator(".code .line")).toHaveCount(1);
  await version(1).click();
  await expect(page).toHaveURL(/\?v=\d+$/);

  await showFileMode(page, "Changes");
  await expect(page.locator(".diff-sum")).toContainText("1 line added, 0 removed");
  await expect(page.locator(".diff .line.add .src")).toHaveText("two\n");
  expect(await page.getByRole("group", { name: "Compare with" }).evaluate((el) => el.offsetWidth < el.parentElement.clientWidth / 2)).toBe(true);
  await page.getByRole("button", { name: "With now" }).click();
  await expect(page.locator(".diff .line.add .src")).toHaveText("three\n");
  await showFileMode(page, "Preview", "Changes");

  await page.getByRole("button", { name: "Restore this version" }).click();
  await expect(page.getByText(/^Version from /)).toHaveCount(0);
  await expect(page.locator(".code .line")).toHaveCount(2);
  await expect(history.getByRole("listitem")).toHaveCount(4);
  expect(await drive.read("v.txt")).toBe("one\ntwo\n");
  await toast(page, "Restored the version").getByRole("button", { name: "Undo" }).click();
  await expect(page.locator(".code .line")).toHaveCount(3);
  expect(await drive.read("v.txt")).toBe("one\ntwo\nthree\n");
});

test("Escape goes back to now, then to the folder", async ({ page, client, signIn }) => {
  const drive = await client.drive();
  await drive.write("f/v.txt", "1");
  await drive.write("f/v.txt", "2");
  await signIn();
  await page.goto(drive.url("f/v.txt"));
  await toggleHistory(page);
  await page.getByRole("complementary", { name: "History" }).getByRole("listitem").nth(1).getByRole("button").click();
  await expect(page.locator(".code")).toHaveText("1\n");
  await page.keyboard.press("Escape");
  await expect(page.locator(".code")).toHaveText("2\n");
  await expect(page).toHaveURL(drive.url("f/v.txt"));
  await page.keyboard.press("Escape");
  await expect(page).toHaveURL(drive.url("f"));
});
