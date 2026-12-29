import { expect, link, test } from "./helpers.js";

const panel = (page) => page.getByRole("region", { name: "Uploads" });
const late = (page) => panel(page).getByRole("group", { name: "late.txt", exact: true });

let drive, folder;
test.beforeEach(async ({ page, client, signIn }) => {
  drive = await client.drive({ "trip/first.txt": "1" });
  folder = await drive.stat("trip");
  await signIn();
  await page.goto(drive.url());
});

async function choose(page, name, text) {
  await page.getByRole("button", { name: "New", exact: true }).click();
  const [chooser] = await Promise.all([page.waitForEvent("filechooser"), page.getByRole("menuitem", { name: "Upload files…" }).click()]);
  await chooser.setFiles({ name, mimeType: "text/plain", buffer: Buffer.from(text) });
}

async function whileWaiting(page, change) {
  const missing = `**${drive.base}/blocks/missing`;
  const release = Promise.withResolvers();
  await page.route(missing, async (route) => {
    await release.promise;
    await route.continue();
  }, { times: 1 });
  try {
    await Promise.all([page.waitForRequest(missing), choose(page, "big.txt", "x".repeat(100_000))]);
    await expect(panel(page).getByRole("progressbar")).toBeVisible();
    await link(page, "trip").dblclick();
    await expect(link(page, "first.txt")).toBeVisible();
    await choose(page, "late.txt", "made it");
    await expect(late(page)).toContainText("Waiting");
    await change();
  } finally {
    release.resolve();
  }
  await expect(panel(page).getByRole("heading", { name: "Uploads", exact: true })).toBeVisible();
}

test("files waiting to upload follow their folder when it is renamed", async ({ page }) => {
  await whileWaiting(page, async () => {
    await drive.commit([{ kind: "move", id: folder.id, path: "trip", base: folder.rev, to: "holiday" }]);
    await drive.commit([{ kind: "mkdir", path: "trip" }]);
  });
  await panel(page).getByText("2 done", { exact: true }).click();
  await expect(late(page)).toContainText("Done");
  expect(await drive.paths()).toEqual(["big.txt", "holiday/", "holiday/first.txt", "holiday/late.txt", "trip/"]);
  expect((await drive.stat("holiday")).id).toBe(folder.id);
  expect((await drive.stat("holiday/late.txt")).parent).toBe(folder.id);
  expect((await drive.stat("trip")).id).not.toBe(folder.id);
  expect(await drive.read("holiday/first.txt")).toBe("1");
  expect(await drive.read("holiday/late.txt")).toBe("made it");
});

test("a queued upload leaves a replacement folder alone when the original is in the trash", async ({ page, problems }) => {
  problems.allow(new RegExp(`status of 404 .*/stat\\?id=${folder.id}$`));
  let replacement;
  await whileWaiting(page, async () => {
    await drive.commit([{ kind: "delete", id: folder.id, path: "trip", base: folder.rev }]);
    await drive.write("trip/current.txt", "new owner");
    replacement = await drive.stat("trip");
  });
  expect(replacement.id).not.toBe(folder.id);
  expect(await drive.paths()).toEqual(["big.txt", "trip/", "trip/current.txt"]);
  expect((await drive.stat("trip")).id).toBe(replacement.id);
  expect(await drive.read("trip/current.txt")).toBe("new owner");
  await expect(late(page).getByText("The folder trip was moved to the trash. Put it back, then try again.", { exact: true })).toBeVisible();
  await expect(late(page).getByRole("button", { name: "Try again" })).toBeVisible();
});
