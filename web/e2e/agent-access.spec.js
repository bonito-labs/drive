import { expect, test } from "./helpers.js";

test("grant editing for a folder and return to the agent on a phone", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Launch/Notes/": "" });
  const ticket = "ABCDEFGHIJKLMNOPQRSTUVW234";
  const callback = "https://notebook.example.invalid/complete/" + "a".repeat(80);
  const target = callback + "?code=approved&state=back";
  const decisions = [];
  await signIn();
  await page.setViewportSize({ width: 320, height: 640 });
  await page.route(client.url + "/oauth/request?ticket=" + ticket, (route) => route.fulfill({
    json: { client: "Notebook", redirect_uri: callback, write: true, expires: new Date(Date.now() + 300_000).toISOString() },
  }));
  await page.route(client.url + "/oauth/decision", (route) => {
    expect(route.request().method()).toBe("POST");
    expect(route.request().headers()["bonito-console"]).toBe("1");
    decisions.push(route.request().postDataJSON());
    return route.fulfill({ json: { url: target } });
  });
  await page.route(target, (route) => route.fulfill({ contentType: "text/plain", body: "Returned" }));

  await page.goto(client.url + "/agent-access#" + ticket);
  await expect(page.getByText(callback, { exact: true })).toBeVisible();
  await page.getByRole("combobox", { name: "Drive" }).selectOption(drive.id);
  await page.getByLabel("Folder (optional)").fill("Launch/Notes");
  await expect(page.getByText(/read existing and future files/)).toContainText("Launch/Notes and its subfolders");
  await page.getByRole("combobox", { name: "Access" }).selectOption("write");
  await expect(page.getByText(/read, change and delete/)).toContainText("24 hours");
  expect(await page.locator(".door").evaluate((node) => node.scrollWidth <= node.clientWidth)).toBe(true);
  expect(decisions).toEqual([]);
  await page.getByRole("button", { name: "Allow editing" }).click();
  await expect(page).toHaveURL(target);
  expect(decisions).toEqual([{ ticket, allow: true, drive: drive.id, folder: "Launch/Notes", write: true }]);
  await page.goBack();
  await expect(page).toHaveURL(client.url + "/agent-access");
  expect(decisions).toHaveLength(1);
});
