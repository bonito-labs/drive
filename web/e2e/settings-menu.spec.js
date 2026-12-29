import { dialog, expect, test } from "./helpers.js";

const settings = (page) => page.getByRole("dialog", { name: "Settings", exact: true });
const command = async (page, path) => {
  const unhandled = await page.evaluate((detail) =>
    dispatchEvent(new CustomEvent("bonito-settings", { detail, cancelable: true })), path);
  expect(unhandled).toBe(false);
};

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => {
    window.webkit = { messageHandlers: { bonito: { postMessage() {} } } };
  });
});

test("Mac sharing commands switch sections in the same popup without losing either draft", async ({ page, client, signIn }) => {
  const current = await client.drive({ "order.txt": "400" });
  const other = await client.drive();
  const url = current.url("order.txt") + "?edit=1";
  await signIn();
  await page.goto(url);
  const editor = page.getByRole("textbox", { name: "Text of order.txt" });
  await editor.fill("400, gold foil");
  await command(page, "/settings/" + current.id);
  const popup = settings(page);
  const name = popup.getByLabel("Display name");
  await name.fill("Saved later");
  await command(page, "/people/" + other.id);
  await expect(popup.getByRole("heading", { name: other.name + " Only you" })).toBeVisible();

  await popup.getByRole("button", { name: "Invite someone" }).click();
  await command(page, "/access/" + current.id);
  await expect(dialog(page)).toHaveAccessibleName("Invite someone to " + other.name);
  await page.keyboard.press("Escape");
  await expect(popup.getByRole("heading", { name: other.name + " Only you" })).toBeVisible();
  await command(page, "/access/" + current.id);
  await expect(popup.getByRole("heading", { name: "Folder rules for " + current.name })).toBeVisible();
  await command(page, "/settings/" + current.id);
  await expect(popup.getByRole("heading", { name: "Devices", exact: true })).toBeVisible();
  await popup.getByRole("link", { name: "My profile" }).click();
  await expect(name).toHaveValue("Saved later");
  await page.goBack();
  await expect(popup).toHaveCount(0);
  await expect(page).toHaveURL(url);
  await expect(editor).toBeFocused();
  await expect(editor).toHaveValue("400, gold foil");
  expect(await current.read("order.txt")).toBe("400");
});

test("a Mac command from a bookmarked settings section keeps its drive across reload", async ({ page, client, signIn }) => {
  const current = await client.drive();
  const other = await client.drive();
  await signIn();
  await page.goto(current.url("", "people"));
  const popup = settings(page);
  await expect(popup.getByRole("heading", { name: current.name + " Only you" })).toBeVisible();
  const menu = popup.getByRole("button", { name: "Drive actions" });
  await menu.press("Enter");
  await command(page, "/access/" + other.id);
  await expect(page.getByRole("menu", { name: "Drive actions" })).toBeVisible();
  await page.keyboard.press("Escape");
  await command(page, "/access/" + other.id);
  await expect(popup.getByRole("heading", { name: "Folder rules for " + other.name })).toBeVisible();
  await expect(page).toHaveURL(current.url("access/" + other.id, "settings"));
  await page.reload();
  await expect(popup.getByRole("heading", { name: "Folder rules for " + other.name })).toBeVisible();
  await popup.getByRole("button", { name: "Close Settings" }).click();
  await expect(page).toHaveURL(current.url());
});
