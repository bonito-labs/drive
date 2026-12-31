import { dialog, expect, test } from "./helpers.js";

test("a working button keeps its width and its name", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "a.txt": "a" });
  await signIn();
  await page.goto(drive.url());
  await page.getByRole("button", { name: "Create a drive" }).click();
  await dialog(page).getByRole("textbox").fill("Slow drive");
  let answer;
  const asked = new Promise((resolve) => { answer = resolve; });
  await page.route("**/v1/drives", async (route) => {
    if (route.request().method() === "POST") await asked;
    await route.continue();
  });
  const create = dialog(page).getByRole("button", { name: "Create drive" });
  const width = await create.evaluate((el) => el.offsetWidth);
  await create.click();
  await expect(create).toHaveAttribute("aria-busy", "true");
  await expect(create).toHaveCSS("-webkit-text-fill-color", "rgba(0, 0, 0, 0)");
  await expect(create).toHaveCSS("opacity", "1");
  expect(await create.evaluate((el) => el.offsetWidth)).toBe(width);
  answer();
  await expect(dialog(page)).toHaveCount(0);
});

test("a button says that its menu is open", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "a.txt": "a" });
  await signIn();
  await page.goto(drive.url());
  const button = page.getByRole("button", { name: "View options" });
  await expect(button).not.toHaveAttribute("aria-expanded");
  await button.press("Enter");
  await expect(page.getByRole("menu")).toBeVisible();
  await expect(button).toHaveAttribute("aria-expanded", "true");
  await page.keyboard.press("Escape");
  await expect(button).toBeFocused();
  await expect(button).not.toHaveAttribute("aria-expanded");
});
