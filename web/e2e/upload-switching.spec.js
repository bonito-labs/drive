import { drivesNav, expect, link, test } from "./helpers.js";

const panel = (page) => page.getByRole("region", { name: "Uploads" });
const report = (page) => panel(page).getByRole("group", { name: "report.txt" });

async function upload(page, text) {
  await page.getByRole("button", { name: "New", exact: true }).click();
  const [chooser] = await Promise.all([page.waitForEvent("filechooser"), page.getByRole("menuitem", { name: "Upload files…" }).click()]);
  await chooser.setFiles({ name: "report.txt", mimeType: "text/plain", buffer: Buffer.from(text) });
}

async function switchTo(page, drive, marker) {
  const nav = drivesNav(page);
  const picker = nav.getByRole("button", { name: "Switch drive…" });
  if (await picker.isVisible()) {
    await picker.click();
    const dialog = page.getByRole("dialog", { name: "My drives" });
    await dialog.getByRole("searchbox", { name: "Filter drives" }).fill(drive.name);
    await dialog.getByRole("link").filter({ hasText: drive.name }).click();
  } else {
    await nav.getByRole("link", { name: drive.name, exact: true }).click();
  }
  if (marker) await expect(link(page, marker)).toBeVisible();
  else await expect(page).toHaveURL(drive.url());
}

const preventsUnload = (page) => page.evaluate(() => {
  const event = new Event("beforeunload", { cancelable: true });
  window.dispatchEvent(event);
  return event.defaultPrevented;
});

let home, away;
test.beforeEach(async ({ page, client, signIn }) => {
  home = await client.drive({ "home.txt": "home" });
  away = await client.drive({ "away.txt": "away" });
  await signIn();
  await page.goto(home.url());
  await expect(link(page, "home.txt")).toBeVisible();
});

async function duringUpload(page, check) {
  const missing = `**${home.base}/blocks/missing`;
  const { promise, resolve } = Promise.withResolvers();
  await page.route(missing, async (route) => {
    await promise;
    await route.continue();
  });
  const batch = report(page);
  try {
    await Promise.all([page.waitForRequest(missing), upload(page, "x".repeat(100_000))]);
    await expect(batch.getByRole("progressbar")).toBeVisible();
    await check(batch);
  } finally {
    resolve();
  }
}

test("an upload in progress can be stopped after switching drives and back", async ({ page }) => {
  await duringUpload(page, async (batch) => {
    await switchTo(page, away, "away.txt");
    await expect(panel(page)).toBeHidden();
    expect.soft(await preventsUnload(page), "the upload still protects the tab in the other drive").toBe(true);
    await switchTo(page, home, "home.txt");
    await expect(batch.getByRole("progressbar")).toBeVisible();
    await batch.getByRole("button", { name: "Stop" }).click();
    await expect(batch).toContainText("Stopped");
    await expect(batch.getByRole("button", { name: "Continue" })).toBeVisible();
    await expect.poll(() => preventsUnload(page)).toBe(false);
  });
  expect(await home.paths()).toEqual(["home.txt"]);
  expect(await away.paths()).toEqual(["away.txt"]);
});

test("a failed upload retries the original file only in its own drive", async ({ page, problems }) => {
  problems.allow(/status of 507/);
  const message = "The server is out of space.";
  await page.route(`**${home.base}/commits`, (route) => route.fulfill({
    status: 507, json: { error: { code: "full", message } },
  }), { times: 1 });
  const text = "Original field notes\nApril — May\n";
  await upload(page, text);
  const batch = report(page);
  await expect(batch).toContainText(message);
  await switchTo(page, away, "away.txt");
  await expect(panel(page)).toBeHidden();
  await switchTo(page, home, "home.txt");
  await expect(batch).toContainText(message);
  expect(await home.paths()).toEqual(["home.txt"]);
  await batch.getByRole("button", { name: "Try again" }).click();
  await expect(batch).toContainText("Done");
  await expect(link(page, "report.txt")).toBeVisible();
  expect(await home.read("report.txt")).toBe(text);
  expect(await away.paths()).toEqual(["away.txt"]);
});

test("a duplicate name waits for the original drive and identifies it before Keep both", async ({ page }) => {
  await home.write("report.txt", "home original");
  await away.write("report.txt", "away original");
  await expect(link(page, "report.txt")).toBeVisible();

  const entries = `**${home.base}/entries`;
  const { promise, resolve } = Promise.withResolvers();
  await page.route(entries, async (route) => {
    await promise;
    await route.continue();
  }, { times: 1 });
  const [scan] = await Promise.all([page.waitForRequest(entries), upload(page, "new report")]);
  try {
    await switchTo(page, away, "away.txt");
    await expect(link(page, "report.txt")).toBeVisible();
  } finally {
    resolve();
  }
  await (await scan.response()).finished();
  // Let the completed scan render its decision before checking the other drive.
  await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));
  const dialog = page.getByRole("dialog");
  await expect(dialog).toHaveCount(0);
  expect(await away.read("report.txt")).toBe("away original");
  expect(await home.read("report.txt")).toBe("home original");

  await switchTo(page, home);
  await expect(dialog).toContainText(home.name);
  await expect(dialog).toContainText("report.txt");
  await page.goBack();
  await expect(link(page, "away.txt")).toBeVisible();
  await expect(dialog).toHaveCount(0);
  await page.goForward();
  await expect(dialog).toContainText(home.name);
  await dialog.getByRole("button", { name: "Keep both" }).click();
  await expect(panel(page)).toContainText("Done");
  expect(await home.read("report.txt")).toBe("home original");
  expect(await home.read("report 2.txt")).toBe("new report");
  expect(await away.read("report.txt")).toBe("away original");
  expect(await away.paths()).toEqual(["away.txt", "report.txt"]);
});

async function signOut(page) {
  await page.getByRole("button", { name: /^You are / }).click();
  await page.getByRole("menuitem", { name: "Sign out", exact: true }).click();
}

test("only a successful sign out cancels an upload, before leaving the page", async ({ page, problems, client }) => {
  problems.allow(/status of 401 .*\/v1\/(me|drives)$/, /status of 503 .*\/v1\/session$/);
  await duringUpload(page, async (batch) => {
    await page.route("**/v1/session", (route) => route.fulfill({ status: 503 }), { times: 1 });
    await signOut(page);
    await expect(page.getByText(/server is busy/i)).toBeVisible();
    await expect(batch.getByRole("button", { name: "Stop" })).toBeVisible();
    expect(await preventsUnload(page)).toBe(true);

    let prompts = 0, redirects = 0;
    page.on("dialog", (dialog) => { prompts++; return dialog.accept(); });
    page.on("request", (request) => { if (request.isNavigationRequest()) redirects++; });
    await signOut(page);
    await expect(page).toHaveURL(client.url + "/");
    await expect(page.getByRole("heading", { name: "Sign in to Bonito Drive" })).toBeVisible();
    expect(prompts).toBe(0);
    expect(redirects).toBe(1);
  });
  expect(await home.paths()).toEqual(["home.txt"]);
});

test("signing in as someone else in a second tab clears uploads even on a shared drive", async ({ page, context, client, problems }) => {
  problems.allow(/status of 401 .*\/v1\/(me|drives)$/, /status of 403 .*\/v1\/session$/);
  const { url: invite } = await client.send("POST", `${home.base}/invites`, { role: "editor" });
  const account = page.getByRole("button", { name: /^You are / });
  const owner = await account.textContent();
  await signOut(page);
  await expect(page).toHaveURL(client.url + "/");
  await page.goto(invite);
  const guest = `Guest ${home.name}`;
  await page.getByLabel("Your name").fill(guest);
  await page.getByRole("button", { name: "Join", exact: true }).click();
  await expect(link(page, "home.txt")).toBeVisible();
  await expect(account).toHaveText(guest);

  await duringUpload(page, async () => {
    const other = await context.newPage();
    const { url } = await client.send("POST", "/v1/session/links", {});
    await other.goto(url);
    await other.getByRole("button", { name: "Switch to the other person" }).click();
    await expect(drivesNav(other)).toBeVisible();
    await page.bringToFront();
    await expect(account).toHaveText(owner);
    await expect(link(page, "home.txt")).toBeVisible();
    await expect(panel(page)).toBeHidden();
    expect(await preventsUnload(page)).toBe(false);
  });
  expect(await home.paths()).toEqual(["home.txt"]);
});
