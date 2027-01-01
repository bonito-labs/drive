import { Client, dialog, expect, test } from "./helpers.js";

test.use({
  seed: "empty",
  client: async ({ viewerServer }, use) => use(new Client(viewerServer)),
});

test("the focused device and its action stay visible when agent rows wrap", async ({ page, client, signIn, browserName }) => {
  const drive = await client.drive();
  for (let i = 1; i <= 11; i++) {
    await client.send("POST", "/v1/tokens", { label: `Writer ${i}`, kind: "agent", grants: [{ drive: drive.id }] });
  }
  await page.setViewportSize({ width: 1140, height: 760 });
  await signIn();
  await page.goto(drive.url("", "access"));

  const tab = browserName === "webkit" ? "Alt+Tab" : "Tab";
  const current = page.getByRole("list", { name: "Devices" }).getByRole("listitem").first();
  const signOut = current.getByRole("button", { name: "Sign out here" });
  const visible = async () => {
    await expect(signOut).toBeFocused();
    await expect(signOut).toBeInViewport({ ratio: 1 });
    await expect(current.getByText("(this browser)")).toBeInViewport({ ratio: 1 });
  };

  const first = page.getByRole("list", { name: "Agents" }).getByRole("button", { name: /^Remove Writer / }).first();
  await expect(first).toBeVisible();
  await page.getByRole("button", { name: "Connect an agent" }).focus();
  await page.keyboard.press(tab);
  await expect(first).toBeFocused();
  await page.keyboard.press(tab);
  await expect(page.getByRole("button", { name: "Sign in another browser" })).toBeFocused();
  await page.keyboard.press(tab);
  await visible();
  for (const width of [720, 719, 721, 800, 640, 1140]) {
    await page.setViewportSize({ width, height: 760 });
    await visible();
  }
  await page.keyboard.press("Enter");
  await expect(dialog(page)).toHaveAccessibleName("Sign out of this browser?");
  await page.keyboard.press("Escape");
  await visible();
});
