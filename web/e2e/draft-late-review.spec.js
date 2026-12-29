import { Client, Drive, expect, forgive, test } from "./helpers.js";
import { expectStatus } from "./offline.js";

test.use({ seed: "empty" });

const button = (page, name) => page.getByRole("button", { name, exact: true });

for (const status of [200, 404]) {
  test(`a viewer's late ${status} cannot hide a newer draft edit`, async ({ page, viewerServer, problems }) => {
    const client = new Client(viewerServer);
    const { drives: [first] } = await client.send("GET", "/v1/drives");
    const drive = new Drive(client, first.id, first.name);
    await drive.write("plan.txt", "Rome\n");
    const { id } = await client.send("POST", drive.base + "/drafts", { name: "Trip" });
    const work = new Drive(client, id, "Trip");
    await work.write("plan.txt", "Milan\n");
    await page.goto(viewerServer.viewer_signin);
    await expect(page.locator(".app > main")).toBeVisible();
    forgive(problems);
    await page.goto(drive.url(id, "drafts"));
    const added = page.locator(".line.add");
    await expect(added).toContainText("Milan");
    await drive.write("plan.txt", "Venice\n");

    // A parent edit makes the viewer reread on click. A draft edit then triggers a live check.
    const url = client.url + work.base + "/review";
    const held = Promise.withResolvers();
    await page.route(url, (route) => held.resolve(route), { times: 1 });
    const show = button(page, "Show the new one");
    await show.click();
    const route = await held.promise;
    const response = await route.fetch();
    const check = page.waitForResponse(url);
    await work.write("plan.txt", "Florence\n");
    await (await check).finished();
    const late = page.waitForResponse(url);
    if (status === 404) {
      expectStatus(problems, url, 404);
      await route.fulfill({ status, json: { error: { code: "not_found", message: "Draft missing" } } });
    } else await route.fulfill({ response });
    await (await late).finished();
    await expect(show).toBeVisible();
    await show.click({ timeout: 5000 });
    await expect(added).toContainText("Florence");
    await expect(show).toHaveCount(0);
  });
}

test("a failed refresh can be retried after the next decision finishes", async ({ page, client, signIn, problems }) => {
  const drive = await client.drive({ "a.txt": "Rome\n", "b.txt": "Rome\n" });
  const { id } = await client.send("POST", drive.base + "/drafts", { name: "Trip" });
  const work = new Drive(client, id, "Trip");
  for (const file of ["a.txt", "b.txt"]) {
    await work.write(file, "Milan\n");
    await drive.write(file, "Venice\n");
  }
  await client.send("POST", work.base + "/update");
  await signIn();
  await page.goto(drive.url(id, "drafts"));
  const update = client.url + work.base + "/update";
  const use = button(page, "Use the draft's");
  const retry = button(page, "Try again");
  const failure = { status: 500, json: { error: { code: "internal", message: "Refresh failed" } } };
  expectStatus(problems, update, 500);
  await page.route(update, (route) => route.fulfill(failure), { times: 1 });
  await use.first().click();
  await expect(retry).toBeEnabled();

  // Opening the old retry during another decision could erase that decision's review.
  const held = Promise.withResolvers();
  await page.route(update, (route) => held.resolve(route), { times: 1 });
  await use.last().click();
  const route = await held.promise;
  await expect(retry).toBeDisabled();
  await work.write("a.txt", "Florence\n");
  await route.fulfill(failure);
  await retry.click();
  await expect(use).toHaveCount(0);
  await expect(page.getByRole("region", { name: "Changed a.txt" }).locator(".line.add")).toContainText("Florence");
  expect(await drive.read("a.txt")).toBe("Venice\n");
});
