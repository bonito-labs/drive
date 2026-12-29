import { Drive, expect, test, toast } from "./helpers.js";
import { expectStatus } from "./offline.js";

test.use({ seed: "empty" });

test("an edit that arrives while asking for review is still offered after the reply", async ({ page, client, signIn, problems }) => {
  await page.clock.install();
  const drive = await client.drive();
  const { id } = await client.send("POST", drive.base + "/drafts", { name: "Trip" });
  const work = new Drive(client, id, "Trip");
  await work.write("plan.txt", "Rome\n");
  await signIn();
  await page.goto(drive.url(id, "drafts"));
  const added = page.locator(".line.add");
  await expect(added).toContainText("Rome");

  // A solo writer cannot ask for review. Hold that answer until the next edit has reached the tab.
  const ask = client.url + work.base + "/ask";
  expectStatus(problems, ask, 400);
  const held = Promise.withResolvers();
  await page.route(ask, (route) => held.resolve(route), { times: 1 });
  await page.getByRole("button", { name: "Ask for review" }).click();
  const route = await held.promise;
  const response = await route.fetch();
  const changes = page.waitForResponse((reply) => reply.url().startsWith(client.url + work.base + "/changes?"));
  await work.write("plan.txt", "Milan\n");
  await (await changes).finished();
  await page.clock.runFor(1000); // Run the pending check before the answer arrives.
  await route.fulfill({ response });
  await expect(toast(page, "Invite another editor or owner")).toBeVisible();

  const show = page.getByRole("button", { name: "Show the new one" });
  await expect(show).toBeVisible();
  await expect(added).toContainText("Rome");
  await show.click();
  await expect(added).toContainText("Milan");
  expect(await drive.paths()).toEqual([]);
});

test("a delayed check cannot bring back a conflict after it was resolved", async ({ page, client, signIn }) => {
  await page.clock.install();
  const drive = await client.drive({ "plan.txt": "Rome\n" });
  const { id } = await client.send("POST", drive.base + "/drafts", { name: "Trip" });
  const work = new Drive(client, id, "Trip");
  await work.write("plan.txt", "Milan\n");
  await drive.write("plan.txt", "Venice\n");
  await client.send("POST", work.base + "/update");
  await signIn();
  await page.goto(drive.url(id, "drafts"));
  const use = page.getByRole("button", { name: "Use the draft's" });
  await expect(use).toBeVisible();

  const review = client.url + work.base + "/review";
  const held = Promise.withResolvers();
  await page.route(review, (route) => held.resolve(route), { times: 1 });
  await work.write("other.txt", "new\n");
  const route = await held.promise;
  const response = await route.fetch();
  expect((await response.json()).changed.some((item) => item.conflict)).toBe(true);
  await page.clock.pauseAt(new Date(Date.now() + 10000));
  await use.press("Enter");
  await expect(use).toHaveCount(0);
  await expect(page.getByRole("checkbox", { name: "Choose other.txt" })).not.toBeChecked();
  await expect(page.getByRole("button", { name: "Accept 1" })).toBeEnabled();
  await page.getByRole("checkbox", { name: "Choose all" }).press("Space");
  await expect(page.getByRole("button", { name: "Accept all" })).toBeEnabled();
  const delivered = page.waitForResponse(review);
  await route.fulfill({ response });
  await (await delivered).finished();
  await page.clock.runFor(100);
  await expect(page.getByText("This draft changed.")).toHaveCount(0);
  await expect(use).toHaveCount(0);
  expect(await work.read("plan.txt")).toBe("Milan\n");
  expect(await drive.read("plan.txt")).toBe("Venice\n");
});
