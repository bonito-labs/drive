import { Client, drivesNav, expect, link, test } from "./helpers.js";
import { disconnect, expectStatus } from "./offline.js";

const signInLink = async (client) => (await client.send("POST", "/v1/session/links", {})).url;
const signedOut = (page) => page.getByRole("heading", { name: "Sign in to Bonito Drive" });
const didNotOpen = (page) => page.getByRole("heading", { name: "Bonito Drive did not open" });
const retry = (page) => page.getByRole("button", { name: "Try again" });
const tell = (page, name) => page.evaluate((type) => window.dispatchEvent(new Event(type)), name);

function signedOutReads(problems, client) {
  expectStatus(problems, client.url + "/v1/me", 401);
  expectStatus(problems, client.url + "/v1/drives", 401);
}

/** Drops the reads that say who is here, for this tab only. */
async function network(page, problems, down = false) {
  const state = { down, dropped: 0 };
  await page.route(/\/v1\/(me|drives)$/, (route) => {
    if (!state.down) return route.continue();
    state.dropped++;
    return disconnect(route, problems);
  });
  return state;
}

async function signInElsewhere(context, client, url) {
  const other = await context.newPage();
  await other.goto(url ?? await signInLink(client));
  await expect(drivesNav(other)).toBeVisible();
  await other.close();
}

test("a waiting tab opens its folder when the network is slower than the lid", async ({ page, client, context, problems }) => {
  signedOutReads(problems, client);
  await page.addInitScript(() => { delete window.BroadcastChannel; });
  const drive = await client.drive({ "Plans/budget.txt": "one" });
  await page.goto(drive.url("Plans"));
  await expect(signedOut(page)).toBeVisible();

  const net = await network(page, problems, true);
  await signInElsewhere(context, client);
  net.dropped = 0;
  await tell(page, "focus");
  await expect.poll(() => net.dropped).toBeGreaterThanOrEqual(3);
  net.down = false;
  await expect(link(page, "budget.txt")).toBeVisible();
  expect(page.url()).toBe(drive.url("Plans"));
});

test("a search that opened offline goes on by itself once signed in", async ({ page, client, context, problems }) => {
  expectStatus(problems, client.url + "/v1/me", 401);
  const drive = await client.drive({ "Plans/notes.txt": "two" });
  const asked = `${drive.url("", "search")}?q=notes`;
  await signInElsewhere(context, client);
  const net = await network(page, problems, true);
  await page.goto(asked);
  await expect(didNotOpen(page)).toBeVisible();
  await expect(retry(page)).toBeVisible();
  net.down = false;
  await expect(drivesNav(page)).toBeVisible();
  expect(page.url()).toBe(asked);
});

test("a folder that opened offline is still kept for the sign-in link", async ({ page, client, problems }) => {
  signedOutReads(problems, client);
  const drive = await client.drive({ "Plans/budget.txt": "one" });
  const net = await network(page, problems, true);
  await page.goto(drive.url("Plans"));
  await expect(didNotOpen(page)).toBeVisible();
  net.down = false;
  await expect(signedOut(page)).toBeVisible();
  await page.goto(await signInLink(client));
  await expect(link(page, "budget.txt")).toBeVisible();
  expect(page.url()).toBe(drive.url("Plans"));
});

test("a sign-in that works just before the network goes still ends at the folder", async ({ page, client, problems }) => {
  signedOutReads(problems, client);
  const drive = await client.drive({ "Plans/budget.txt": "one" });
  await page.goto(drive.url("Plans"));
  await expect(signedOut(page)).toBeVisible();

  const net = await network(page, problems);
  let posts = 0;
  await page.route("**/v1/session", async (route) => {
    posts++;
    const response = await route.fetch();
    net.down = true;
    await route.fulfill({ response });
  });
  await page.goto(await signInLink(client));
  await expect(didNotOpen(page)).toBeVisible();
  expect(page.url()).toBe(drive.url("Plans"));
  net.down = false;
  await expect(link(page, "budget.txt")).toBeVisible();
  expect(posts).toBe(1);
});

test("the tries stop, and start again when the network returns", async ({ page, client, context, problems }) => {
  expectStatus(problems, client.url + "/v1/me", 401);
  await page.clock.install();
  const drive = await client.drive({ "Plans/budget.txt": "one" });
  await signInElsewhere(context, client);
  const net = await network(page, problems, true);
  await page.goto(drive.url("Plans"));
  await expect(didNotOpen(page)).toBeVisible();
  let quiet = 0;
  for (let i = 0; i < 60 && quiet < 5; i++) {
    const before = net.dropped;
    await page.clock.runFor(20_000);
    await page.waitForTimeout(50);
    quiet = net.dropped === before ? quiet + 1 : 0;
  }
  expect(quiet).toBe(5);
  // Six loads of two reads, each sent three times.
  expect(net.dropped).toBe(36);
  net.down = false;
  await tell(page, "online");
  await expect(link(page, "budget.txt")).toBeVisible();
  expect(page.url()).toBe(drive.url("Plans"));
});

/** Leaves the tab at a sign-in link whose request was dropped, after asking for `asked`. */
async function dropSignIn(page, client, problems, asked, url) {
  signedOutReads(problems, client);
  const sent = { posts: 0 };
  await page.goto(asked);
  await expect(signedOut(page)).toBeVisible();
  await page.route("**/v1/session", (route) => (++sent.posts === 1 ? disconnect(route, problems) : route.continue()));
  await page.goto(url);
  await expect(retry(page)).toBeVisible();
  return sent;
}

test("reloading a dropped sign-in opens the file once another tab has signed in", async ({ page, client, context, problems }) => {
  const drive = await client.drive({ "Plans/budget.txt": "one" });
  const asked = drive.url("Plans/budget.txt");
  await dropSignIn(page, client, problems, asked, await signInLink(client));
  await signInElsewhere(context, client);
  await page.reload();
  await expect(drivesNav(page)).toBeVisible();
  await expect(page).toHaveURL(asked);
  expect(await page.evaluate(() => sessionStorage.getItem("bonito.asked"))).toBeNull();
});

test("trying again asks who to continue as when another tab used the same link", async ({ page, client, context, problems }) => {
  expectStatus(problems, client.url + "/v1/session", 404);
  const drive = await client.drive({ "Plans/budget.txt": "one" });
  const url = await signInLink(client);
  const sent = await dropSignIn(page, client, problems, drive.url("Plans"), url);
  await signInElsewhere(context, client, url);
  await tell(page, "focus");
  await tell(page, "online");
  await page.waitForTimeout(1500);
  expect(sent.posts).toBe(1);
  await retry(page).click();
  await expect(page.getByRole("heading", { name: "This link was used or expired" })).toBeVisible();
  await expect(drivesNav(page)).toHaveCount(0);
  await expect(retry(page)).toHaveCount(0);
  await page.getByRole("button", { name: "Continue as Ana Ruiz" }).press("Enter");
  await expect(link(page, "budget.txt")).toBeVisible();
  expect(page.url()).toBe(drive.url("Plans"));
  expect(sent.posts).toBe(2);
});

test("a changed sign-in needs a fresh choice and cancellation discards the destination", async ({ page, context, viewerServer, problems }) => {
  const client = new Client(viewerServer);
  expectStatus(problems, client.url + "/v1/session", 403);
  expectStatus(problems, client.url + "/v1/session", 404);
  const asked = `${client.url}/device`;
  const url = await signInLink(client);
  const sent = await dropSignIn(page, client, problems, asked, url);
  await signInElsewhere(context, client, url);
  await retry(page).click();
  const resume = page.getByRole("button", { name: "Continue as Ana Ruiz" });
  await expect(resume).toBeVisible();
  const other = await context.newPage();
  await other.goto(viewerServer.viewer_signin);
  await other.getByRole("button", { name: "Switch to the other person" }).click();
  await expect(other.getByRole("button", { name: "You are Mei Lin" })).toBeVisible();
  await other.close();
  await resume.press("Enter");
  await expect(page.getByRole("button", { name: "Continue as Mei Lin" })).toBeVisible();
  await expect(page.getByLabel("The code its terminal shows")).toHaveCount(0);
  await expect(page).toHaveURL(client.url + "/signin");
  await page.getByRole("button", { name: "Cancel" }).press("Enter");
  await expect(page.getByRole("heading", { name: "Sign-in link closed" })).toBeVisible();
  expect(await page.evaluate(() => sessionStorage.getItem("bonito.asked"))).toBeNull();
  expect(await page.evaluate((code) => JSON.stringify([localStorage, sessionStorage, history.state]).includes(code),
    new URL(url).hash.slice(1).split(".")[0])).toBe(false);
  await page.reload();
  await expect(page.getByRole("button", { name: "You are Mei Lin" })).toBeVisible();
  await expect(page).not.toHaveURL(asked);
  await expect(link(page, "README.md")).toBeVisible();
  expect(sent.posts).toBe(2);
  // Leave the viewer's test-scoped server before its fixture shuts down.
  await page.goto("about:blank");
});

test("a signed-out browser does not resume or resend the discarded link", async ({ page, client, context, problems }) => {
  expectStatus(problems, client.url + "/v1/session", 404);
  const url = await signInLink(client);
  const sent = await dropSignIn(page, client, problems, client.url + "/device", url);
  await signInElsewhere(context, client, url);
  await retry(page).click();
  const resume = page.getByRole("button", { name: "Continue as Ana Ruiz" });
  await expect(resume).toBeVisible();
  const other = await context.newPage();
  await other.goto(client.url);
  await other.getByRole("button", { name: /^You are / }).click();
  await other.getByRole("menuitem", { name: "Sign out" }).click();
  await expect(other).toHaveURL(client.url + "/");
  await expect(signedOut(other)).toBeVisible();
  await other.close();
  await resume.click();
  await expect(page.getByRole("alert")).toHaveText("You are signed out. Open a new sign-in link.");
  await expect(resume).toHaveCount(0);
  await expect(retry(page)).toHaveCount(0);
  expect(sent.posts).toBe(2);
});
