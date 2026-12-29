import { expect, link, test } from "./helpers.js";

const recent = (page) => page.getByRole("region", { name: "Recently changed" });

test("recent files follow a moved parent without reading the old folder again", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "docs/field/report.txt": "rain" });
  const { id, rev } = await drive.stat("docs");
  await signIn();
  const reads = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (url.pathname === drive.base + "/recent") reads.push(url.searchParams.get("folder"));
  });
  await page.goto(drive.url("docs/field"));
  const report = recent(page).getByRole("link", { name: /report.txt/ });
  await expect(report).toHaveAttribute("href", new URL(drive.url("docs/field/report.txt")).pathname);
  await drive.commit([{ kind: "move", id, base: rev, to: "papers" }]);
  await expect(page).toHaveURL(drive.url("papers/field"));
  await expect(report).toHaveAttribute("href", new URL(drive.url("papers/field/report.txt")).pathname);
  expect(reads).toEqual(["docs/field", "papers/field"]);

  await drive.write("papers/field/forecast.txt", "sun");
  await expect(recent(page).getByRole("link").first()).toContainText("forecast.txt");
  await expect(link(page, "forecast.txt")).toBeVisible();
  expect(reads).toEqual(["docs/field", "papers/field", "papers/field"]);
});

test("a replacement folder cannot supply an in-flight recent preview", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "docs/report.txt": "rain" });
  const { id, rev } = await drive.stat("docs");
  await signIn();
  const resume = Promise.withResolvers();
  await page.route("**" + drive.base + "/changes?*", async (route) => {
    await resume.promise;
    await route.continue();
  });
  await page.route("**" + drive.base + "/recent?*", async (route) => {
    await drive.commit([{ kind: "move", id, base: rev, to: "papers" }]);
    await drive.write("docs/replacement.txt", "sun");
    await route.continue();
  }, { times: 1 });
  try {
    const response = page.waitForResponse("**" + drive.base + "/recent?*");
    await page.goto(drive.url("docs"));
    const stale = await response;
    expect((await stale.json()).files).toEqual([]);
    await expect(page.getByRole("heading", { name: "Select a file to preview it" })).toBeVisible();
  } finally {
    resume.resolve();
  }
  await expect(page).toHaveURL(drive.url("papers"));
  const report = recent(page).getByRole("link", { name: /report.txt/ });
  await expect(report).toHaveAttribute("href", new URL(drive.url("papers/report.txt")).pathname);
});

test("a bad recent response still offers a retry at the current path", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "docs/report.txt": "rain" });
  await signIn();
  await page.route("**" + drive.base + "/recent?*", (route) => route.fulfill({ body: "incomplete" }), { times: 1 });
  await page.goto(drive.url("docs"));
  const error = page.getByRole("alert").filter({ hasText: "Could not load recent files." });
  await error.getByRole("button", { name: "Try again" }).click();
  await expect(recent(page).getByRole("link", { name: /report.txt/ })).toBeVisible();
  await expect(error).toHaveCount(0);
});
