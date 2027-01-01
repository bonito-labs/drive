import { Client, Drive, expect, link, test, toast } from "./helpers.js";

test.use({ seed: "empty" });

const ask = (page) => page.getByRole("button", { name: "Ask for review" });
const needs = (page) => page.getByRole("link", { name: /^Needs you/ });
const requested = (page) => page.getByRole("gridcell", { name: "Review requested", exact: true });
const drafts = (page) => page.getByRole("grid", { name: "Needs you" }).getByRole("row").filter({ has: page.locator(".name") });
const review = (page, name) => page.getByRole("region", { name: `Review of ${name}` });

async function draft(drive, name, by = drive.client) {
  const { id } = await by.send("POST", `${drive.base}/drafts`, { name });
  const work = new Drive(by, id, name);
  await work.write(`${name}.txt`, name);
  return work;
}

async function join(context, drive, role, name, problems) {
  const { url } = await drive.client.send("POST", `${drive.base}/invites`, { role });
  const other = await context.newPage();
  other.on("pageerror", (error) => problems.seen.push(error.message));
  await other.goto(url);
  await other.getByLabel("Your name").fill(name);
  await other.getByRole("button", { name: "Join", exact: true }).click();
  await expect(link(other, "notes.txt")).toBeVisible();
  return other;
}

test("a request reaches another editor once without changing the draft they are reading", async ({ page, browser, client, signIn, problems }) => {
  const drive = await client.drive({ "notes.txt": "notes" });
  const brief = await draft(drive, "Brief");
  await brief.write("extra.txt", "extra");
  await draft(drive, "Later");
  await signIn();
  await page.goto(drive.url(brief.id, "drafts"));
  await expect(ask(page)).toBeVisible();
  const context = await browser.newContext();
  try {
    const editor = await join(context, drive, "editor", "Sam Ode", problems);
    await needs(editor).click();
    await expect(review(editor, "Later")).toBeVisible();
    await expect(ask(editor)).toHaveCount(0);
    await expect(requested(editor)).toHaveCount(0);
    let sends = 0;
    page.on("request", (r) => { if (r.url().endsWith("/ask")) sends++; });
    await ask(page).dblclick();
    await expect(review(page, "Brief")).toContainText("You asked for a review");
    expect(sends).toBe(1);
    await expect(requested(page)).toHaveCount(0);
    await expect(requested(editor)).toBeVisible();
    await expect(needs(editor).getByLabel("2 waiting")).toBeVisible();
    await expect(drafts(editor)).toHaveText([/^Brief/, /^Later/]);
    await expect(review(editor, "Later")).toBeVisible();
    await drafts(editor).first().click();
    await expect(review(editor, "Brief")).toContainText("Ana Ruiz asked for a review");
    await expect(ask(editor)).toHaveCount(0);
    expect(await drive.paths()).toEqual(["notes.txt"]);
    await editor.getByRole("checkbox", { name: "Choose extra.txt" }).uncheck();
    await editor.getByRole("button", { name: "Accept 1" }).click();
    await expect(requested(editor)).toHaveCount(0);
    await expect(needs(editor).getByLabel("2 waiting")).toBeVisible();
    await expect(page.getByRole("button", { name: "Show the new one" })).toBeVisible();
    await page.getByRole("button", { name: "Show the new one" }).click();
    await ask(page).click();
    await expect(requested(editor)).toBeVisible();
    // The new request belongs to the remaining change, not to the old comparison.
    await expect(review(editor, "Brief")).not.toContainText("asked for a review");
    await editor.getByRole("button", { name: "Show the new one" }).click();
    await expect(review(editor, "Brief")).toContainText("Ana Ruiz asked for a review");
    const remaining = editor.getByRole("checkbox", { name: "Choose extra.txt" });
    await expect(remaining).not.toBeChecked();
    await remaining.check();
    await editor.getByRole("button", { name: "Accept change", exact: true }).click();
    await expect(needs(editor).getByLabel("1 waiting")).toBeVisible();
    await expect(requested(editor)).toHaveCount(0);
    await expect(needs(page).getByLabel("1 waiting")).toBeVisible();
    await expect(page.getByText(/asked for a review/)).toHaveCount(0);
    expect(await drive.read("Brief.txt")).toBe("Brief");
    expect(await drive.read("extra.txt")).toBe("extra");
  } finally {
    await context.close();
  }
});

test("a solo author needs another writer and a delayed request never applies to newer work", async ({ page, browser, client, signIn, problems }) => {
  problems.allow(/status of (400|409) .*\/ask$/);
  const drive = await client.drive({ "notes.txt": "notes" });
  const work = await draft(drive, "Plans");
  await signIn();
  await page.goto(drive.url(work.id, "drafts"));
  await ask(page).click();
  await expect(toast(page, "Invite another editor or owner")).toBeVisible();
  await expect(review(page, "Plans")).not.toContainText("asked for a review");
  const context = await browser.newContext();
  try {
    const editor = await join(context, drive, "editor", "Rae Cole", problems);
    await editor.goto(drive.url(work.id, "drafts"));
    await expect(review(editor, "Plans")).toBeVisible();
    await page.route("**/ask", async (route) => {
      await work.write("Plans.txt", "Revised");
      await route.continue();
    }, { times: 1 });
    await ask(page).click();
    await page.getByRole("button", { name: "Show the new one" }).click();
    await expect(page.locator(".line.add")).toContainText("Revised");
    await expect(requested(editor)).toHaveCount(0);
    expect((await client.send("GET", `${work.base}/review`)).asked).toBeUndefined();
    await ask(page).click();
    await expect(requested(editor)).toBeVisible();
    await expect(review(page, "Plans")).toContainText("You asked for a review");
  } finally {
    await context.close();
  }
});

test("an agent can ask its owner without exposing the request to a viewer", async ({ page, browser, client, signIn, problems }) => {
  const drive = await client.drive({ "notes.txt": "notes" });
  const { secret } = await client.send("POST", "/v1/tokens", { label: "Proofreader", kind: "agent", grants: [{ drive: drive.id, write: true }] });
  const bot = new Client({ url: client.url, token: secret });
  await page.setViewportSize({ width: 640, height: 740 });
  await signIn();
  await page.goto(drive.url());
  await expect(link(page, "notes.txt")).toBeVisible();
  const reads = [];
  page.on("request", (r) => { if (r.url().endsWith("/review")) reads.push(r.url()); });
  const work = await draft(drive, "Edits", bot);
  for (const name of ["One", "Two", "Three"]) await draft(drive, name);
  const request = async () => {
    const { seq, round } = await bot.send("GET", `${work.base}/review`);
    await bot.send("POST", `${work.base}/ask`, { seq, round });
  };
  await request();
  await expect(needs(page).getByLabel("4 waiting")).toBeVisible();
  await needs(page).click();
  await expect(requested(page)).toBeVisible();
  await expect(drafts(page).first()).toContainText("Edits");
  await expect(review(page, "Edits")).toContainText("Proofreader asked for a review");
  expect(reads).toEqual([client.url + work.base + "/review"]);
  await expect(ask(page)).toHaveCount(0);
  expect(await page.locator("main").evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  const context = await browser.newContext();
  try {
    const viewer = await join(context, drive, "viewer", "Vic Jones", problems);
    await expect(needs(viewer)).toHaveCount(0);
    await viewer.getByRole("link", { name: "Review inbox" }).click();
    await expect(viewer.locator("main [role=status]")).toContainText("Read only");
    await expect(viewer.getByRole("heading", { name: "Review requested" })).toHaveCount(0);
    await expect(viewer.getByText(/asked for a review/)).toHaveCount(0);
    await viewer.goto(drive.url(work.id, "drafts"));
    await expect(viewer.locator(".line.add")).toContainText("Edits");
    await expect(requested(viewer)).toHaveCount(0);
    await expect(review(viewer, "Edits")).not.toContainText("asked for a review");
    await expect(ask(viewer)).toHaveCount(0);
  } finally {
    await context.close();
  }
  await work.write("Edits.txt", "Reworked");
  await page.getByRole("button", { name: "Show the new one" }).click();
  await expect(review(page, "Edits")).not.toContainText("asked for a review");
  await request();
  await expect(review(page, "Edits")).toContainText("Proofreader asked for a review");
  await page.getByRole("button", { name: "Discard", exact: true }).click();
  await expect(page.getByRole("gridcell", { name: "Discarded drafts" })).toBeVisible();
  await expect(requested(page)).toHaveCount(0);
  await drafts(page).filter({ hasText: "Edits" }).click();
  await page.getByRole("button", { name: "Bring back Edits" }).click();
  await expect(page.locator(".line.add")).toContainText("Reworked");
  await expect(review(page, "Edits")).not.toContainText("asked for a review");
  expect(await drive.paths()).toEqual(["notes.txt"]);
});
