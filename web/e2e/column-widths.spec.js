import { expect, test } from "./helpers.js";

test("wide saved columns yield to the file name and return when space allows", async ({ page, server, client, signIn }) => {
  const { id } = await client.send("GET", "/v1/drives/Field%20notes");
  await signIn();
  await page.addInitScript(() => {
    localStorage.setItem("bonito.columns", JSON.stringify({ who: 360, size: 360, changed: 360 }));
    localStorage.setItem("bonito.sidebar", "320");
    localStorage.setItem("bonito.split", "1500");
  });
  await page.goto(`${server.url}/files/${id}`);
  const grid = page.getByRole("grid", { name: "Files" });
  const file = grid.getByRole("link", { name: "README.md", exact: true });
  const date = grid.getByRole("columnheader", { name: "When" });
  for (const width of [640, 1024, 1210, 800, 2260]) {
    await page.setViewportSize({ width, height: 720 });
    await expect(page.locator(".split")).toHaveCount(1);
    await expect(file).toBeVisible();
    await expect.poll(() => file.evaluate((link) => {
      const row = link.closest("[role=row]");
      return link.clientWidth >= link.scrollWidth && row.clientWidth >= row.scrollWidth;
    })).toBe(true);
  }
  await expect.poll(() => date.evaluate((el) => el.clientWidth)).toBe(360);

  // Dragging a constrained column starts from its actual width, not the stored one.
  await page.setViewportSize({ width: 641, height: 720 });
  // Reading a width forces layout before the list has removed the columns that no longer fit.
  await expect(grid.getByRole("columnheader")).toHaveText(["Name", "When"]);
  await expect.poll(() => date.evaluate((el) => el.clientWidth)).toBeLessThan(100);
  const before = await date.boundingBox();
  const grip = await date.locator(".grip").boundingBox();
  await page.mouse.move(grip.x + 0.5, grip.y + 5);
  await page.mouse.down();
  await page.mouse.move(grip.x + 16.5, grip.y + 5);
  await page.mouse.up();
  await expect.poll(() => date.evaluate((el) => el.clientWidth)).toBe(Math.round(before.width) - 16);
});
