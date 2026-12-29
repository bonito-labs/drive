import { expect, link, test } from "./helpers.js";

test.use({ seed: "many" });

test("10,000 files in one folder", async ({ page, client, server, signIn }, info) => {
  const { id } = await client.send("GET", "/v1/drives/Archive");
  await signIn();
  const times = {};
  const time = async (what, limit, run) => {
    const started = Date.now();
    await run();
    times[what] = Date.now() - started;
    expect(times[what], what).toBeLessThan(limit);
  };
  const rows = page.locator(".list .rows [role=row]");
  const few = async () => expect(await rows.count()).toBeLessThan(200);

  await time("first rows", 1500, async () => {
    await page.goto(`${server.url}/files/${id}/readings`);
    await expect(link(page, "reading-00000.txt")).toBeVisible();
  });
  await time("all listed", 10_000, () => expect(page.getByRole("grid")).toHaveAttribute("aria-rowcount", "10001", { timeout: 10_000 }));
  await few();
  await time("scroll to end", 1000, async () => {
    await page.locator(".list").evaluate((list) => { list.scrollTop = list.scrollHeight; });
    await expect(link(page, "reading-09999.txt")).toBeInViewport();
  });
  await few();
  await time("End key", 1000, async () => {
    await link(page, "reading-09999.txt").locator("xpath=ancestor::*[@role='row']").focus();
    await page.keyboard.press("Home");
    await expect(link(page, "reading-00000.txt")).toBeInViewport();
    await page.keyboard.press("End");
    await expect(link(page, "reading-09999.txt")).toBeInViewport();
  });
  await time("sort", 1000, async () => {
    await page.getByRole("columnheader", { name: "Name" }).getByRole("button").click();
    await page.locator(".list").evaluate((list) => { list.scrollTop = 0; });
    await expect(link(page, "reading-09999.txt")).toBeInViewport();
  });
  await time("select all", 1000, async () => {
    await page.getByRole("grid").focus();
    await page.keyboard.press("ControlOrMeta+a");
    await expect(page.getByText("10,000 items selected")).toBeVisible();
  });
  await few();
  console.log(`${info.project.name} 10,000 files (ms): ${JSON.stringify(times)}`);
});
