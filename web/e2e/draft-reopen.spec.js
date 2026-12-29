import { Client, Drive, expect, test, toast } from "./helpers.js";
import { disconnect, expectStatus } from "./offline.js";

const FILES = { "plan.md": "one\n", "old.txt": "as it was\n" };
const state = async (drive) => Object.fromEntries(await Promise.all(
  (await drive.paths()).map(async (path) => [path, await drive.read(path)])));
const button = (page, name) => page.getByRole("button", { name, exact: true });

test.use({ seed: "empty" });

for (const live of [false, true]) {
  test(`a reopened draft needs a fresh review ${live ? "after a background update" : "when accepting offline changes"}`, async ({ page, client, signIn, problems }) => {
    const drive = await client.drive(FILES);
    const { secret } = await client.send("POST", "/v1/tokens", { label: "Writer", kind: "agent", grants: [{ drive: drive.id, write: true }] });
    const bot = new Client({ url: client.url, token: secret });
    const { id } = await bot.send("POST", `${drive.base}/drafts`, { name: "rewrite intro" });
    const work = new Drive(bot, id, "rewrite intro");
    await work.write("plan.md", "two\n");
    await work.write("old.txt", "rewritten\n");
    await work.write("new.txt", "hello\n");

    await signIn();
    // The tab misses the drop. In one case it sees another change on the parent drive.
    for (const source of live ? [work] : [drive, work]) {
      await page.route(`${client.url}${source.base}/{events,changes}?after=*`, (route) => disconnect(route, problems));
    }
    await page.goto(drive.url(id, "drafts"));
    const old = page.getByRole("checkbox", { name: "Choose old.txt", exact: true });
    await old.uncheck();
    // The last file to open is on the page, so no read of the draft is left to meet the drop.
    await expect(page.getByRole("region", { name: "Changed plan.md", exact: true }).getByText("two", { exact: true })).toBeVisible();
    await client.send("POST", `${work.base}/drop`);
    await client.send("POST", `${work.base}/reopen`);

    const before = { ...FILES };
    if (live) {
      before["unrelated.txt"] = "ping\n";
      await drive.write("unrelated.txt", before["unrelated.txt"]);
    } else {
      expectStatus(problems, client.url + work.base + "/accept", 409);
      const response = page.waitForResponse(client.url + work.base + "/accept");
      await button(page, "Accept 2").click();
      expect((await response).status()).toBe(409);
    }
    await expect(page.getByText("This draft changed.")).toBeVisible();
    await expect(button(page, "Accept 2")).toBeDisabled();
    expect(await state(drive)).toEqual(before);
    await button(page, "Show the new one").click();
    await expect(page.getByText("0 of 3 chosen")).toBeVisible();
    await expect(old).not.toBeChecked();
    await page.getByRole("checkbox", { name: "Choose plan.md", exact: true }).check();
    await page.getByRole("checkbox", { name: "Choose new.txt", exact: true }).check();
    await button(page, "Accept 2").click();
    await expect(toast(page, "2 changes accepted.")).toBeVisible();
    expect(await state(drive)).toEqual({ ...before, "plan.md": "two\n", "new.txt": "hello\n" });
  });
}

test("returning to a reopened draft drops the old choice even if all files match", async ({ page, client, signIn }) => {
  await page.setViewportSize({ width: 640, height: 844 });
  const drive = await client.drive(FILES);
  const { id } = await client.send("POST", `${drive.base}/drafts`, { name: "Travel" });
  const work = new Drive(client, id, "Travel");
  await work.write("plan.md", "revised\n");
  await work.write("old.txt", "revised\n");
  await signIn();
  await page.goto(drive.url("", "needs"));
  const row = page.getByRole("row").filter({ hasText: "Travel" });
  await row.click();
  await page.getByRole("checkbox", { name: "Choose old.txt", exact: true }).uncheck();
  await page.getByRole("link", { name: "Trash", exact: true }).click();
  await expect(row).not.toBeVisible();
  await client.send("POST", `${work.base}/drop`);
  await client.send("POST", `${work.base}/reopen`);
  await page.goBack();
  await row.click();
  await expect(page.getByText("0 of 2 chosen")).toBeVisible();
  await expect(button(page, "Accept 0")).toBeDisabled();
  expect(await state(drive)).toEqual(FILES);
});
