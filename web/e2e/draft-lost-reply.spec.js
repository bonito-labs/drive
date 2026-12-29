import { Drive, expect, test, toast } from "./helpers.js";
import { disconnect } from "./offline.js";

test.use({ seed: "empty" });

const button = (page, name) => page.getByRole("button", { name, exact: true });
const choose = (page, name) => page.getByRole("checkbox", { name: "Choose " + name, exact: true });

async function commitsSince(drive, after) {
  const { changes, more } = await drive.client.send("GET", drive.base + "/changes?after=" + after);
  expect(more).toBeFalsy();
  return [...new Set(changes.map((change) => change.seq))];
}

for (const action of ["Accept 1", "Use the drive's", "Use the draft's"]) {
  test(`${action} after a lost reply leaves a later edit of the same file unchecked`, async ({ page, client, signIn, problems }) => {
    const accept = action === "Accept 1";
    const manual = action === "Use the drive's";
    const drive = await client.drive({ "plan.txt": "Rome\n", "hold.txt": "old\n" });
    const { id } = await client.send("POST", drive.base + "/drafts", { name: "Trip" });
    const work = new Drive(client, id, "Trip");
    await work.write("plan.txt", "Milan\n");
    await work.write("extra.txt", "selected\n");
    await work.write("hold.txt", "unchecked\n");
    if (!accept) await drive.write("plan.txt", "Venice\n");
    const before = await client.send("POST", work.base + "/update");
    const ids = Object.fromEntries(before.changed.map(({ entry }) => [entry.path, entry.id]));
    await signIn();
    for (const source of [drive, work]) {
      await page.route(client.url + source.base + "/{events,changes}?after=*", (route) => disconnect(route, problems));
    }
    await page.goto(drive.url(id, "drafts"));
    await choose(page, "hold.txt").uncheck();
    if (accept) await choose(page, "extra.txt").uncheck();

    // Let the server commit. Its answer never reaches the browser. Another writer
    // edits that very file before the automatic retry or a second click.
    const url = client.url + work.base + (accept ? "/accept" : "/commits");
    const requests = [];
    const lost = manual ? 5 : 1;
    const kept = manual ? "Venice\n" : "Milan\n";
    let first;
    await page.route(url, async (route) => {
      requests.push(route.request().postDataJSON());
      const response = await route.fetch();
      expect(response.status()).toBe(200);
      if (requests.length === 1) {
        first = await response.json();
        expect(await work.read("plan.txt")).toBe(kept);
        await work.write("plan.txt", "Florence\n");
      }
      await disconnect(route, problems);
    }, { times: lost });
    const retried = page.waitForResponse(url);
    await button(page, action).click();
    if (manual) {
      await expect(toast(page, "Cannot reach the server")).toBeVisible({ timeout: 10000 });
      await button(page, action).click();
    }
    const reply = await retried;
    expect(reply.status()).toBe(200);
    expect(await reply.json()).toEqual(first);
    expect(requests).toEqual(Array(lost).fill(reply.request().postDataJSON()));
    if (accept) {
      expect(requests[0].only).toEqual([ids["plan.txt"]]);
      await button(page, "Show the new one").click();
    }
    await expect(page.getByRole("region", { name: "Changed plan.txt" }).locator(".line.add")).toContainText("Florence");
    expect(await commitsSince(drive, before.base)).toEqual(accept ? [before.base + 1] : []);
    expect(await commitsSince(work, before.seq)).toEqual(accept ? [before.seq + 1] : [before.seq + 1, before.seq + 2]);
    expect(await work.read("plan.txt")).toBe("Florence\n");
    await expect(choose(page, "hold.txt")).not.toBeChecked();
    if (accept) {
      await expect(choose(page, "extra.txt")).not.toBeChecked();
      await choose(page, "extra.txt").check();
    }
    await expect(choose(page, "extra.txt")).toBeChecked();
    expect.soft(await choose(page, "plan.txt").isChecked()).toBe(false);

    const next = page.waitForResponse(client.url + work.base + "/accept");
    await page.getByRole("button", { name: /^Accept / }).click();
    const accepted = await next;
    expect.soft(accepted.request().postDataJSON().only).toEqual([ids["extra.txt"]]);
    expect.soft((await accepted.json()).accepted).toBe(1);
    expect(await drive.read("extra.txt")).toBe("selected\n");
    expect(await drive.read("hold.txt")).toBe("old\n");
    expect(await drive.read("plan.txt")).toBe(accept ? "Milan\n" : "Venice\n");
    expect(await commitsSince(drive, before.base)).toHaveLength(accept ? 2 : 1);
  });
}

test("accepting the whole draft still offers an edit made before the retry", async ({ page, client, signIn, problems }) => {
  const drive = await client.drive({ "plan.txt": "Rome\n" });
  const { id } = await client.send("POST", drive.base + "/drafts", { name: "Trip" });
  const work = new Drive(client, id, "Trip");
  await work.write("plan.txt", "Milan\n");
  await signIn();
  await page.goto(drive.url(id, "drafts"));
  const url = client.url + work.base + "/accept";
  let first;
  await page.route(url, async (route) => {
    first = route.request().postDataJSON();
    const response = await route.fetch();
    expect((await response.json()).accepted).toBe(1);
    await work.write("plan.txt", "Florence\n");
    await disconnect(route, problems);
  }, { times: 1 });
  const retried = page.waitForResponse(url);
  await button(page, "Accept change").click();
  expect((await retried).request().postDataJSON()).toEqual(first);
  await expect(toast(page, "1 change accepted.")).toBeVisible();
  await button(page, "Show the new one").click({ timeout: 5000 });
  await expect(page.locator(".line.add")).toContainText("Florence");
  await expect(button(page, "Accept 0")).toBeDisabled();
  expect(await drive.read("plan.txt")).toBe("Milan\n");
  expect(await commitsSince(drive, first.base)).toEqual([first.base + 1]);
  await choose(page, "plan.txt").check();
  const accepted = page.waitForResponse(url);
  await button(page, "Accept change").click();
  expect((await (await accepted).json()).accepted).toBe(1);
  expect(await drive.read("plan.txt")).toBe("Florence\n");
  expect(await commitsSince(drive, first.base)).toEqual([first.base + 1, first.base + 2]);
});

for (const lost of [true, false]) {
  test(lost ? "a lost full acceptance leaves the continuing review with nothing chosen"
    : "a fresh review of a finished draft starts with all changes chosen", async ({ page, client, signIn, problems }) => {
    await page.setViewportSize({ width: 640, height: 844 });
    const drive = await client.drive({ "plan.txt": "Rome\n" });
    const { id } = await client.send("POST", drive.base + "/drafts", { name: "Trip" });
    const work = new Drive(client, id, "Trip");
    await work.write("plan.txt", "Milan\n");
    const edit = async () => {
      await work.write("plan.txt", "Florence\n");
      await work.write("extra.txt", "selected\n");
      await work.write("new.txt", "another change\n");
    };
    await signIn();
    await page.goto(drive.url("", "needs"));
    const row = page.getByRole("row").filter({ hasText: "Trip" });
    await row.click();
    const url = client.url + work.base + "/accept";
    let first;
    if (lost) await page.route(url, async (route) => {
      first = route.request().postDataJSON();
      const response = await route.fetch();
      expect((await response.json()).accepted).toBe(1);
      await edit();
      await disconnect(route, problems);
    }, { times: 1 });
    const result = page.waitForResponse(url);
    await button(page, "Accept change").click();
    const reply = await result;
    expect((await reply.json()).accepted).toBe(1);
    expect(reply.request().postDataJSON().only).toBeUndefined();
    if (lost) expect(reply.request().postDataJSON()).toEqual(first);
    await expect(toast(page, "1 change accepted.")).toBeVisible();
    expect(await drive.read("plan.txt")).toBe("Milan\n");
    if (!lost) {
      await expect(page.getByText("Nothing needs you")).toBeVisible();
      await edit();
      await page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")));
    }

    if (lost) await button(page, "Show the new one").click();
    await expect(choose(page, "new.txt")).toBeVisible();
    const extra = await work.stat("extra.txt");
    if (lost) {
      await expect.soft(button(page, "Accept 0")).toBeDisabled();
      for (const path of ["plan.txt", "extra.txt", "new.txt"]) expect.soft(await choose(page, path).isChecked()).toBe(false);
      await choose(page, "extra.txt").check();
    } else {
      await expect(choose(page, "all")).toBeChecked();
      await choose(page, "all").uncheck();
      await expect(button(page, "Accept 0")).toBeDisabled();
      await choose(page, "all").check();
    }
    const next = page.waitForResponse(url);
    await page.getByRole("button", { name: /^Accept / }).click();
    const accepted = await next;
    expect.soft(accepted.request().postDataJSON().only).toEqual(lost ? [extra.id] : undefined);
    expect.soft((await accepted.json()).accepted).toBe(lost ? 1 : 3);
    expect.soft(await drive.read("plan.txt")).toBe(lost ? "Milan\n" : "Florence\n");
    expect(await drive.read("extra.txt")).toBe("selected\n");
    expect(await drive.paths()).toEqual(lost ? ["extra.txt", "plan.txt"] : ["extra.txt", "new.txt", "plan.txt"]);
    if (!lost) expect(await drive.read("new.txt")).toBe("another change\n");
  });
}
