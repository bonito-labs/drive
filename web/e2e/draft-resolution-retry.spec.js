import { Drive, expect, test } from "./helpers.js";
import { disconnect } from "./offline.js";

test.use({ seed: "empty" });

const choose = (page, path) => page.getByRole("checkbox", { name: "Choose " + path, exact: true });
const path = "trip/plan.txt";

for (const { edit, fromQueue, all } of [
  { edit: "moved parent" },
  { edit: "rewritten sibling" },
  { edit: "deletion" },
  { edit: "changed drive revision" },
  { edit: "rewritten sibling", all: true },
  { edit: "replacement sibling", all: true },
  { edit: "moved parent", fromQueue: true },
  { edit: "rewritten sibling", fromQueue: true },
]) {
  const mode = fromQueue ? "Needs you" : all ? "draft review with Choose all" : "draft review";
  test(`${mode} excludes a ${edit} after a lost resolution reply`, async ({ page, client, signIn, problems }) => {
    if (fromQueue) await page.setViewportSize({ width: 640, height: 844 });
    const drive = await client.drive({ [path]: "Rome" });
    const { id } = await client.send("POST", drive.base + "/drafts", { name: "Journey" });
    const work = new Drive(client, id, "Journey");
    await work.write(path, "Milan");
    await work.write("extra.txt", "selected");
    if (!all) await work.write("hold.txt", "leave out");
    await drive.write(path, "Venice");
    const before = await client.send("POST", work.base + "/update");
    const index = before.changed.findIndex((one) => one.conflict);
    const { entry: plan, was } = before.changed[index];
    const extra = await work.stat("extra.txt");
    await signIn();
    await page.goto(fromQueue ? drive.url("", "needs") : drive.url(id, "drafts"));
    const row = page.getByRole("row").filter({ hasText: "Journey" });
    if (fromQueue) await row.click();
    if (!all) {
      await choose(page, "all").uncheck();
      await choose(page, "extra.txt").check();
    }

    const url = client.url + work.base + "/commits";
    let first, result;
    const keepPlan = edit === "rewritten sibling" || edit === "replacement sibling";
    await page.route(url, async (route) => {
      first = route.request().postDataJSON();
      // Replace the path before the commit so its sequence alone cannot identify the new file.
      if (edit === "replacement sibling") {
        await work.commit([{ kind: "delete", id: extra.id, base: extra.rev }]);
        await work.write("extra.txt", "replacement");
        expect((await work.stat("extra.txt")).id).not.toBe(extra.id);
      }
      const response = await route.fetch();
      expect(response.status()).toBe(200);
      result = await response.json();
      if (edit === "moved parent") {
        const folder = await work.stat("trip");
        await work.commit([{ kind: "move", id: folder.id, base: folder.rev, to: "away" }]);
        expect(await work.stat("away/plan.txt")).toMatchObject({ id: plan.id, rev: plan.rev });
      } else if (edit === "deletion") {
        await work.commit([{ kind: "delete", id: plan.id, base: plan.rev }]);
      } else if (edit === "changed drive revision") {
        // Same draft row and drive bytes, different drive revision.
        await drive.write(path, "Turin");
        await drive.write(path, "Venice");
      } else if (edit !== "replacement sibling") {
        await work.write("extra.txt", "replacement");
        if (all) await work.write("later.txt", "new");
        const next = await work.stat("extra.txt");
        expect(next.id).toBe(extra.id);
        expect(next.rev).toBeGreaterThan(extra.rev);
      }
      await disconnect(route, problems);
    }, { times: 1 });
    const replay = page.waitForResponse(url);
    const updated = page.waitForResponse(client.url + work.base + "/update");
    const use = page.getByRole("button", { name: "Use the draft's" });
    await use.press("Enter");
    const retried = await replay;
    expect(retried.request().postDataJSON()).toEqual(first);
    expect(await retried.json()).toEqual(result);
    const after = await (await updated).json();
    const current = after.changed.find((one) => one.entry.id === plan.id);
    if (edit === "changed drive revision" || edit === "deletion") {
      expect(current.entry).toMatchObject({ path, rev: plan.rev });
      if (edit === "changed drive revision") expect(current.was.rev).toBeGreaterThan(was.rev);
      else expect(current.kind).toBe("delete");
    }
    await expect(use).toHaveCount(0);
    if (fromQueue) {
      await page.getByRole("link", { name: "Trash", exact: true }).click();
      await page.goBack();
      await row.click();
    } else {
      await expect(page.locator(".change-toggle").nth(index)).toBeFocused();
    }
    if (!all) await expect(choose(page, "hold.txt")).not.toBeChecked();
    if (all && edit === "rewritten sibling") await expect(choose(page, "later.txt")).not.toBeChecked();
    expect.soft(await choose(page, current.entry.path).isChecked()).toBe(keepPlan);
    expect.soft(await choose(page, "extra.txt").isChecked()).toBe(!keepPlan);
    const accepted = page.waitForResponse(client.url + work.base + "/accept");
    await page.getByRole("button", { name: /^Accept / }).click();
    const reply = await accepted;
    expect(reply.status()).toBe(200);
    expect.soft(reply.request().postDataJSON().only).toEqual([keepPlan ? plan.id : extra.id]);
    expect.soft((await reply.json()).accepted).toBe(1);
    expect.soft(await drive.paths()).toEqual([...(keepPlan ? [] : ["extra.txt"]), "trip/", path]);
    expect.soft(await drive.read(path)).toBe(keepPlan ? "Milan" : "Venice");
    if (!keepPlan) expect(await drive.read("extra.txt")).toBe("selected");
  });
}
