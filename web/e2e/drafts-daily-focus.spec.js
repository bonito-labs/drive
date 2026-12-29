import { Drive, expect, test, toast } from "./helpers.js";

test.use({ seed: "empty" });

const review = (page) => page.getByRole("region", { name: "Review of Trip" });
const button = (page, name) => page.getByRole("button", { name, exact: true });
const toggle = (page, name) => page.getByRole("region", { name, exact: true }).locator(".change-toggle");

async function trip(client, files = {}) {
  const drive = await client.drive(files);
  const { id } = await client.send("POST", `${drive.base}/drafts`, { name: "Trip" });
  return { drive, work: new Drive(client, id, "Trip") };
}

for (const [side, lands] of [["draft", "Changed b.txt"], ["drive", "New c.txt"]]) {
  test(`using the ${side}'s version by keyboard keeps the place in the list`, async ({ page, client, signIn }) => {
    const { drive, work } = await trip(client, { "b.txt": "first\n" });
    for (const name of ["a.txt", "b.txt", "c.txt"]) await work.write(name, `draft ${name}\n`);
    await drive.write("b.txt", "drive\n");
    await signIn();
    await page.goto(drive.url(work.id, "drafts"));
    await button(page, `Use the ${side}'s`).press("Enter");
    await expect(button(page, `Use the ${side}'s`)).toHaveCount(0);
    await expect(toggle(page, lands)).toBeFocused();
  });
}

test("showing a newer version by keyboard stays in the review", async ({ page, client, signIn }) => {
  const { drive, work } = await trip(client);
  await work.write("a.txt", "one\n");
  await signIn();
  await page.goto(drive.url(work.id, "drafts"));
  await expect(page.locator(".line.add")).toContainText("one");
  await work.write("a.txt", "two\n");
  await button(page, "Show the new one").press("Enter");
  await expect(page.locator(".line.add")).toContainText("two");
  await expect(review(page)).toBeFocused();
});

test("accepting some by keyboard, and trying again after a failure, keeps the button in focus", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 400 .*\/accept$/);
  const { drive, work } = await trip(client);
  await work.write("a.txt", "a\n");
  await work.write("b.txt", "b\n");
  await signIn();
  await page.goto(drive.url("", "needs"));
  await page.getByRole("checkbox", { name: "Choose b.txt" }).uncheck();
  await page.route("**/accept", (route) => route.fulfill({ status: 400, json: { error: { code: "invalid", message: "Not now" } } }), { times: 1 });
  await button(page, "Accept 1").press("Enter");
  await expect(page.locator(".toast")).toBeVisible();
  await expect(button(page, "Accept 1")).toBeEnabled();
  await expect(button(page, "Accept 1")).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(toast(page, "1 change accepted.")).toBeVisible();
  await expect(review(page).locator(":focus")).toHaveCount(1);
  expect(await drive.paths()).toEqual(["a.txt"]);
});

test("clearing the filter by keyboard returns to the filter", async ({ page, client, signIn }) => {
  const { drive, work } = await trip(client);
  await work.write("a.txt", "a\n");
  await work.write("b.txt", "b\n");
  await signIn();
  await page.goto(drive.url(work.id, "drafts"));
  await button(page, "Review tools").click();
  const filter = page.getByRole("searchbox", { name: "Filter by path" });
  await filter.fill("b.txt");
  await button(page, "Clear filter").press("Enter");
  await expect(page.locator(".change")).toHaveCount(2);
  await expect(filter).toBeFocused();
});

test("focus the reader moved elsewhere is left there", async ({ page, client, signIn }) => {
  const { drive, work } = await trip(client, { "b.txt": "first\n" });
  await work.write("a.txt", "a\n");
  await work.write("b.txt", "draft\n");
  await drive.write("b.txt", "drive\n");
  await signIn();
  await page.goto(drive.url(work.id, "drafts"));
  const { promise, resolve } = Promise.withResolvers();
  await page.route(`**${work.base}/commits`, async (route) => { await promise; await route.continue(); });
  await button(page, "Use the draft's").press("Enter");
  await toggle(page, "New a.txt").focus();
  resolve();
  await expect(button(page, "Use the draft's")).toHaveCount(0);
  await expect(toggle(page, "New a.txt")).toBeFocused();
});
