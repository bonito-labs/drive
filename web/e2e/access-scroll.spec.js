import { Client, dialog, expect, test } from "./helpers.js";

test.use({
  seed: "empty",
  client: async ({ viewerServer }, use) => use(new Client(viewerServer)),
});

async function roster(page, client, signIn, width) {
  const drive = await client.drive();
  for (let i = 1; i <= 24; i++) {
    await client.send("POST", "/v1/tokens", { label: `Writer ${i}`, kind: "agent", grants: [{ drive: drive.id }] });
  }
  await client.send("POST", "/v1/tokens", { label: "Study laptop", kind: "device" });
  await page.setViewportSize({ width, height: 760 });
  await signIn();
  await page.goto(drive.url("", "access"));
  return page.getByRole("button", { name: "Sign out here" });
}

for (const width of [640, 720, 1140]) {
  test(`resizing while reading Agents leaves Devices offscreen at ${width}px`, async ({ page, client, signIn, browserName }) => {
    const here = await roster(page, client, signIn, width);
    // Agents created in the same clock tick can appear in either order.
    const first = page.getByRole("list", { name: "Agents" }).getByRole("button", { name: /^Remove Writer / }).first();
    await expect(first).toBeVisible();
    const tab = browserName === "webkit" ? "Alt+Tab" : "Tab";
    await page.getByRole("button", { name: "Connect an agent" }).focus();
    await page.keyboard.press(tab);
    await expect(first).toBeFocused();
    await page.keyboard.press(tab);
    await page.keyboard.press(tab);
    await expect(here).toBeFocused();
    await expect(here).toBeInViewport({ ratio: 1 });

    const pane = page.locator("main .settings");
    const box = await pane.boundingBox();
    await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
    await page.mouse.wheel(0, -2400);
    const top = () => pane.evaluate((el) => el.scrollTop);
    await expect.poll(top).toBe(0);
    await expect(first).toBeInViewport({ ratio: 1 });
    await expect(here).not.toBeInViewport();
    await page.setViewportSize({ width, height: 568 });
    // Check after the resize observer has had a chance to move the pane.
    await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));
    expect(await top()).toBe(0);
    await expect(first).toBeInViewport({ ratio: 1 });
    await expect(here).toBeFocused();
    await expect(here).not.toBeInViewport();

    await page.keyboard.press("End");
    const laptop = page.getByRole("button", { name: "Remove Study laptop" });
    await expect(laptop).toBeFocused();
    await expect(laptop).toBeInViewport({ ratio: 1 });
    await page.setViewportSize({ width, height: 420 });
    await expect(laptop).toBeInViewport({ ratio: 1 });
    await page.keyboard.press("Home");
    await expect(here).toBeFocused();
    await expect(here).toBeInViewport({ ratio: 1 });
    await expect(page.getByText("(this browser)")).toBeInViewport({ ratio: 1 });
  });
}

test("cancelling a device action in a narrow window leaves the roster in place", async ({ page, client, signIn }) => {
  const here = await roster(page, client, signIn, 640);
  await here.scrollIntoViewIfNeeded();
  await expect(here).toBeInViewport({ ratio: 1 });
  await here.click();
  await expect(dialog(page)).toHaveAccessibleName("Sign out of this browser?");
  await dialog(page).getByRole("button", { name: "Cancel" }).click();
  await expect(dialog(page)).toHaveCount(0);
  await expect(here).toBeInViewport({ ratio: 1 });
  await expect(page.getByText("(this browser)")).toBeInViewport({ ratio: 1 });
});
