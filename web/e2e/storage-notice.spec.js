import { test, expect, link } from "./helpers.js";

test("a drive says when the shared storage is away or refuses the key, and stops saying so", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "plan.md": "# Plan" });
  let notice = "";
  await page.route(/\/v1\/me(\?|$)/, async (route) => {
    if (route.request().method() !== "GET") return route.fallback();
    const response = await route.fetch();
    const me = await response.json();
    if (me.server) Object.assign(me.server, { shared: true, notice });
    await route.fulfill({ response, json: me });
  });
  await signIn();
  await page.goto(drive.url());
  await expect(link(page, "plan.md")).toBeVisible();
  const says = page.locator(".side-foot").getByRole("status");
  await expect(says).toHaveCount(0);
  for (notice of ["The shared storage cannot be reached.", "The shared storage refuses the saved key."]) {
    await page.evaluate(() => dispatchEvent(new Event("focus")));
    await expect(says).toHaveText(notice);
    await expect(link(page, "plan.md")).toBeVisible();
  }
  notice = "";
  await page.evaluate(() => dispatchEvent(new Event("focus")));
  await expect(says).toHaveCount(0);
});
