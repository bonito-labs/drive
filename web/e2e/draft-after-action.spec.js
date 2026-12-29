import { Drive, expect, test, toast } from "./helpers.js";
import { disconnect } from "./offline.js";

test.use({ seed: "empty" });

for (const discard of [true, false]) {
  test(`a slow list reload after ${discard ? "discard" : "accept all"} does not recheck the closed review`, async ({ page, client, signIn, problems }) => {
    await page.clock.install();
    const drive = await client.drive();
    const { id } = await client.send("POST", drive.base + "/drafts", { name: "Trip" });
    const work = new Drive(client, id, "Trip");
    await work.write("plan.txt", "Rome\n");
    await signIn();
    for (const source of [drive, work]) {
      await page.route(`${client.url}${source.base}/{events,changes}?after=*`, (route) => disconnect(route, problems));
    }
    await page.goto(drive.url(id, "drafts"));
    const plan = page.locator(".line.add");
    await expect(plan).toContainText("Rome");

    const resume = Promise.withResolvers();
    const drafts = client.url + drive.base + "/drafts";
    await page.route(drafts, async (route) => {
      await resume.promise;
      await route.continue();
    }, { times: 1 });
    const checks = [];
    page.on("request", (request) => {
      if (request.url() === client.url + work.base + "/review") checks.push(request.url());
    });
    const refreshing = page.waitForRequest(drafts);
    await page.getByRole("button", { name: discard ? "Discard" : "Accept change", exact: true }).click();
    await refreshing;
    await page.clock.runFor(1000);
    if (discard) {
      const reopened = page.waitForResponse(client.url + work.base + "/reopen");
      await toast(page, "Discarded.").getByRole("button", { name: "Undo" }).click();
      await reopened;
    }
    resume.resolve();
    if (discard) await expect(plan).toContainText("Rome");
    else await expect(plan).toHaveCount(0);
    expect(checks).toHaveLength(0);
    expect(await drive.paths()).toEqual(discard ? [] : ["plan.txt"]);
  });
}
