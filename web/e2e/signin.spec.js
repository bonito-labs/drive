import { dialog, drivesNav, expect, forgive, test } from "./helpers.js";

test("a sign-in link works once, survives a reload, and sign out ends it", async ({ page, browser, client, server, problems }) => {
  problems.allow(/status of 40[14]/);
  const { url } = await client.send("POST", "/v1/session/links", {});
  await page.goto(url);
  await expect(drivesNav(page)).toBeVisible();
  expect(page.url()).not.toContain("#");

  const other = await browser.newContext();
  const second = await other.newPage();
  await second.goto(url);
  await expect(second.getByText(/used or has expired/).first()).toBeVisible();
  await expect(drivesNav(second)).toHaveCount(0);
  await other.close();

  await page.reload();
  await expect(drivesNav(page)).toBeVisible();

  await page.getByRole("button", { name: /^You are/ }).click();
  await page.getByRole("menuitem", { name: "Sign out" }).click();
  await expect(drivesNav(page)).toHaveCount(0);
  await expect(page).toHaveURL(server.url + "/");
  await page.goto(server.url);
  await expect(drivesNav(page)).toHaveCount(0);
  await expect(dialog(page)).toHaveCount(0);
});

test("a viewer can look but not change", async ({ page, viewerServer, problems }) => {
  await page.goto(viewerServer.viewer_signin);
  await expect(page.getByTitle("You can look, but not change anything here.")).toHaveText("Read only");
  await expect(page.getByRole("button", { name: "New", exact: true })).toHaveCount(0);
  forgive(problems);
});
