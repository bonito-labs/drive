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

test("a file row reads on one line, and the sorted heading stays over its times", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Plan.md": "# Plan\n" });
  await page.setViewportSize({ width: 1280, height: 800 });
  await signIn();
  await page.goto(drive.url());
  const row = page.getByRole("row").filter({ hasText: "Plan.md" });
  await expect(row).toBeVisible();
  const baselines = await row.evaluate((el) => [...el.querySelectorAll(".name bdi, .actor, time")].map((text) => {
    const mark = document.createElement("span");
    mark.style.display = "inline-block";
    text.append(mark);
    const { bottom } = mark.getBoundingClientRect();
    mark.remove();
    return bottom;
  }));
  expect(baselines).toHaveLength(3);
  expect(Math.max(...baselines) - Math.min(...baselines)).toBeLessThan(.5);

  const heading = page.getByRole("columnheader", { name: "When" });
  const label = () => heading.locator("span").evaluate((el) => el.getBoundingClientRect().right);
  const before = await label();
  await heading.getByRole("button").click();
  await expect(heading).toHaveAttribute("aria-sort", "descending");
  expect(await label()).toBe(before);
});
