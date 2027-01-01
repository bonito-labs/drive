import { drivesNav, expect, link, test } from "./helpers.js";

const signInLink = async (client) => (await client.send("POST", "/v1/session/links", {})).url;
const retry = (page) => page.getByRole("button", { name: "Try again" });

test.beforeEach(({ browserName, problems }) => {
  problems.allow(/status of 401 .*\/v1\/(me|drives)$/);
  // WebKit reports the stylesheet Playwright injects for its screenshots.
  if (browserName === "webkit") problems.allow(/web-inspector:\/\/bootstrap\.js$/, /^Refused to apply a stylesheet because its hash/);
});

test("a missing module can be retried without losing the one-use sign-in link", async ({ page, client, problems }) => {
  problems.allow(/status of 503 .*\/views\/files\.js/);
  const files = "**/views/files.js";
  await page.route(files, (route) => route.fulfill({ status: 503, contentType: "application/javascript", body: "" }));
  await page.goto(await signInLink(client));
  const opening = page.getByRole("region", { name: "Bonito Drive is taking a while to open" });
  await expect(opening).toBeVisible();
  expect(await page.evaluate(() => Boolean(location.hash))).toBe(true);
  await page.unroute(files);
  await opening.getByRole("button", { name: "Reload page" }).press("Enter");
  await expect(drivesNav(page)).toBeVisible();
  await expect(page.locator("#opening")).toHaveCount(0);
  expect(await page.evaluate(() => Boolean(location.hash))).toBe(false);
});

test("the page explains how to recover even when both startup scripts fail", async ({ page, client, problems }) => {
  problems.allow(/status of 503 .*\/(app|opening)\.js/);
  await page.route("**/{app,opening}.js", (route) => route.fulfill({ status: 503, contentType: "application/javascript", body: "" }));
  await page.goto(client.url);
  await expect(page.getByText("Check your connection to the drive, then reload this page.")).toBeVisible();
  await expect(page.getByRole("button", { name: "Reload page" })).toHaveCount(0);
});

test("a dropped sign-in waits for a click and checks who is here again", async ({ page, client, problems }) => {
  problems.allow(/ERR_CONNECTION_FAILED .*\/v1\/session$/, /access control checks|Blocked by Web Inspector|Could not connect/);
  const drive = await client.drive({ "Plans/budget.txt": "one" });
  await page.goto(drive.url("Plans"));
  await expect(page.getByRole("heading", { name: "Sign in to Bonito Drive" })).toBeVisible();

  const url = await signInLink(client);
  const requests = [];
  await page.route("**/v1/{session,me}", (route) => {
    const method = route.request().method();
    requests.push(method);
    if (method === "POST" && requests.length === 2) return route.abort("connectionfailed");
    return route.continue();
  });
  await page.goto(url);
  await expect(page.getByRole("alert")).toContainText("Cannot reach the server");
  expect(page.url()).toBe(client.url + "/signin");
  expect(await page.evaluate((code) => JSON.stringify([localStorage, sessionStorage, history.state]).includes(code),
    new URL(url).hash.slice(1).split(".")[0])).toBe(false);
  await expect(retry(page)).toBeVisible();
  expect(requests).toEqual(["GET", "POST"]);
  await retry(page).click();
  await expect(link(page, "budget.txt")).toBeVisible();
  expect(page.url()).toBe(drive.url("Plans"));
  expect(requests.slice(0, 4)).toEqual(["GET", "POST", "GET", "POST"]);
});

test("a rejected link has no retry", async ({ page, client, problems }) => {
  problems.allow(/status of 404 .*\/v1\/session$/);
  await page.route("**/v1/session", (route) => route.fulfill({ status: 404 }));
  await page.goto(await signInLink(client));
  await expect(page.getByRole("heading", { name: "That did not sign you in" })).toBeVisible();
  await expect(retry(page)).toHaveCount(0);
});

async function signInElsewhere(context, client) {
  const other = await context.newPage();
  await other.goto(await signInLink(client));
  await expect(drivesNav(other)).toBeVisible();
}

async function returnTo(page) {
  await page.bringToFront();
  // Headless browsers can keep both tabs focused.
  await page.evaluate(() => window.dispatchEvent(new Event("focus")));
}

test("retry still asks before switching the person who just signed in elsewhere", async ({ page, client, context, problems }) => {
  problems.allow(/status of (503|403) .*\/v1\/session$/);
  let attempts = 0;
  await page.route("**/v1/session", (route) => route.fulfill({ status: ++attempts === 1 ? 503 : 403 }));
  await page.goto(await signInLink(client));
  await expect(retry(page)).toBeVisible();
  await signInElsewhere(context, client);
  await returnTo(page);
  await retry(page).click();
  await expect(page.getByRole("button", { name: /^Stay signed in/ })).toBeVisible();
  await expect(page.getByRole("button", { name: "Switch to the other person" })).toBeVisible();
  expect(attempts).toBe(2);
});

test("returning to a waiting tab opens its folder even without tab messages", async ({ page, client, context }) => {
  await page.addInitScript(() => { delete window.BroadcastChannel; });
  const drive = await client.drive({ "Plans/Q3 & Q4/budget.txt": "one" });
  const asked = drive.url("Plans/Q3 & Q4");
  await page.goto(asked);
  await expect(page.getByRole("heading", { name: "Sign in to Bonito Drive" })).toBeVisible();
  await signInElsewhere(context, client);
  await returnTo(page);
  await expect(link(page, "budget.txt")).toBeVisible();
  expect(page.url()).toBe(asked);
  expect(await page.evaluate(() => sessionStorage.getItem("bonito.asked"))).toBeNull();
});

test("signing in elsewhere wakes a tab waiting to enter a device code", async ({ page, client, context }) => {
  await page.goto(client.url + "/device");
  await expect(page.getByRole("heading", { name: "Sign in to Bonito Drive" })).toBeVisible();
  await signInElsewhere(context, client);
  await expect(page.getByLabel("The code its terminal shows")).toHaveValue("");
});

test("a sign-in message still counts while a focus check is waiting for its answer", async ({ page, client, context }) => {
  await page.goto(client.url + "/device");
  await expect(page).toHaveTitle(/Sign in to Bonito Drive/);
  const held = Promise.withResolvers();
  await page.route("**/v1/me", (route) => held.resolve(route), { times: 1 });
  await returnTo(page);
  const check = await held.promise;
  const response = await check.fetch();
  try {
    expect(response.status()).toBe(401);
    await signInElsewhere(context, client);
  } finally {
    await check.fulfill({ response });
  }
  await expect(page.getByLabel("The code its terminal shows")).toHaveValue("");
});
