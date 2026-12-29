import { Client, expect, test } from "./helpers.js";

test("Back to Activity remembers the default preview when another change arrives", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "first.txt": "Original" });
  const { rev } = await drive.stat("first.txt");
  const { secret } = await client.send("POST", "/v1/tokens", { label: "Writer", kind: "agent", grants: [{ drive: drive.id, write: true }] });
  const bot = new Client({ url: client.url, token: secret });
  await signIn();
  const activity = drive.url("", "activity");
  await page.goto(activity);
  const link = page.locator(".split-detail").getByRole("link", { name: "first.txt", exact: true });
  await link.click();
  await expect(page).toHaveURL(`${drive.url("first.txt")}?v=${rev}`);
  await expect(page.locator(".file-body .code")).toHaveText("Original");
  await bot.send("PUT", `${drive.base}/files/later.txt?base=0`, "Later", { "Bonito-Session": "new-work" });
  await page.goBack();
  await expect(page).toHaveURL(`${activity}?item=group%2F${rev}`);
  const grid = page.getByRole("grid", { name: "Activity" });
  await expect(grid.getByRole("row").filter({ hasText: "Added later.txt" })).toBeVisible();
  await expect(grid.getByRole("row", { selected: true })).toContainText("Added first.txt");
  await expect(link).toBeVisible();
});
