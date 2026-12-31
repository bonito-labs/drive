import { expect, test } from "./helpers.js";
import { disconnect } from "./offline.js";

test("losing the server while searching is said once", async ({ page, client, signIn, problems }) => {
  const drive = await client.drive({ "cell.md": "one cell\n" });
  await signIn();
  await page.goto(drive.url());
  for (const kind of ["entries?*glob=*", "search"]) await page.route(`**${drive.base}/${kind}`, (route) => disconnect(route, problems));
  const failed = [/[?&]glob=/, /\/search$/].map((url) => page.waitForEvent("requestfailed", (request) => url.test(request.url())));
  await page.goto(`${drive.url("", "search")}?q=cell`);
  await Promise.all(failed);
  await expect(page.getByLabel("Searching")).toHaveCount(0);
  await expect(page.getByText(/^Searching/)).toHaveCount(0);
  await expect(page.getByText("Cannot reach the server.")).toHaveCount(1);
  await expect(page.getByRole("alert").getByRole("heading", { name: "The search did not finish" })).toBeVisible();

  await page.unrouteAll();
  await page.getByRole("button", { name: "Try again" }).click();
  await expect(page.getByText("Cannot reach the server.")).toHaveCount(0);
  await expect(page.getByRole("row").filter({ hasText: "cell.md" })).toBeVisible();
});
