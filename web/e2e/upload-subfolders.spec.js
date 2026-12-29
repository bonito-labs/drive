import { createHash } from "node:crypto";
import { dialog, expect, link, test } from "./helpers.js";

test.use({ seed: "empty" });

const BIG = 65 << 10;
const notes = (count) => Array.from({ length: count }, (_, i) => [`note-${i}`, "x"]);
const panel = (page) => page.getByRole("region", { name: "Uploads" });
const status = (page) => panel(page).locator(".batch-state");
const button = (page, name) => panel(page).getByRole("button", { name, exact: true });

/** The folder "trip", open, with a folder "sub" in it that the dropped files go to. */
async function start(page, client, signIn, extra = {}) {
  const drive = await client.drive({ "trip/sub/anchor": "original", ...extra });
  await signIn();
  await page.goto(drive.url("trip"));
  await expect(link(page, "sub")).toBeVisible();
  return drive;
}

/** Drops a folder "sub" and files beside it, each a name and a text, a byte to fill 65 KB with, or null when it cannot be read. */
async function drop(page, inside, beside = []) {
  await page.locator("section.folder").evaluate((section, [inside, beside, size]) => {
    const entry = ([name, data]) => ({
      name, isFile: true,
      file(ok) {
        const file = new File([typeof data === "number" ? new Uint8Array(size).fill(data) : data ?? "unavailable"], name);
        if (data === null) file.slice = () => new Blob([]);
        ok(file);
      },
    });
    let entries = inside.map(entry);
    const folder = { name: "sub", isFile: false, createReader: () => ({ readEntries(ok) { ok(entries); entries = []; } }) };
    const event = new Event("drop", { bubbles: true, cancelable: true });
    Object.defineProperty(event, "dataTransfer", { value: {
      types: ["Files"], items: [folder, ...beside.map(entry)].map((one) => ({ kind: "file", webkitGetAsEntry: () => one })),
    } });
    section.dispatchEvent(event);
  }, [inside, beside, BIG]);
}

/** Someone moves "sub" away and makes another folder of that name. */
async function takeName(drive) {
  const { id, rev: base } = await drive.stat("trip/sub");
  await drive.commit([{ kind: "move", id, base, to: "trip/saved" }, { kind: "mkdir", path: "trip/sub" }]);
}

const refusals = (drive) => new RegExp(`status of 409 .*${drive.base}/commits$`);
const REPLACED = ["trip/", "trip/saved/", "trip/saved/anchor", "trip/sub/"];

test("a folder replaced between two commits gets none of the later files until someone tries again", async ({ client, page, signIn, problems }) => {
  const drive = await start(page, client, signIn);
  problems.allow(refusals(drive));
  const puts = [];
  await page.route(`**${drive.base}/commits`, async (route) => {
    puts.push(route.request().postDataJSON().ops.filter((op) => op.kind === "put").length);
    if (puts.length === 2) await takeName(drive);
    await route.continue();
  });
  await drop(page, notes(501), [["loose", "x"]]);
  await expect(status(page)).toContainText("trip/sub", { timeout: 20_000 });
  await expect(status(page)).not.toContainText("Done");
  const paths = await drive.paths();
  expect(paths.filter((path) => path.startsWith("trip/saved/note-"))).toHaveLength(500);
  expect(paths.filter((path) => path.startsWith("trip/sub/note-") || path === "trip/loose")).toEqual([]);
  await button(page, "Try again").click();
  await expect(status(page)).toContainText("Done");
  expect(puts).toEqual([500, 2, 2]);
  expect(await drive.read("trip/sub/note-500")).toBe("x");
  expect(await drive.read("trip/loose")).toBe("x");
});

test("a folder replaced while the question about a name is open does not inherit the answer", async ({ page, client, signIn, problems }) => {
  const drive = await start(page, client, signIn, { "trip/sub/report.txt": "original" });
  problems.allow(refusals(drive));
  await drop(page, [["report.txt", "imported"]]);
  const replace = dialog(page).getByRole("button", { name: "Replace", exact: true });
  await expect(replace).toBeVisible();
  await takeName(drive);
  await drive.write("trip/sub/report.txt", "replacement");
  await replace.click();
  await expect(status(page)).toContainText("trip/sub");
  expect(await drive.read("trip/sub/report.txt")).toBe("replacement");
  await button(page, "Try again").click();
  await expect(replace).toBeVisible();
  await dialog(page).getByRole("button", { name: "Skip", exact: true }).click();
  await expect(panel(page)).toContainText("Skipped");
  expect(await drive.read("trip/saved/report.txt")).toBe("original");
  expect(await drive.read("trip/sub/report.txt")).toBe("replacement");
});

test("a replaced folder is named beside a file that could not be read", async ({ page, client, signIn, problems }) => {
  const drive = await start(page, client, signIn);
  problems.allow(refusals(drive));
  await page.route(`**${drive.base}/commits`, async (route) => {
    await takeName(drive);
    await route.continue();
  }, { times: 1 });
  await drop(page, [["unavailable.txt", null], ["late.txt", "imported"]]);
  await expect(status(page)).toContainText("trip/sub");
  await expect(panel(page)).toContainText("unavailable.txt");
  expect(await drive.paths()).toEqual(REPLACED);
});

test("files that are already there are not called done when their folder went to the trash", async ({ page, client, signIn, problems }) => {
  const drive = await start(page, client, signIn, { "trip/sub/same.txt": "same" });
  const { id } = await drive.stat("trip/sub");
  problems.allow(new RegExp(`status of 404 .*${drive.base}/stat\\?id=${id}$`));
  await page.route((url) => url.pathname === `${drive.base}/entries` && url.searchParams.get("folder") === "trip/sub", async (route) => {
    const before = await route.fetch();
    const { seq } = await client.send("GET", drive.base);
    await drive.commit([{ kind: "delete", id, base: seq }]);
    await route.fulfill({ response: before });
  }, { times: 1 });
  await drop(page, [["same.txt", "same"]]);
  await expect(status(page)).toContainText("trip/sub");
  await expect(status(page)).not.toContainText("Done");
  await button(page, "Try again").click();
  await expect(status(page)).toContainText("Done");
  expect(await drive.read("trip/sub/same.txt")).toBe("same");
});

test("files that are already there follow a chosen folder that gets another name", async ({ page, client, signIn }) => {
  const drive = await start(page, client, signIn);
  const [trip, sub] = await Promise.all([drive.stat("trip"), drive.stat("trip/sub")]);
  await page.route((url) => url.pathname === `${drive.base}/stat` && url.searchParams.get("id") === sub.id, async (route) => {
    await drive.commit([{ kind: "move", id: trip.id, base: trip.rev, to: "moved" }]);
    await route.continue();
  }, { times: 1 });
  await drop(page, [["anchor", "original"]]);
  await expect(status(page)).toContainText("Done");
  await expect(panel(page).getByRole("link", { name: "moved" })).toBeVisible();
  expect(await drive.paths()).toEqual(["moved/", "moved/sub/", "moved/sub/anchor"]);
});

test("an approval that comes after the folder was replaced adds nothing to the new one", async ({ page, client, signIn, problems }) => {
  const drive = await start(page, client, signIn);
  const { rev } = await client.send("GET", `${drive.base}/rules`);
  await client.send("PUT", `${drive.base}/rules`, { rev, rules: [{ id: "own", name: "Review notes", who: ["device"], what: ["create"], where: ["trip/sub/one.txt"], effect: "hold" }] });
  problems.allow(refusals(drive));
  await drop(page, [["one.txt", "first"]]);
  await expect(panel(page)).toContainText("needs a person's approval");
  const { holds: [{ id }] } = await client.send("GET", `${drive.base}/holds`);
  await takeName(drive);
  const { mark } = await client.send("GET", `${drive.base}/holds/${id}`);
  expect(await client.send("POST", `${drive.base}/holds/${id}`, { approve: true, mark })).toMatchObject({ applied: 0, stale: 1 });
  expect(await drive.paths()).toEqual(REPLACED);
});

for (const stop of [true, false]) {
  test(`a refusal nobody saw is still said after ${stop ? "Stop and Continue" : "another error came first"}`, async ({ page, client, signIn, problems }) => {
    const drive = await start(page, client, signIn);
    const trip = await drive.stat("trip");
    const slow = createHash("sha256").update(Buffer.alloc(BIG, 2)).digest("hex");
    const stalled = Promise.withResolvers(), go = Promise.withResolvers(), refused = Promise.withResolvers();
    let first = true, replaced = false;
    const answered = (response, code, path) => response.status() === code && new URL(response.url()).pathname === drive.base + path;
    problems.allow(refusals(drive), ...(stop ? [] : [/status of 507 .*\/blocks\/missing$/]));
    // The second large file waits, so that the refusal of the commit arrives behind it.
    await page.route(`**${drive.base}/blocks/missing`, async (route) => {
      if (!first || !route.request().postDataJSON().hashes.includes(slow)) return route.continue();
      first = false;
      stalled.resolve();
      await go.promise;
      if (stop) return route.continue();
      await route.fulfill({ status: 507, json: { error: { code: "full", message: "The disk is full." } } });
    });
    await page.route(`**${drive.base}/commits`, async (route) => {
      await stalled.promise;
      await takeName(drive);
      if (!stop) {
        const failed = page.waitForResponse((response) => answered(response, 507, "/blocks/missing"));
        go.resolve();
        await (await failed).finished();
      }
      replaced = true;
      const answer = page.waitForResponse((response) => answered(response, 409, "/commits"));
      await route.continue();
      await (await answer).finished();
      refused.resolve();
    }, { times: 1 });
    try {
      const looked = page.waitForResponse((response) => replaced && answered(response, 200, "/stat") && new URL(response.url()).searchParams.get("id") === trip.id);
      await drop(page, [...notes(499), ["a.bin", 1], ["b.bin", 2]]);
      await refused.promise;
      await (await looked).finished();
      if (stop) {
        await button(page, "Stop").click();
        await expect(status(page)).toContainText("Stopped");
        go.resolve();
      } else {
        await expect(status(page)).toContainText("The disk is full.");
      }
      await button(page, stop ? "Continue" : "Try again").click();
      await expect(status(page)).toContainText("trip/sub", { timeout: 12_000 });
      expect(await drive.paths()).toEqual(REPLACED);
      await button(page, "Try again").click();
      await expect(status(page)).toContainText("Done", { timeout: 12_000 });
      expect((await drive.paths()).filter((path) => path.startsWith("trip/sub/"))).toHaveLength(501 + 1);
      expect(await drive.read("trip/saved/anchor")).toBe("original");
    } finally {
      go.resolve();
    }
  });
}
