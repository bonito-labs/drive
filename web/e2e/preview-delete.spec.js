import { expect, link, row, test, toast } from "./helpers.js";

test("a preview read that loses to a delete recovers with Undo", async ({ page, client, signIn, problems }) => {
  const drive = await client.drive({ "Budget.csv": "x,1\n", "README.md": "# Read me\n" });
  const { id, rev } = await drive.stat("Budget.csv");
  await signIn();

  // The delete must finish before the read reaches the server, and the list must not hear of it until the read is answered.
  const deleted = Promise.withResolvers();
  const resume = Promise.withResolvers();
  const preview = "**" + drive.base + "/files/Budget.csv*";
  await page.route(preview, async (route) => {
    await deleted.promise;
    await route.continue();
  }, { times: 1 });
  await page.route("**" + drive.base + "/changes?*", async (route) => {
    await resume.promise;
    await route.continue();
  });

  try {
    await page.goto(drive.url());
    const pending = page.waitForRequest(preview);
    await link(page, "Budget.csv").click();
    const request = await pending;
    problems.allow(new RegExp(`status of 404 .*/files/Budget\\.csv\\?rev=${rev}&id=${id}$`));
    await page.keyboard.press("Backspace");
    await expect(toast(page, "Moved Budget.csv to the trash.")).toBeVisible();
    deleted.resolve();

    expect((await request.response()).status()).toBe(404);
    const query = new URL(request.url()).searchParams;
    expect(query.get("rev")).toBe(String(rev));
    expect(query.get("id")).toBe(id);
    await expect(page.getByRole("heading", { name: "This file did not open" })).toBeVisible();
  } finally {
    deleted.resolve();
    resume.resolve();
  }
  await expect(link(page, "Budget.csv")).toHaveCount(0);
  await expect(row(page, "README.md")).toBeFocused();
  await expect(page.getByRole("heading", { name: "This file did not open" })).toHaveCount(0);

  await page.keyboard.press("Meta+z");
  await expect(link(page, "Budget.csv")).toBeVisible();
  await expect(page.getByRole("table", { name: "Data" })).toContainText("x");
  await expect(page.getByRole("heading", { name: "This file did not open" })).toHaveCount(0);
  expect(await drive.read("Budget.csv")).toBe("x,1\n");
});
