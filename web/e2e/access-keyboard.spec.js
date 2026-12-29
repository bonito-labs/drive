import { Client, dialog, drivesNav, expect, test } from "./helpers.js";

// Keep the large roster out of the server shared by other tests.
test.use({
  seed: "empty",
  client: async ({ viewerServer }, use) => use(new Client(viewerServer)),
});

test("Tab passes hundreds of agent and device actions on the way to Trash", async ({ page, client, signIn, browserName }) => {
  const drive = await client.drive();
  for (let i = 1; i <= 100; i++) {
    await client.send("POST", "/v1/tokens", { label: `Writer ${i}`, kind: "agent", ttl: 3600e9, grants: [{ drive: drive.id }] });
  }
  await client.send("POST", "/v1/tokens", { label: "Study laptop", kind: "device" });
  await signIn();
  await page.goto(drive.url("", "access"));

  const agents = page.getByRole("list", { name: "Agents" });
  const devices = page.getByRole("list", { name: "Devices" });
  const remove = (i) => agents.getByRole("button", { name: `Remove Writer ${i}`, exact: true });
  const expiry = agents.getByRole("button", { name: /^Writer 2 expires in / });
  const another = page.getByRole("button", { name: "Sign in another browser" });
  const here = devices.getByRole("button", { name: "Sign out here (this browser)" });
  const laptop = devices.getByRole("button", { name: "Remove Study laptop" });
  const tab = browserName === "webkit" ? "Alt+Tab" : "Tab";
  const move = async (key, target) => {
    await page.keyboard.press(key);
    await expect(target).toBeFocused();
  };

  await expect(agents.getByRole("button")).toHaveCount(200);
  const connect = page.getByRole("button", { name: "Connect an agent" });
  const hint = page.getByText("↑↓ rows · ←→ actions", { exact: true });
  await connect.focus();
  await expect(hint).toBeHidden();
  const before = await connect.boundingBox();
  await move(tab, remove(1));
  await expect(hint).toBeInViewport({ ratio: 1 });
  expect(await connect.boundingBox()).toEqual(before);
  await move(tab, another);
  await move(`Shift+${tab}`, remove(1));
  await move("End", remove(100));
  await move("ArrowUp", remove(99));
  await move("Home", remove(1));
  await move("ArrowDown", remove(2));
  await move("ArrowLeft", expiry);
  await move("ArrowRight", remove(2));
  await move("ArrowLeft", expiry);
  await move("Enter", page.getByRole("menuitem", { name: "1 day from now" }));
  await move("End", page.getByRole("menuitem", { name: "Until it is removed" }));
  await page.keyboard.press("Enter");
  await expect(expiry).toHaveCount(0);
  await expect(remove(2)).toBeFocused();

  await move("Enter", dialog(page).getByRole("button", { name: "Cancel" }));
  await move(tab, dialog(page).getByRole("button", { name: "Remove", exact: true }));
  await page.keyboard.press("Enter");
  await expect(dialog(page)).toHaveCount(0);
  await expect(remove(2)).toHaveCount(0);
  await expect(remove(3)).toBeFocused();
  await move(tab, another);
  await expect(hint).toBeHidden();
  await move(tab, here);

  await laptop.click();
  await expect(dialog(page)).toBeVisible();
  await move("Escape", laptop);
  await move(`Shift+${tab}`, another);
  await move(tab, laptop);
  await move("Home", here);
  await page.keyboard.press(tab);
  await expect(devices.locator(":focus")).toHaveCount(0);

  await page.getByRole("button", { name: "Close Settings" }).press("Enter");
  const trash = drivesNav(page).getByRole("link", { name: "Trash" });
  for (let i = 0; i < 12 && !await trash.evaluate((el) => el === document.activeElement); i++) {
    await page.keyboard.press(tab);
  }
  await expect(trash).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(drive.url("", "trash"));
});

test("removing the last agent in a narrow window returns to the previous row, then Connect", async ({ page, client, signIn }) => {
  const drive = await client.drive();
  for (const label of ["First", "Last"]) {
    await client.send("POST", "/v1/tokens", { label, kind: "agent", grants: [{ drive: drive.id }] });
  }
  await page.setViewportSize({ width: 640, height: 640 });
  await signIn();
  await page.goto(drive.url("", "access"));
  const agents = page.getByRole("list", { name: "Agents" });
  const first = agents.getByRole("button", { name: "Remove First" });
  const last = agents.getByRole("button", { name: "Remove Last" });
  await expect(agents).toHaveAccessibleDescription(/arrow keys/);
  await first.press("End");
  await expect(last).toBeFocused();
  await expect(page.locator(".token-keys")).toHaveCount(1);
  await expect(page.locator(".token-keys")).toBeHidden();
  await expect(last).toBeInViewport({ ratio: 1 });
  const connect = page.getByRole("button", { name: "Connect an agent" });
  for (const [button, next] of [[last, first], [first, connect]]) {
    await button.click();
    await dialog(page).getByRole("button", { name: "Remove", exact: true }).click();
    await expect(button).toHaveCount(0);
    await expect(next).toBeFocused();
  }
});
