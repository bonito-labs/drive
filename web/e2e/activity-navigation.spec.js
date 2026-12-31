import { Client, expect, test } from "./helpers.js";

const filter = (page) => page.getByRole("searchbox", { name: /^Filter by path/ });
const who = (page) => page.getByRole("combobox", { name: "Show changes by" });
const feed = (page) => page.getByRole("grid", { name: "Activity" });
const clear = (page) => page.getByRole("button", { name: "Clear filters" });

async function project({ page, client, signIn }, width) {
  const drive = await client.drive({ "Plan/budget.txt": "my budget" });
  const { secret } = await client.send("POST", "/v1/tokens", { label: "Proof reader", kind: "agent", grants: [{ drive: drive.id, write: true }] });
  const agent = new Client({ url: client.url, token: secret });
  await agent.send("PUT", drive.base + "/files/Plan/cover.txt?base=0", "marked", { "Bonito-Session": "proof-1" });
  await page.setViewportSize({ width, height: 640 });
  await signIn();
  await page.goto(drive.url("", "activity"));
  await who(page).selectOption({ label: "Proof reader (for you)" });
  await expect(feed(page)).toContainText("cover.txt");
  return drive;
}

for (const width of [640, 900, 1152]) {
  test(`one action clears both Activity filters at ${width}px`, async ({ page, client, signIn }) => {
    const drive = await project({ page, client, signIn }, width);
    const before = await filter(page).boundingBox();
    await filter(page).fill("budget");
    await expect(page.getByRole("heading", { name: "No matching changes" })).toBeVisible();
    await expect(page.getByRole("separator", { name: "Width of the list" })).toHaveCount(0);
    await expect(clear(page)).toBeInViewport({ ratio: 1 });
    const after = await filter(page).boundingBox();
    expect(Math.abs(after.x - before.x)).toBeLessThan(1);
    expect(Math.abs(after.width - before.width)).toBeLessThan(1);
    await clear(page).click();
    await expect(filter(page)).toBeFocused();
    await expect(filter(page)).toHaveValue("");
    await expect(who(page)).toHaveValue("");
    await expect(feed(page)).toContainText("budget.txt");
    await expect(feed(page)).toContainText("cover.txt");
    await expect(page).toHaveURL(drive.url("", "activity"));
    await page.reload();
    await expect(who(page)).toHaveValue("");
  });
}

test("returning from the sidebar and reloading preserve who and the file filter in this visit only", async ({ page, client, signIn }) => {
  const drive = await project({ page, client, signIn }, 1152);
  await filter(page).fill("Plan");
  await expect(page).toHaveURL(drive.url("", "activity") + "?filter=Plan");
  await page.getByRole("link", { name: "Trash", exact: true }).click();
  await expect(page).toHaveURL(drive.url("", "trash"));
  await page.goBack();
  await expect(who(page).locator("option:checked")).toHaveText("Proof reader (for you)");
  await expect(feed(page)).not.toContainText("budget.txt");
  await page.reload();
  await expect(who(page).locator("option:checked")).toHaveText("Proof reader (for you)");
  await expect(filter(page)).toHaveValue("Plan");
  await page.goto(drive.url("", "activity"));
  await expect(who(page)).toHaveValue("");
  await expect(feed(page)).toContainText("budget.txt");
});

test("the selected change and author survive reload, Back and Forward in a narrow window", async ({ page, client, signIn }) => {
  await project({ page, client, signIn }, 640);
  await feed(page).getByRole("row", { name: /Added cover\.txt/ }).click();
  await expect(page.locator(".bar-about")).toContainText("Proof reader");
  await page.reload();
  await expect(page.locator(".bar-about")).toContainText("Proof reader");
  await page.locator(".activity-detail").getByRole("link", { name: "cover.txt" }).click();
  await expect(page.locator(".file-body .code")).toHaveText("marked");
  await page.goBack();
  await expect(who(page).locator("option:checked")).toHaveText("Proof reader (for you)");
  await expect(feed(page)).not.toContainText("budget.txt");
  await expect(page.locator(".bar-about")).toContainText("Proof reader");
  await page.goForward();
  await expect(page.locator(".file-body .code")).toHaveText("marked");
});

test("clearing a search inside a session keeps that session, the folder and Files mode", async ({ page, client, signIn }) => {
  const drive = await project({ page, client, signIn }, 1152);
  const url = drive.url("", "activity") + "?session=proof-1&view=files&folder=Plan";
  await page.goto(url + "&filter=budget");
  await clear(page).press("Enter");
  await expect(page).toHaveURL(url);
  await expect(filter(page)).toBeFocused();
  await expect(feed(page)).toContainText("cover.txt");
  await expect(feed(page)).not.toContainText("budget.txt");
  await expect(page.getByRole("link", { name: "View full session" })).toBeVisible();
});

test("the link copied from Activity keeps the selected revision and ID when a filename is reused", async ({ page, client, signIn }) => {
  const drive = await project({ page, client, signIn }, 1152);
  const { id, rev } = await drive.stat("Plan/cover.txt");
  const link = page.locator(".activity-detail").getByRole("link", { name: "cover.txt", exact: true });
  await expect(link).toBeVisible();
  const url = await link.evaluate((el) => el.href);
  await drive.commit([{ kind: "move", id, base: rev, to: "Approved/cover.txt" }]);
  await drive.write("Plan/cover.txt", "other");
  await page.goto(url);
  await expect(page.locator(".file-body .code")).toHaveText("marked");
  await expect(page).toHaveURL((url) => url.pathname.endsWith("/Approved/cover.txt") && url.searchParams.get("v") === String(rev));
});

test("opening an earlier save leads to the matching deletion even when someone reused the name", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 404 .*\/(stat|manifest)/);
  const drive = await project({ page, client, signIn }, 1152);
  const { id, rev } = await drive.stat("Plan/cover.txt");
  const { results } = await drive.commit([{ kind: "delete", id, base: rev }]);
  await drive.write("Plan/cover.txt", "other");
  await page.locator(".activity-detail").getByRole("link", { name: "cover.txt" }).click();
  await expect(page).toHaveURL(drive.url("", "trash") + `?item=${id}&rev=${results[0].entry.rev}`);
  await expect(page.getByText("marked", { exact: true })).toBeVisible();
  await page.goBack();
  await expect(who(page).locator("option:checked")).toHaveText("Proof reader (for you)");
  expect(await drive.read("Plan/cover.txt")).toBe("other");
});

test("a delayed click on an Activity file cannot pull the reader out of another view", async ({ page, client, signIn }) => {
  const drive = await project({ page, client, signIn }, 1152);
  const { id } = await drive.stat("Plan/cover.txt");
  const budget = await drive.stat("Plan/budget.txt");
  await drive.commit([{ kind: "delete", id: budget.id, base: budget.rev }]);
  const held = Promise.withResolvers();
  await page.route("**/stat?id=" + id, (route) => held.resolve(route), { times: 1 });
  await page.locator(".activity-detail").getByRole("link", { name: "cover.txt" }).click();
  const route = await held.promise;
  await page.getByRole("link", { name: "Trash", exact: true }).click();
  await expect(page.getByRole("row").filter({ hasText: "budget.txt" })).toBeVisible();
  await route.fulfill({ json: await drive.stat("Plan/cover.txt") });
  const query = page.getByRole("searchbox", { name: "Search the trash" });
  await query.fill("stay here");
  await expect(page.getByRole("heading", { name: "Nothing in the trash matches" })).toBeVisible();
  await expect(page).toHaveURL(drive.url("", "trash"));
});

test("the day of the changes in view stays above them", async ({ page, client, signIn }) => {
  const { id } = await client.send("GET", "/v1/drives/Field%20notes");
  await page.setViewportSize({ width: 1100, height: 400 });
  await signIn();
  await page.goto(`${client.url}/activity/${id}`);
  const grid = page.getByRole("grid", { name: "Activity" });
  await expect(grid.locator(".heading").first()).toBeVisible();
  await grid.evaluate((el) => { el.scrollTop = el.querySelector(".section").offsetHeight - 60; });
  const top = (await grid.boundingBox()).y;
  await expect.poll(async () => Math.round((await grid.locator(".heading").first().boundingBox()).y - top)).toBe(-8);

  await grid.getByRole("row", { selected: true }).focus();
  await page.keyboard.press("End");
  for (let i = 0; i < 8; i++) await page.keyboard.press("ArrowUp");
  const row = await page.locator(".row:focus").boundingBox();
  expect(row.y).toBeGreaterThanOrEqual(top + 28);
});
