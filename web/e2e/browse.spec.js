import { expect, link, row, test } from "./helpers.js";

test("folders, breadcrumbs, back and deep links", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "a/b/c.txt": "deep down" });
  await signIn();
  await page.goto(drive.url());
  await link(page, "a").dblclick();
  await link(page, "b").dblclick();
  await expect(link(page, "c.txt")).toHaveAttribute("href", new RegExp(`/files/${drive.id}/a/b/c.txt$`));
  const crumbs = page.getByRole("navigation", { name: "Location" });
  await crumbs.getByRole("link", { name: "a", exact: true }).click();
  await expect(link(page, "b")).toBeVisible();
  await page.goBack();
  await expect(link(page, "c.txt")).toBeVisible();
  await crumbs.getByRole("link", { name: drive.name }).click();
  await expect(link(page, "a")).toBeVisible();

  await page.goto(drive.url("a/b/c.txt"));
  await expect(page.getByText("deep down")).toBeVisible();
  await expect(page).toHaveTitle("c.txt - Bonito Drive");
});

test("a modified click on a link is left to the browser", async ({ page, context, client, signIn }) => {
  const drive = await client.drive({ "a/x.txt": "x" });
  await signIn();
  await page.goto(drive.url());
  // In the list a modified click selects; the folder's entries beside it are ordinary links.
  await link(page, "a").click();
  const beside = page.getByRole("main").getByRole("listitem").getByRole("link", { name: "x.txt" });
  const [opened] = await Promise.all([context.waitForEvent("page"), beside.click({ modifiers: [process.platform === "darwin" ? "Meta" : "Control"] })]);
  await expect(opened.locator(".code")).toHaveText("x\n");
  expect(page.url()).toBe(drive.url());
  await opened.close();
});

test("a folder that does not exist says so", async ({ page, client, signIn, problems }) => {
  problems.allow(/status of 404/);
  const drive = await client.drive();
  await signIn();
  await page.goto(drive.url("no/such folder"));
  await expect(page.getByRole("heading", { name: "There is nothing here" })).toBeVisible();
  await expect(page.locator(".empty-icon")).toBeVisible();
  await page.getByRole("link", { name: "Go to the folder" }).click();
  await expect(page).toHaveURL(drive.url("no"));
});

test("every odd name opens and shows its own content", async ({ page, client, server, signIn }) => {
  await signIn();
  const list = await client.send("GET", "/v1/drives/Field%20notes/entries?folder=Odd%20names");
  const { id } = await client.send("GET", "/v1/drives/Field%20notes");
  expect(list.entries.length).toBe(9);
  await page.goto(`${server.url}/files/${id}/Odd%20names`);
  for (const entry of list.entries) {
    // The row, not the name: a long name is cut off by the next column.
    await page.getByRole("grid").getByRole("row").filter({ hasText: entry.name }).first().dblclick();
    await expect(page.locator(".prose h1, .code .src").first()).toContainText(entry.name);
    await expect(page).toHaveTitle(`${entry.name} - Bonito Drive`);
    await page.reload();
    await expect(page.locator(".prose h1, .code .src").first()).toContainText(entry.name);
    await page.goBack();
    await expect(row(page, entry.name)).toBeVisible();
  }
});
