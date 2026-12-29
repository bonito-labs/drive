import { expect, test } from "./helpers.js";

test("discarding a restored draft preserves typing during the server read", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "plan.txt": "original" });
  await signIn();
  await page.goto(drive.url("plan.txt") + "?edit=1");
  const box = page.getByRole("textbox", { name: "Text of plan.txt" });
  await box.fill("draft");
  await page.reload();
  await expect(box).toHaveValue("draft");

  let hold;
  const pending = new Promise((resolve) => { hold = resolve; });
  await page.route("**/manifest?*", (route) => hold(route), { times: 1 });
  await page.getByRole("button", { name: "Discard" }).click();
  const read = await pending;
  await box.fill("draft with new words");
  await read.continue();
  await expect(page.locator(".toast")).toBeVisible();
  await expect(box).toHaveValue("draft with new words");
  await page.reload();
  await expect(box).toHaveValue("draft with new words");
  expect(await drive.read("plan.txt")).toBe("original");
});
