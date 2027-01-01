import { dialog, expect, link, test, toast } from "./helpers.js";
import { createHash, randomBytes } from "node:crypto";
import { writeFile } from "node:fs/promises";

const file = (name, text) => ({ name, mimeType: "text/plain", buffer: Buffer.from(text) });

async function choose(page, files) {
  await page.getByRole("button", { name: "New", exact: true }).click();
  const [chooser] = await Promise.all([page.waitForEvent("filechooser"), page.getByRole("menuitem", { name: "Upload files…" }).click()]);
  await chooser.setFiles(files);
}

const panel = (page) => page.getByRole("region", { name: "Uploads" });

test("an empty drive says how to fill it", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "sub/": "" });
  await signIn();
  await page.goto(drive.url("sub"));
  await expect(page.getByText("Drop files or folders here.", { exact: true })).toBeVisible();
  await expect(page.getByRole("link", { name: "Try the demo" })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Connect an agent" })).toHaveCount(0);
  const empty = await client.drive({});
  await page.goto(empty.url());
  await expect(page.getByText("Drop files or folders here. An agent you connect can add files too.")).toBeVisible();
  await page.getByRole("link", { name: "Try the demo" }).click();
  await page.getByRole("link", { name: "Back to your drive" }).click();
  await expect(page).toHaveURL(empty.url());
  await page.getByRole("button", { name: "Connect an agent" }).click();
  await expect(dialog(page).getByRole("heading", { name: "Connect an agent" })).toBeVisible();
});

test.describe("uploading", () => {
  let drive;
  test.beforeEach(async ({ page, client, signIn }) => {
    drive = await client.drive({ "keep.txt": "old" });
    await signIn();
    await page.goto(drive.url());
    await expect(link(page, "keep.txt")).toBeVisible();
  });

  test("files from the chooser", async ({ page }) => {
    await choose(page, [file("one.txt", "1"), file("two.md", "# two")]);
    await expect(link(page, "two.md")).toBeVisible();
    await expect(panel(page)).toContainText("Done");
    expect(await drive.read("one.txt")).toBe("1");
  });

  test("a file dropped beside the list goes into the folder, and elsewhere it does nothing", async ({ page, browserName }) => {
    if (browserName === "webkit") await page.evaluate(() => { DataTransferItem.prototype.webkitGetAsEntry = undefined; });
    const data = await page.evaluateHandle(() => {
      const transfer = new DataTransfer();
      transfer.items.add(new File(["dropped"], "beside.txt"));
      return transfer;
    });
    // The browser opens the file in place of the page unless both events are taken.
    const taken = (target) => target.evaluate((el, dataTransfer) => ["dragover", "drop"].map((type) =>
      !el.dispatchEvent(new DragEvent(type, { bubbles: true, cancelable: true, dataTransfer }))), data);
    expect(await taken(page.locator(".side"))).toEqual([true, true]);
    await expect(page.getByRole("region", { name: "Uploads" })).toHaveCount(0);
    await page.locator(".split-detail").dispatchEvent("dragover", { dataTransfer: data });
    await expect(page.locator("section.folder")).toHaveClass(/drop/);
    expect(await taken(page.locator(".split-detail"))).toEqual([true, true]);
    await expect(link(page, "beside.txt")).toBeVisible();
    expect(await drive.read("beside.txt")).toBe("dropped");
  });

  test("dropped files", async ({ page, browserName }) => {
    // WebKit gives a script's own DataTransfer entries that cannot be read.
    if (browserName === "webkit") await page.evaluate(() => { DataTransferItem.prototype.webkitGetAsEntry = undefined; });
    const data = await page.evaluateHandle(() => {
      const transfer = new DataTransfer();
      transfer.items.add(new File(["dropped"], "dropped.txt"));
      transfer.items.add(new File([""], ".DS_Store"));
      return transfer;
    });
    await page.locator("section.folder").dispatchEvent("dragover", { dataTransfer: data });
    await expect(page.locator("section.folder")).toHaveClass(/\bdrop\b/);
    expect(await page.locator("section.folder").evaluate((el) => Number(getComputedStyle(el, "::after").zIndex) > Number(getComputedStyle(el.querySelector(".columns")).zIndex))).toBe(true);
    await page.locator("section.folder").dispatchEvent("drop", { dataTransfer: data });
    await expect(link(page, "dropped.txt")).toBeVisible();
    await expect(toast(page, "Left out 1 item")).toBeVisible();
    expect(await drive.paths()).toEqual(["dropped.txt", "keep.txt"]);
  });

  // A script cannot make a DataTransfer that holds a folder, so the drop event carries stand-ins
  // for the entries a browser would give.
  test("a dropped folder", async ({ page }) => {
    await page.locator("section.folder").evaluate((section) => {
      const fileEntry = (name) => ({ name, isFile: true, file: (ok) => ok(new File([name], name)) });
      const folder = (name, children) => ({
        name, isFile: false,
        createReader: () => {
          let left = children;
          return { readEntries: (ok) => { ok(left); left = []; } };
        },
      });
      const tree = folder("trip", [fileEntry("notes.txt"), folder("photos", [fileEntry("a.txt")]), folder("empty", []), folder("node_modules", [fileEntry("x.js")])]);
      const event = new Event("drop", { bubbles: true, cancelable: true });
      Object.defineProperty(event, "dataTransfer", { value: { types: ["Files"], items: [{ kind: "file", webkitGetAsEntry: () => tree }] } });
      section.dispatchEvent(event);
    });
    await expect(link(page, "trip")).toBeVisible();
    await expect(panel(page)).toContainText("Done");
    expect(await drive.paths()).toEqual(["keep.txt", "trip/", "trip/empty/", "trip/notes.txt", "trip/photos/", "trip/photos/a.txt"]);
  });

  for (const [answer, paths, content, said] of [
    ["Replace", ["keep.txt"], "new", "Done"],
    ["Keep both", ["keep 2.txt", "keep.txt"], "old", "Done"],
    ["Skip", ["keep.txt"], "old", "Skipped"],
  ]) {
    test(`a name that is taken: ${answer}`, async ({ page }) => {
      await choose(page, [file("keep.txt", "new")]);
      await dialog(page).getByRole("button", { name: answer }).click();
      await expect(panel(page)).toContainText(said);
      expect(await drive.paths()).toEqual(paths);
      expect(await drive.read("keep.txt")).toBe(content);
    });
  }

  test("300 small files", async ({ page }) => {
    const started = Date.now();
    await choose(page, Array.from({ length: 300 }, (_, i) => file(`small-${i}.txt`, `file ${i}`)));
    await expect(panel(page)).toContainText("Done", { timeout: 20_000 });
    console.log(`300 files in ${Date.now() - started} ms`);
    await expect(page.getByRole("grid")).toHaveAttribute("aria-rowcount", "302");
    expect((await drive.paths()).length).toBe(301);
  });

  test("a 30 MB file, stopped and continued", async ({ page }, info) => {
    const bytes = randomBytes(30 << 20);
    const path = info.outputPath("big.bin");
    await writeFile(path, bytes);
    let held = true;
    await page.route("**/blocks/*", async (route) => {
      if (route.request().method() === "PUT" && held) await new Promise((ok) => setTimeout(ok, 700));
      await route.continue().catch(() => {});
    });
    const started = Date.now();
    await choose(page, path);
    await panel(page).getByRole("button", { name: "Stop" }).click();
    await expect(panel(page)).toContainText("Stopped");
    held = false;
    await panel(page).getByRole("button", { name: "Continue" }).click();
    await expect(panel(page)).toContainText("Done", { timeout: 20_000 });
    console.log(`30 MB in ${Date.now() - started} ms`);
    const stored = await drive.client.send("GET", `${drive.base}/manifest?id=${(await drive.stat("big.bin")).id}`);
    const want = [];
    for (let at = 0; at < bytes.length; at += 4 << 20) want.push(createHash("sha256").update(bytes.subarray(at, at + (4 << 20))).digest("hex"));
    expect(stored.blocks).toEqual(want);
  });

  test("a lost connection, then try again", async ({ page, problems }) => {
    problems.allow(/Failed to load resource|access control checks|Blocked by Web Inspector/);
    await page.route("**/commits", (route) => route.abort("connectionfailed"));
    await choose(page, [file("late.txt", "made it")]);
    await expect(panel(page)).toContainText("Cannot reach the server", { timeout: 15_000 });
    await page.unroute("**/commits");
    await panel(page).getByRole("button", { name: "Try again" }).click();
    await expect(panel(page)).toContainText("Done");
    await expect(link(page, "late.txt")).toBeVisible();
    expect(await drive.read("late.txt")).toBe("made it");
  });
});
