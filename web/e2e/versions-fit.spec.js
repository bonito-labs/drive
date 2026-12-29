import { test, expect } from "./helpers.js";

test("a conflict marker leaves the file name readable next to the date", async ({ page, server, client, signIn }) => {
  const { id } = await client.send("GET", "/v1/drives/Field%20notes");
  await signIn();
  await page.goto(`${server.url}/files/${id}`);
  const copy = page.getByRole("row").filter({ hasText: /README \(conflict / });
  const name = copy.getByRole("link");
  await page.setViewportSize({ width: 1280, height: 680 });
  expect(await copy.getByText("second version").evaluate((el) => el.clientWidth >= el.scrollWidth && el.clientWidth > 60)).toBe(true);
  for (const width of [640, 800, 1031]) {
    await page.setViewportSize({ width, height: 680 });
    await expect(name).toBeVisible();
    await expect(name).toHaveAccessibleName(/^README \(conflict .+\)\.md$/);
    await expect(copy).toHaveAccessibleName(/second version/i);
    const title = await name.getAttribute("title");
    expect(title).toBe(await name.textContent());
    const cell = copy.getByRole("gridcell").first();
    await expect.poll(() => cell.evaluate((el) => {
      const label = el.querySelector(".name").getBoundingClientRect();
      return label.width >= 64 && el.scrollWidth <= el.clientWidth && label.right <= el.nextElementSibling.getBoundingClientRect().left;
    })).toBe(true);
    const preview = page.locator(".reading-bar");
    await expect(preview.getByRole("link", { name: "Compare 2 versions" })).toBeVisible();
    await expect.poll(() => page.locator(".bar").evaluateAll((bars) =>
      new Set(bars.map((el) => el.getBoundingClientRect().bottom)).size)).toBe(1);
    const file = preview.getByRole("heading", { name: "README.md" });
    expect(await file.evaluate((el) => el.clientWidth >= el.scrollWidth)).toBe(true);
  }
});

test("compare both revisions before choosing at every width", async ({ page, server, client, signIn }) => {
  const { id } = await client.send("GET", "/v1/drives/Field%20notes");
  await signIn();
  await page.goto(`${server.url}/files/${id}`);
  await page.getByRole("link", { name: "Compare 2 versions" }).click();
  const decisions = page.getByRole("group", { name: "Which to keep" });
  const modes = page.getByRole("group", { name: "View versions" });
  for (const width of [640, 768, 1031]) {
    await page.setViewportSize({ width, height: 680 });
    await expect(decisions).toBeVisible();
    await expect(modes).toBeVisible();
    const button = (name) => decisions.getByRole("button", { name, exact: true });
    for (const name of ["Keep version 1", "Keep version 2", "Keep both"]) {
      await expect(button(name)).toBeInViewport({ ratio: 1 });
    }
    for (const group of [modes, decisions]) {
      expect(await group.evaluate((el) => {
        const choices = [...el.querySelectorAll("button")];
        return el.scrollWidth <= el.clientWidth && choices.every((b) =>
          b.offsetTop === choices[0].offsetTop && b.scrollWidth <= b.clientWidth);
      })).toBe(true);
    }
    const body = page.locator(".needs-detail .detail-body");
    expect(await body.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
    expect((await decisions.boundingBox()).y).toBeGreaterThan((await body.boundingBox()).y);
    await modes.getByRole("button", { name: "Version 2" }).click();
    await expect(body.getByRole("region", { name: "Source" })).toBeVisible();
    await modes.getByRole("button", { name: "Compare" }).click();
    await expect(body.locator(".diff")).toBeVisible();
  }
});
