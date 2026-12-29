import { Drive, expect, test, toast } from "./helpers.js";
import { disconnect, expectStatus } from "./offline.js";

test.use({ seed: "empty" });

const button = (page, name) => page.getByRole("button", { name, exact: true });
const change = (page, name) => page.getByRole("region", { name, exact: true });
const choose = (page, name) => page.getByRole("checkbox", { name: `Choose ${name}`, exact: true });
const failJson = (route, status = 500, message = "Refresh failed") => route.fulfill({
  status,
  contentType: "application/json",
  body: JSON.stringify({ error: { code: "internal", message } }),
});

for (const lost of [false, true]) {
  test(`delayed pre-resolve check and failed refresh${lost ? ", then a failed recovery," : ""} keep the newer review reachable`, async ({ page, client, signIn, problems }) => {
    await page.clock.install();
    const drive = await client.drive({ "plan.txt": "Rome\n" });
    const { id } = await client.send("POST", `${drive.base}/drafts`, { name: "Trip" });
    const work = new Drive(client, id, "Trip");
    await work.write("plan.txt", "Milan\n");
    await drive.write("plan.txt", "Venice\n");
    await client.send("POST", `${work.base}/update`);
    await signIn();
    await page.goto(drive.url(id, "drafts"));

    const useDraft = button(page, "Use the draft's");
    await expect(useDraft).toBeVisible();

    // Hold a real pre-decision review response triggered by a newer draft edit.
    const reviewURL = client.url + work.base + "/review";
    const updateURL = client.url + work.base + "/update";
    const heldPre = Promise.withResolvers();
    await page.route(reviewURL, (route) => heldPre.resolve(route), { times: 1 });
    await work.write("other.txt", "newer\n");
    const preRoute = await heldPre.promise;
    const preResponse = await preRoute.fetch();
    const preBody = await preResponse.json();
    expect(preBody.changed.some((item) => item.entry.path === "plan.txt" && item.conflict)).toBe(true);
    expect(preBody.changed.some((item) => item.entry.path === "other.txt")).toBe(true);

    // Stop the SSE stream so recovery cannot depend on another feed event after the failed refresh.
    await page.route(`${client.url}${work.base}/{events,changes}?after=*`, (route) => disconnect(route, problems));

    // Hold the post-resolve /update call so the delayed pre-decision response arrives while working.current is active.
    expectStatus(problems, updateURL, 500);
    const heldUpdate = Promise.withResolvers();
    await page.route(updateURL, (route) => heldUpdate.resolve(route), { times: 1 });

    await page.clock.pauseAt(new Date(Date.now() + 10_000));
    await useDraft.click();
    const updateRoute = await heldUpdate.promise;

    // Release the delayed pre-decision /review before failing the post-resolve /update.
    const deliveredPre = page.waitForResponse(reviewURL);
    await preRoute.fulfill({ response: preResponse });
    await (await deliveredPre).finished();
    await failJson(updateRoute, 500, "Refresh failed");
    await expect(toast(page, "Refresh failed")).toBeVisible();
    await page.clock.runFor(100);

    // The stale pre-decision review must never be offered before the recovery check runs.
    await expect(page.getByText("This draft changed.")).toHaveCount(0);

    const notice = page.locator(".detail-body").getByText("Refresh failed");
    await expect(notice).toBeVisible();
    if (lost) {
      expectStatus(problems, reviewURL, 500);
      await page.route(reviewURL, (route) => failJson(route), { times: 1 });
    }

    // Advance past SETTLE so poke() fetches the real post-decision review without SSE.
    const recoveryReview = page.waitForResponse(reviewURL);
    await page.clock.runFor(600);
    await (await recoveryReview).finished();
    await page.clock.resume();

    if (lost) {
      await expect(notice).toBeVisible();
      await button(page, "Try again").click();
    } else {
      await button(page, "Show the new one").click();
    }

    await expect(useDraft).toHaveCount(0);
    await expect(change(page, "New other.txt").locator(".line.add")).toContainText("newer");
    await expect(button(page, "Accept 0")).toBeDisabled();
    await expect(choose(page, "other.txt")).not.toBeChecked();
    await choose(page, "all").check();
    await expect(button(page, "Accept all")).toBeEnabled();
    await expect(button(page, "Discard")).toBeEnabled();
    expect(await work.read("plan.txt")).toBe("Milan\n");
    expect(await work.read("other.txt")).toBe("newer\n");
    expect(await drive.read("plan.txt")).toBe("Venice\n");
  });
}

for (const lost of [false, true]) {
  test(`delayed pre-accept check and failed refresh${lost ? ", then a failed recovery," : ""} after partial accept keep the newer review reachable`, async ({ page, client, signIn, problems }) => {
    await page.clock.install();
    const drive = await client.drive({ "notes/a.txt": "stays\n" });
    const { id } = await client.send("POST", `${drive.base}/drafts`, { name: "Travel" });
    const work = new Drive(client, id, "Travel");
    const file = await work.stat("notes/a.txt");
    await work.commit([{ kind: "move", id: file.id, base: file.rev, to: "a.txt" }]);
    const notes = await work.stat("notes");
    const { seq } = await client.send("GET", `${work.base}/review`);
    await work.commit([{ kind: "delete", id: notes.id, base: seq }]);
    await work.write("extra.txt", "accepted\n");
    await signIn();
    await page.goto(drive.url(id, "drafts"));

    await expect(choose(page, "extra.txt")).toBeChecked();
    await choose(page, "a.txt").uncheck();

    // Hold a real pre-accept review response triggered by a newer edit (c.txt).
    const reviewURL = client.url + work.base + "/review";
    const heldPre = Promise.withResolvers();
    await page.route(reviewURL, (route) => heldPre.resolve(route), { times: 1 });
    await work.write("c.txt", "newer\n");
    const preRoute = await heldPre.promise;
    const preResponse = await preRoute.fetch();
    const preBody = await preResponse.json();
    expect(preBody.changed.some((item) => item.entry.path === "extra.txt")).toBe(true);
    expect(preBody.changed.some((item) => item.entry.path === "c.txt")).toBe(true);

    await page.route(`${client.url}${work.base}/{events,changes}?after=*`, (route) => disconnect(route, problems));

    // Intercept the post-accept /review refresh, hold it while the stale /review arrives, then fail it with 500.
    expectStatus(problems, reviewURL, 500);
    const heldRefresh = Promise.withResolvers();
    await page.route(reviewURL, (route) => heldRefresh.resolve(route), { times: 1 });

    await page.clock.pauseAt(new Date(Date.now() + 10_000));
    await button(page, "Accept 2").click();
    await expect(toast(page, "1 change accepted.")).toBeVisible();
    const refreshRoute = await heldRefresh.promise;

    const deliveredPre = page.waitForResponse(reviewURL);
    await preRoute.fulfill({ response: preResponse });
    await (await deliveredPre).finished();
    await failJson(refreshRoute, 500, "Refresh failed");
    await expect(toast(page, "Refresh failed")).toBeVisible();
    await page.clock.runFor(100);

    await expect(page.getByText("This draft changed.")).toHaveCount(0);

    const notice = page.locator(".detail-body").getByText("Refresh failed");
    await expect(notice).toBeVisible();
    if (lost) await page.route(reviewURL, (route) => failJson(route), { times: 1 });
    const recoveryReview = page.waitForResponse(reviewURL);
    await page.clock.runFor(600);
    await (await recoveryReview).finished();
    await page.clock.resume();

    if (lost) {
      await expect(notice).toBeVisible();
      await button(page, "Try again").click();
    } else {
      await button(page, "Show the new one").click();
    }

    await expect(change(page, "New extra.txt")).toHaveCount(0);
    await expect(change(page, "New c.txt").locator(".line.add")).toContainText("newer");
    await expect(button(page, "Discard")).toBeEnabled();
    // The draft changed while the answer was in flight. Ask for a fresh choice on either route.
    await expect(button(page, "Accept 0")).toBeDisabled();
    await choose(page, "c.txt").check();
    await expect(page.getByRole("button", { name: /^Accept / })).toBeEnabled();
    expect(await drive.paths()).toEqual(["extra.txt", "notes/", "notes/a.txt"]);
    expect(await drive.read("extra.txt")).toBe("accepted\n");
    expect(await work.read("c.txt")).toBe("newer\n");
  });
}
