import { Drive, expect, test } from "./helpers.js";
import { disconnect, expectStatus } from "./offline.js";

test.use({ seed: "empty" });

const button = (page, name) => page.getByRole("button", { name, exact: true });
const choose = (page, path) => page.getByRole("checkbox", { name: `Choose ${path}`, exact: true });

for (const how of ["first read", "Show the new one", "Try again"]) for (const edited of [false, true]) {
  test(`${how} after partial acceptance ${edited ? "discards reasons after another draft edit" : "keeps the rejected changes and their reasons"}`, async ({ page, client, signIn, problems }) => {
    const drive = await client.drive({ "a/file.txt": "A\n", "b/file.txt": "B\n" });
    const { id } = await client.send("POST", drive.base + "/drafts", { name: "Sort" });
    const work = new Drive(client, id, "Sort");
    for (const folder of ["a", "b"]) {
      const file = await work.stat(folder + "/file.txt");
      await work.commit([{ kind: "move", id: file.id, base: file.rev, to: folder + ".txt" }]);
      const dir = await work.stat(folder);
      const { seq } = await client.send("GET", work.base + "/review");
      await work.commit([{ kind: "delete", id: dir.id, base: seq }]);
    }
    await work.write("extra.txt", "accepted\n");
    await signIn();
    for (const source of [drive, work]) {
      await page.route(`${client.url}${source.base}/{events,changes}?after=*`, (route) => disconnect(route, problems));
    }
    await page.goto(drive.url(id, "drafts"));
    await choose(page, "a.txt").uncheck();
    await choose(page, "b.txt").uncheck();

    const review = client.url + work.base + "/review";
    const accept = client.url + work.base + "/accept";
    const before = await client.send("GET", work.base + "/review");
    const ids = Object.fromEntries(before.changed.map(({ entry }) => [entry.path, entry.id]));
    const read = Promise.withResolvers();
    await page.route(review, (route) => read.resolve(route), { times: 1 });
    const failures = how === "Try again" ? 2 : how === "Show the new one" ? 1 : 0;
    if (failures) {
      expectStatus(problems, review, 500);
      await page.route(review, (route) => route.fulfill({
        status: 500, json: { error: { code: "internal", message: "Refresh failed" } },
      }), { times: failures });
    }
    let failed = 0;
    page.on("response", (response) => {
      if (response.url() === review && response.status() === 500) failed++;
    });
    const accepted = page.waitForResponse(accept);
    await button(page, "Accept 3").click();
    const response = await accepted;
    expect(response.request().postDataJSON().only).toEqual([ids.a, ids.b, ids["extra.txt"]]);
    const done = await response.json();
    expect(done.accepted).toBe(1);
    expect(done.left.map(({ entry }) => entry.id)).toEqual([ids.a, ids.b]);
    const reasons = done.left.map(({ entry, reason }) => entry.path + ": " + reason);
    if (failures) {
      await expect.poll(() => failed).toBe(failures);
      await expect(button(page, "Try again")).toBeEnabled();
      await expect(page.locator(".left li")).toHaveText(reasons);
      if (how === "Try again") await button(page, how).click();
    }
    const route = await read.promise;
    if (edited) {
      // The same ID as the accepted file now describes a different change.
      await work.write("extra.txt", "revised\n");
      await work.write("later.txt", "new\n");
    }
    const recovered = page.waitForResponse(review);
    await route.continue();
    const after = await (await recovered).json();
    if (how === "Show the new one") await button(page, how).click();
    await expect(page.locator(".choose-one input")).toHaveCount(after.changed.length);
    await expect(choose(page, "extra.txt")).toHaveCount(edited ? 1 : 0);
    const selected = await page.locator(".choose-one input:checked").evaluateAll((boxes) => boxes.map((box) => box.ariaLabel));
    const byLabel = new Map(after.changed.map(({ entry }) => ["Choose " + entry.path, entry.id]));
    expect.soft(selected.map((label) => byLabel.get(label))).toEqual(edited ? [] : [ids.a, ids.b]);
    await expect(choose(page, "a.txt")).not.toBeChecked();
    await expect(choose(page, "b.txt")).not.toBeChecked();
    expect(await drive.paths()).toEqual(["a/", "a/file.txt", "b/", "b/file.txt", "extra.txt"]);
    expect(await drive.read("a/file.txt")).toBe("A\n");
    expect(await drive.read("b/file.txt")).toBe("B\n");
    expect(await drive.read("extra.txt")).toBe("accepted\n");
    if (edited) {
      expect(byLabel.get("Choose extra.txt")).toBe(ids["extra.txt"]);
      await expect(choose(page, "extra.txt")).not.toBeChecked();
      await expect(choose(page, "later.txt")).not.toBeChecked();
      expect(await work.read("extra.txt")).toBe("revised\n");
      expect(await work.read("later.txt")).toBe("new\n");
    }
    await expect(page.locator(".left li")).toHaveText(edited ? [] : reasons);
    if (edited) {
      await expect(page.locator(".change-reason")).toHaveCount(0);
      await expect(button(page, "Accept 0")).toBeDisabled();
      await choose(page, "later.txt").check();
    } else {
      await expect(button(page, "Accept 2")).toBeEnabled();
      await choose(page, "a.txt").check();
    }
    const again = page.waitForResponse(accept);
    await button(page, edited ? "Accept 1" : "Accept 3").click();
    const sent = await again;
    expect(sent.request().postDataJSON().only).toEqual(edited ? [byLabel.get("Choose later.txt")] : [ids.a, ids["a.txt"], ids.b]);
    expect((await sent.json()).accepted).toBe(edited ? 1 : 2);
    expect(await drive.read("extra.txt")).toBe("accepted\n");
    expect(await drive.read("b/file.txt")).toBe("B\n");
    expect(await drive.read(edited ? "a/file.txt" : "a.txt")).toBe("A\n");
    if (edited) expect(await drive.read("later.txt")).toBe("new\n");
  });
}
