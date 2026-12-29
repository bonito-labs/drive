import { expect, test } from "./helpers.js";

test("the preview title has room above it and its actions stay together", async ({ page, client, server, signIn }) => {
  const { id } = await client.send("GET", "/v1/drives/Field%20notes");
  await signIn();
  await page.goto(`${server.url}/files/${id}`);
  const header = page.locator(".split-detail .file > .bar");
  for (const width of [1031, 641, 1440]) {
    await page.setViewportSize({ width, height: 658 });
    const title = header.getByRole("heading", { name: "README.md" });
    const edit = header.getByRole("button", { name: "Edit" });
    const more = header.getByRole("button", { name: "More actions", exact: true });
    await expect(edit).toBeVisible();
    await expect(more).toBeVisible();
    const [bar, name, actions, menu] = await Promise.all([header, title, edit, more].map((el) => el.boundingBox()));
    expect(name.y - bar.y).toBeGreaterThanOrEqual(16);
    expect(actions.y).toBeLessThan(name.y + name.height);
    expect(actions.y + actions.height).toBeGreaterThan(name.y);
    expect(menu.x + menu.width).toBeLessThanOrEqual(bar.x + bar.width);
    expect(Math.abs(menu.y + menu.height / 2 - (actions.y + actions.height / 2))).toBeLessThanOrEqual(1);
    await more.click();
    await expect(page.getByRole("menuitemradio", { name: "Preview", exact: true, checked: true })).toBeInViewport();
    await page.keyboard.press("Escape");
  }
});
