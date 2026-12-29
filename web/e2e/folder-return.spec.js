import { expect, link, test } from "./helpers.js";

test("going back to a folder shows it before the server answers, with what changed meanwhile", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Notes/a.md": "a", "Notes/b.md": "b", "Plans/c.md": "c" });
  await signIn();
  await page.goto(drive.url("Notes"));
  await expect(link(page, "a.md")).toBeVisible();
  await page.getByRole("navigation", { name: "Location" }).getByRole("link", { name: drive.name }).click();
  await expect(link(page, "Plans")).toBeVisible();
  await drive.commit([{ kind: "delete", path: "Notes/b.md", base: (await drive.stat("Notes/b.md")).rev }]);
  await drive.write("Notes/new.md", "new");
  await expect(page.getByRole("link", { name: "new.md" })).toBeVisible();

  const { promise: answered, resolve: answer } = Promise.withResolvers();
  await page.route(/\/entries\?/, async (route) => { await answered; await route.continue(); });
  try {
    await page.goBack();
    await expect(link(page, "a.md")).toBeVisible();
    await expect(link(page, "new.md")).toBeVisible();
    await expect(link(page, "b.md")).toHaveCount(0);
  } finally {
    answer();
  }
  await drive.write("Notes/later.md", "later");
  await expect(link(page, "later.md")).toBeVisible();
});
