import { Drive, expect, test } from "./helpers.js";
import { disconnect, expectStatus } from "./offline.js";

test.use({ seed: "empty" });

const button = (page, name) => page.getByRole("button", { name, exact: true });
const change = (page, name) => page.getByRole("region", { name, exact: true });

async function travel({ page, client, signIn, problems }, files, { offline }) {
  const drive = await client.drive();
  const { id } = await client.send("POST", `${drive.base}/drafts`, { name: "Travel" });
  const work = new Drive(client, id, "Travel");
  for (const file of files) await work.write(file, "first\n");
  await signIn();
  for (const source of offline ? [drive, work] : []) {
    await page.route(`${client.url}${source.base}/{events,changes}?after=*`, (route) => disconnect(route, problems));
  }
  return { drive, work };
}

test("a preview that failed while the draft was discarded opens in the reopened draft", async ({ page, client, signIn, problems }) => {
  const { drive, work } = await travel({ page, client, signIn, problems }, ["a.txt"], { offline: true });
  const reads = [];
  page.on("response", (response) => {
    if (response.url().startsWith(`${client.url}${work.base}/blocks/`)) reads.push(response.status());
  });
  await page.route(`${client.url}${work.base}/blocks/*`, async (route) => {
    await expect(page.getByRole("row").filter({ hasText: "Travel" })).toBeVisible();
    expectStatus(problems, route.request().url(), 404);
    await client.send("POST", `${work.base}/drop`);
    const response = await route.fetch();
    expect(response.status()).toBe(404);
    await client.send("POST", `${work.base}/reopen`);
    await route.fulfill({ response });
  }, { times: 1 });
  await page.goto(drive.url(work.id, "drafts"));
  await expect(change(page, "New a.txt")).toContainText("There is no such draft.");

  expectStatus(problems, client.url + work.base + "/accept", 409);
  const stale = page.waitForResponse(client.url + work.base + "/accept");
  await button(page, "Accept change").click();
  expect((await stale).status()).toBe(409);
  await button(page, "Show the new one").click();
  await expect(change(page, "New a.txt").locator(".line.add")).toContainText("first");
  expect(reads).toEqual([404, 200]);
  await expect(button(page, "Try again")).toHaveCount(0);
  await expect(page.getByText("0 of 1 chosen")).toBeVisible();
  await expect(button(page, "Accept 0")).toBeDisabled();
  expect(await drive.paths()).toEqual([]);
});

test("a newer review of the same opening reads only the file that changed", async ({ page, client, signIn, problems }) => {
  const { drive, work } = await travel({ page, client, signIn, problems }, ["a.txt", "b.txt"], { offline: false });
  await page.goto(drive.url(work.id, "drafts"));
  for (const file of ["a.txt", "b.txt"]) await expect(change(page, `New ${file}`).locator(".line.add")).toContainText("first");
  const read = [];
  page.on("request", (request) => { if (request.url().includes(`${work.base}/blocks/`)) read.push(request.url()); });
  await work.write("b.txt", "second\n");
  await button(page, "Show the new one").click();
  await expect(change(page, "New b.txt").locator(".line.add")).toContainText("second");
  await expect(change(page, "New a.txt").locator(".line.add")).toContainText("first");
  expect(read).toHaveLength(1);
});
