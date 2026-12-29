import { drivesNav, expect, link, test } from "./helpers.js";

const signInLink = async (client) => (await client.send("POST", "/v1/session/links", {})).url;
const signedOut = (page) => page.getByRole("heading", { name: "Sign in to Bonito Drive" });

// The style that WebKit reports is its own, for the screenshots of the test runner.
test.beforeEach(({ browserName, problems }) => {
  problems.allow(/status of 401 .*\/v1\/(me|drives)$/);
  if (browserName === "webkit") problems.allow(/web-inspector:|Refused to apply a stylesheet/);
});

test("a sign-in link goes on to the folder that asked for it", async ({ page, client }) => {
  const drive = await client.drive({ "Plans/Q3 & Q4/budget.txt": "one" });
  await page.goto(drive.url("Plans/Q3 & Q4"));
  await expect(signedOut(page)).toBeVisible();

  await page.goto(await signInLink(client));
  await expect(link(page, "budget.txt")).toBeVisible();
  expect(page.url()).toBe(drive.url("Plans/Q3 & Q4"));

  await page.goto(await signInLink(client));
  await expect(drivesNav(page)).toBeVisible();
  await expect(page).not.toHaveURL(/Plans/);
});

test("the folder is kept while a used link is replaced by a good one", async ({ page, browser, client, problems }) => {
  problems.allow(/status of 404 .*\/v1\/session$/);
  const drive = await client.drive({ "Plans/budget.txt": "one", "Plans/notes.txt": "two" });
  const used = await signInLink(client);
  const other = await browser.newContext();
  const elsewhere = await other.newPage();
  await elsewhere.goto(used);
  await expect(drivesNav(elsewhere)).toBeVisible();
  await other.close();

  const asked = `${drive.url("", "search")}?q=notes`;
  await page.goto(asked);
  await expect(signedOut(page)).toBeVisible();
  await page.goto(used);
  await expect(page.getByRole("heading", { name: "That did not sign you in" })).toBeVisible();
  await page.reload();
  await expect(signedOut(page)).toBeVisible();

  await page.goto(await signInLink(client));
  await expect(drivesNav(page)).toBeVisible();
  await expect(page).toHaveURL(asked);

  await page.goto(await signInLink(client));
  await expect(page).toHaveURL(drive.url());
});

test("a folder left for the front page is not opened later", async ({ page, client, server }) => {
  const drive = await client.drive({ "Plans/budget.txt": "one" });
  await page.goto(drive.url("Plans"));
  await expect(signedOut(page)).toBeVisible();
  await page.goto(server.url);
  await expect(signedOut(page)).toBeVisible();

  await page.goto(await signInLink(client));
  await expect(drivesNav(page)).toBeVisible();
  await expect(page).not.toHaveURL(/Plans/);
});
