import { Drive, dialog, expect, test } from "./helpers.js";

test("a review link opens the live draft without carrying credentials or local choices", async ({ client, page, signIn }) => {
  const drive = await client.drive();
  const { id, name } = await client.send("POST", `${drive.base}/drafts`, { name: "Launch" });
  const work = new Drive(client, id, name);
  await work.write("brief.md", "Initial brief");
  await work.write("dates.md", "May 7");
  await signIn();
  await page.goto(drive.url("", "needs"));
  const choose = page.getByRole("checkbox", { name: "Choose dates.md" });
  await choose.uncheck();
  await page.getByRole("button", { name: "Share review" }).click();
  const box = dialog(page);
  const link = await box.getByRole("group", { name: "Review link" }).textContent();
  expect(link).toBe(drive.url(`draft/${id}`, "needs"));
  await expect(box).toContainText("already has access");
  await expect(box).toContainText("only works on this computer");
  await expect(box.getByRole("button", { name: "Copy the review link" })).toBeVisible();
  await box.getByRole("button", { name: "Done" }).click();
  await expect(choose).not.toBeChecked();
  await work.write("brief.md", "Latest brief");
  await page.goto(link);
  await expect(page.getByRole("region", { name: "Review of Launch" })).toContainText("Latest brief");
  await expect(choose).toBeChecked();
  expect(await drive.paths()).toEqual([]);
});
