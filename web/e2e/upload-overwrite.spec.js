import { Client, Drive, dialog, expect, link, test } from "./helpers.js";

test.use({ seed: "empty" });

const panel = (page) => page.getByRole("region", { name: "Uploads" });
const report = (page) => panel(page).getByRole("group", { name: "report.txt", exact: true });
const mine = "my report\n".repeat(8000);
const history = async (drive, id) => (await drive.client.send("GET", `${drive.base}/history?id=${id}`)).changes.map((change) => change.kind);

async function asEditor(drive) {
  const { secret } = await drive.client.send("POST", "/v1/tokens", { kind: "agent", label: "Editor", grants: [{ drive: drive.id, write: true }] });
  return new Drive(new Client({ url: drive.client.url, token: secret }), drive.id, drive.name);
}

async function choose(page, name, text) {
  await page.getByRole("button", { name: "New", exact: true }).click();
  const [chooser] = await Promise.all([page.waitForEvent("filechooser"), page.getByRole("menuitem", { name: "Upload files…" }).click()]);
  await chooser.setFiles({ name, mimeType: "text/plain", buffer: Buffer.from(text) });
}

// The first batch keeps the second waiting until after the user has picked the destination.
async function queue(page, drive) {
  const release = Promise.withResolvers();
  const missing = `**${drive.base}/blocks/missing`;
  await page.route(missing, async (route) => {
    await release.promise;
    await route.continue();
  }, { times: 1 });
  try {
    await Promise.all([page.waitForRequest(missing), choose(page, "first.txt", "x".repeat(70_000))]);
    await link(page, "trip").dblclick();
    await expect(link(page, "report.txt")).toBeVisible();
    await choose(page, "report.txt", mine);
    await expect(report(page)).toContainText("Waiting");
  } finally {
    release.resolve();
  }
  await expect(dialog(page)).toContainText("report.txt");
}

for (const [timing, arrived, lost] of [
  ["the upload stalls", false, false],
  ["the answer is lost", true, true],
  ["the answer is delayed", true, false],
]) {
  test(`a queued Replace protects a reused name when ${timing} and the folder moves`, async ({ page, client, signIn, problems }) => {
    // Both files start in one commit. The same revision can belong to two different files.
    const drive = await client.drive({ "trip/report.txt": "original", "trip/draft.txt": "colleague" });
    const folder = await drive.stat("trip"), original = await drive.stat("trip/report.txt"), draft = await drive.stat("trip/draft.txt");
    expect(draft.id).not.toBe(original.id);
    expect(draft.rev).toBe(original.rev);
    const editor = await asEditor(drive);
    await signIn();
    await page.goto(drive.url());
    await queue(page, drive);

    const commits = `**${drive.base}/commits`;
    const posts = [];
    page.on("request", (request) => {
      if (new URL(request.url()).pathname === drive.base + "/commits") posts.push(request.postDataJSON());
    });
    if (lost) problems.allow(/(?:ERR_CONNECTION_FAILED|Failed to load resource).*\/commits|\/commits.*access control checks/i);
    if (!arrived) problems.allow(new RegExp(`status of 409 .*${drive.base}/commits$`));
    const stalled = Promise.withResolvers(), release = Promise.withResolvers();
    await page.route(commits, async (route) => {
      const response = arrived && await route.fetch();
      stalled.resolve(response);
      await release.promise;
      if (lost) await route.abort("connectionfailed");
      else if (arrived) await route.fulfill({ response });
      else await route.continue();
    }, { times: 1 });

    let replacement, reused;
    try {
      await dialog(page).getByRole("button", { name: "Replace" }).click();
      const response = await stalled.promise;
      if (arrived) expect(response.ok()).toBe(true);
      await expect(report(page).getByRole("progressbar")).toBeVisible();
      const before = await drive.stat("trip/report.txt");
      expect(before.id).toBe(original.id);
      expect(await drive.read(before.path)).toBe(arrived ? mine : "original");
      await editor.commit([
        { kind: "move", id: folder.id, base: folder.rev, to: "holiday" },
        { kind: "move", id: original.id, base: before.rev, to: "holiday/saved.txt" },
        { kind: "move", id: draft.id, base: draft.rev, to: "holiday/report.txt" },
      ]);
      await editor.write("trip/report.txt", "new folder");
      replacement = await drive.stat("holiday/report.txt");
      reused = await drive.stat("trip/report.txt");
      if (arrived) {
        // The old address may even be the one open when the answer arrives.
        await page.getByRole("navigation", { name: "Drive" }).getByRole("link", { name: "Files", exact: true }).click();
        await expect(link(page, "holiday")).toBeVisible();
        await link(page, "trip").dblclick();
        await expect(page).toHaveURL(drive.url("trip"));
        await expect(link(page, "report.txt")).toBeVisible();
        await expect(link(page, "saved.txt")).toHaveCount(0);
      }
    } finally {
      release.resolve();
    }
    await expect(panel(page).getByRole("heading", { name: "Uploads", exact: true })).toBeVisible();
    expect((await drive.stat("holiday/report.txt")).rev, "the replacement must not be edited").toBe(replacement.rev);
    const paths = ["first.txt", "holiday/", "holiday/report.txt", "holiday/saved.txt", "trip/", "trip/report.txt"];
    expect(await drive.paths()).toEqual(paths);
    if (arrived) {
      expect(posts).toHaveLength(lost ? 2 : 1);
      if (lost) expect(posts[1]).toEqual(posts[0]);
      await panel(page).getByText("2 done", { exact: true }).click();
      await expect(report(page)).toContainText("Done");
      await report(page).getByRole("link").click();
      await expect(page).toHaveURL(drive.url("holiday"));
      await expect(link(page, "saved.txt")).toBeVisible();
    } else {
      expect(posts[1].ops).toEqual([
        { kind: "expect", id: folder.id, path: "holiday" },
        expect.objectContaining({ kind: "put", id: original.id, path: "holiday/report.txt", base: original.rev }),
      ]);
      await expect(report(page)).toContainText("The file you chose to replace is no longer here.");
      await expect(report(page).getByRole("link", { name: "holiday" })).toBeVisible();
      await report(page).getByRole("button", { name: "Try again" }).click();
      await expect(dialog(page)).toContainText("report.txt");
      await dialog(page).getByRole("button", { name: "Keep both" }).click();
      await panel(page).getByText("2 done", { exact: true }).click();
      const kept = panel(page).getByRole("group", { name: "report 2.txt" });
      await expect(kept).toContainText("Done");
      await expect(kept.getByRole("link", { name: "holiday" })).toBeVisible();
      expect(await drive.paths()).toEqual([...paths, "holiday/report 2.txt"].sort());
      const copy = await drive.stat("holiday/report 2.txt");
      expect(copy.parent).toBe(folder.id);
      expect([original.id, draft.id, reused.id]).not.toContain(copy.id);
      expect(await drive.read(copy.path)).toBe(mine);
      expect(await history(drive, copy.id)).toEqual(["put"]);
    }
    expect(posts[0].ops).toEqual([
      { kind: "expect", id: folder.id, path: "trip" },
      expect.objectContaining({ kind: "put", id: original.id, path: original.path, base: original.rev }),
    ]);
    expect(await drive.stat("holiday/report.txt")).toEqual(replacement);
    expect(replacement.id).toBe(draft.id);
    expect(await drive.read("holiday/report.txt")).toBe("colleague");
    expect(await drive.stat("trip/report.txt")).toEqual(reused);
    expect(reused.parent).not.toBe(folder.id);
    expect(await drive.read("trip/report.txt")).toBe("new folder");
    expect((await drive.stat("holiday")).id).toBe(folder.id);
    expect((await drive.stat("holiday/saved.txt")).id).toBe(original.id);
    expect(await drive.read("holiday/saved.txt")).toBe(arrived ? mine : "original");
    expect(await history(drive, original.id)).toEqual(arrived ? ["move", "put", "put"] : ["move", "put"]);
    expect(await history(drive, draft.id)).toEqual(["move", "put"]);
    expect(await history(drive, reused.id)).toEqual(["put"]);
    expect(await drive.read("first.txt")).toBe("x".repeat(70_000));
    expect(await history(drive, (await drive.stat("first.txt")).id)).toEqual(["put"]);
  });
}

test("Continue points to the trash when the folder was replaced, then retries in the folder put back", async ({ page, client, signIn, problems }) => {
  const drive = await client.drive({ "trip/report.txt": "original" });
  const editor = await asEditor(drive);
  const folder = await drive.stat("trip"), original = await drive.stat("trip/report.txt");
  problems.allow(new RegExp(`status of 404 .*${drive.base}/stat\\?id=${folder.id}$`), new RegExp(`status of 409 .*${drive.base}/commits$`));
  await signIn();
  await page.goto(drive.url());
  await queue(page, drive);

  const commits = `**${drive.base}/commits`;
  const release = Promise.withResolvers();
  await page.route(commits, async (route) => {
    await release.promise;
    await route.abort();
  }, { times: 1 });
  const row = report(page);
  try {
    await Promise.all([page.waitForRequest(commits), dialog(page).getByRole("button", { name: "Replace" }).click()]);
    await row.getByRole("button", { name: "Stop" }).click();
    await expect(row).toContainText("Stopped");
  } finally {
    release.resolve();
  }
  const { seq } = await client.send("GET", drive.base);
  await editor.commit([{ kind: "delete", id: folder.id, base: seq }]);
  await editor.write("trip/report.txt", "colleague");
  const replacement = await drive.stat("trip/report.txt");
  await row.getByRole("button", { name: "Continue" }).click();
  await expect(row).toContainText("The folder trip was moved to the trash.");
  await expect(row.getByRole("link", { name: "trip", exact: true })).toHaveCount(0);
  await row.getByRole("link", { name: "Open the trash" }).click();
  await page.getByRole("grid", { name: "Deleted files and folders" }).getByRole("row").filter({ hasText: "trip" }).click();
  await expect(page.getByRole("list", { name: "In this folder" })).toContainText("report.txt");
  await page.getByRole("button", { name: "Put back", exact: true }).click();
  await expect(page.getByRole("heading", { name: "The trash is empty" })).toBeVisible();
  await row.getByRole("button", { name: "Try again" }).click();
  await panel(page).getByText("2 done", { exact: true }).click();
  await row.getByRole("link", { name: "trip 2" }).click();
  await expect(page).toHaveURL(drive.url("trip 2"));
  await expect(link(page, "report.txt")).toBeVisible();
  expect(await drive.paths()).toEqual(["first.txt", "trip 2/", "trip 2/report.txt", "trip/", "trip/report.txt"]);
  expect(await drive.stat("trip 2/report.txt")).toMatchObject({ id: original.id, parent: folder.id });
  expect(await drive.read("trip 2/report.txt")).toBe(mine);
  expect(await history(drive, original.id)).toEqual(["put", "put"]);
  expect(await drive.stat("trip/report.txt")).toEqual(replacement);
  expect(await drive.read("trip/report.txt")).toBe("colleague");
  expect(await history(drive, replacement.id)).toEqual(["put"]);
});
