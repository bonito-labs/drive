import { createHash } from "node:crypto";
import { Drive, expect, test } from "./helpers.js";
import { disconnect, expectStatus } from "./offline.js";

const button = (page, name) => page.getByRole("button", { name, exact: true });

test.use({ seed: "empty" });

for (const [when, statuses] of [["before the drop", [200]], ["while dropped", [404, 200]], ["after the reopen", [200]]]) {
  test(`a file of a draft that is read ${when}`, async ({ page, client, signIn, problems }) => {
    const drive = await client.drive({ "plan.md": "one\n", "old.txt": "as it was\n" });
    const { id } = await client.send("POST", `${drive.base}/drafts`, { name: "rewrite intro" });
    const work = new Drive(client, id, "rewrite intro");
    await work.write("plan.md", "two\n");
    await work.write("old.txt", "rewritten\n");
    await work.write("new.txt", "hello\n");

    await signIn();
    for (const source of [drive, work]) {
      await page.route(`${client.url}${source.base}/{events,changes}?after=*`, (route) => disconnect(route, problems));
    }
    const block = `${client.url}${work.base}/blocks/${createHash("sha256").update("two\n").digest("hex")}`;
    const held = Promise.withResolvers();
    await page.route((url) => url.href === block, (route) => held.resolve(route), { times: 1 });
    const answers = [];
    page.on("response", (response) => { if (response.url() === block) answers.push(response.status()); });
    const release = async () => {
      const answer = page.waitForResponse(block);
      await (await held.promise).continue();
      expect((await answer).status()).toBe(statuses[0]);
    };

    await page.goto(drive.url(id, "drafts"));
    await page.getByRole("checkbox", { name: "Choose old.txt", exact: true }).uncheck();
    await held.promise;
    const plan = page.getByRole("region", { name: "Changed plan.md", exact: true });
    const text = plan.getByText("two", { exact: true });
    const failure = plan.getByRole("alert");

    if (when === "before the drop") {
      await release();
      await expect(text).toBeVisible();
    }
    await client.send("POST", `${work.base}/drop`);
    if (when === "while dropped") {
      expectStatus(problems, block, 404);
      await release();
      await expect(failure).toContainText("There is no such draft.");
    }
    await client.send("POST", `${work.base}/reopen`);
    if (when === "after the reopen") await release();

    if (when === "while dropped") await button(plan, "Try again").click();
    await expect(text).toBeVisible();
    await expect(failure).toHaveCount(0);
    expect(answers).toEqual(statuses);
  });
}
