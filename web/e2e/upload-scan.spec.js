import { expect, link, test } from "./helpers.js";

test.use({ seed: "empty" });

const batch = (page) => page.getByRole("region", { name: "Uploads" }).getByRole("group", { name: "late.txt" });

async function choose(page) {
  await page.getByRole("button", { name: "New", exact: true }).click();
  const [chooser] = await Promise.all([page.waitForEvent("filechooser"), page.getByRole("menuitem", { name: "Upload files…" }).click()]);
  await chooser.setFiles({ name: "late.txt", mimeType: "text/plain", buffer: Buffer.from("same") });
}

async function originals(client, page, signIn, matching) {
  const drive = await client.drive(matching ? { "trip/late.txt": "same" } : { "trip/first.txt": "first" });
  const folder = await drive.stat("trip");
  await signIn();
  await page.goto(drive.url("trip"));
  await expect(link(page, matching ? "late.txt" : "first.txt")).toBeVisible();
  return { drive, folder };
}

// Stop the listing just before the server reads it or just before the page sees its answer.
async function duringScan(page, drive, alreadyRead, change) {
  const held = Promise.withResolvers(), release = Promise.withResolvers();
  await page.route((url) => url.pathname === drive.base + "/entries" && url.searchParams.get("folder") === "trip",
    async (route) => {
      const response = alreadyRead && await route.fetch();
      held.resolve();
      await release.promise;
      return response ? route.fulfill({ response }) : route.continue();
    }, { times: 1 });
  try {
    await choose(page);
    await held.promise;
    await expect(batch(page).getByRole("progressbar")).toBeVisible();
    await expect(batch(page).getByRole("button", { name: "Stop" })).toBeEnabled();
    return await change();
  } finally {
    release.resolve();
  }
}

test("matching bytes in a replacement do not stand in for the chosen folder", async ({ client, page, signIn }) => {
  const { drive, folder } = await originals(client, page, signIn, false);
  const other = await duringScan(page, drive, false, async () => {
    await drive.commit([{ kind: "move", id: folder.id, base: folder.rev, to: "holiday" }]);
    await drive.write("trip/late.txt", "same");
    return await drive.stat("trip/late.txt");
  });
  await expect(batch(page)).toContainText("Done");
  expect(await drive.paths()).toEqual(["holiday/", "holiday/first.txt", "holiday/late.txt", "trip/", "trip/late.txt"]);
  expect(await drive.stat("trip/late.txt")).toEqual(other);
  expect((await drive.stat("holiday/late.txt")).parent).toBe(folder.id);
  expect(await drive.read("holiday/late.txt")).toBe("same");
  await expect(batch(page).getByRole("link", { name: "holiday" })).toBeVisible();
});

for (const alreadyRead of [false, true]) {
  test(`a folder trashed ${alreadyRead ? "after" : "before"} the matching list was read can be restored and retried`,
    async ({ client, page, signIn, problems }) => {
      const { drive, folder } = await originals(client, page, signIn, alreadyRead);
      problems.allow(new RegExp(`status of 404 .*/stat\\?id=${folder.id}$`));
      const { deleted, other } = await duringScan(page, drive, alreadyRead, async () => {
        const { results } = await drive.commit([{ kind: "delete", id: folder.id, base: folder.rev }]);
        await drive.write("trip/late.txt", "same");
        return { deleted: results[0].entry, other: await drive.stat("trip/late.txt") };
      });
      const status = batch(page);
      await expect(status).toContainText("The folder trip was moved to the trash. Put it back, then try again.");
      expect(await drive.paths()).toEqual(["trip/", "trip/late.txt"]);
      const retry = status.getByRole("button", { name: "Try again" });
      await retry.focus();
      await drive.commit([{ kind: "restore", id: folder.id, base: deleted.rev, to: "holiday" }]);
      if (alreadyRead) {
        const previous = await drive.stat("holiday/late.txt");
        await drive.commit([{ kind: "delete", id: previous.id, base: previous.rev }]);
      }
      await expect(retry).toBeFocused();
      await page.keyboard.press("Enter");
      await expect(status).toContainText("Done");
      expect((await drive.stat("holiday/late.txt")).parent).toBe(folder.id);
      expect(await drive.read("holiday/late.txt")).toBe("same");
      expect(await drive.stat("trip/late.txt")).toEqual(other);
    });
}

test("unchanged bytes in the original folder finish without a commit", async ({ client, page, signIn }) => {
  const { drive } = await originals(client, page, signIn, true);
  const before = await drive.stat("trip/late.txt");
  let posts = 0;
  page.on("request", (request) => {
    if (request.method() === "POST" && new URL(request.url()).pathname === drive.base + "/commits") posts++;
  });
  await choose(page);
  await expect(batch(page)).toContainText("Done");
  expect(await drive.stat("trip/late.txt")).toEqual(before);
  expect(posts).toBe(0);
});
