import { createHash } from "node:crypto";
import { readFile, utimes, writeFile } from "node:fs/promises";
import { Drive, expect, link, test } from "./helpers.js";
import { disconnect } from "./offline.js";

test.use({ seed: "empty" });

const block = 4 << 20;
const shades = [32, 88, 152, 88, 224];

// A 24-bit BMP with two identical, non-adjacent blocks and a short last block.
function bitmap() {
  const bytes = Buffer.alloc(54 + 2048 * 3072 * 3);
  bytes.write("BM");
  bytes.writeUInt32LE(bytes.length, 2);
  bytes.writeUInt32LE(54, 10);
  bytes.writeUInt32LE(40, 14);
  bytes.writeUInt32LE(2048, 18);
  bytes.writeUInt32LE(3072, 22);
  bytes.writeUInt16LE(1, 26);
  bytes.writeUInt16LE(24, 28);
  shades.forEach((shade, i) => bytes.fill(shade, i * block || 54, Math.min(bytes.length, (i + 1) * block)));
  return bytes;
}

async function checkPicture(image, expected) {
  await expect(image).toHaveJSProperty("naturalWidth", 2048);
  await expect(image).toHaveJSProperty("naturalHeight", 3072);
  const pixels = await image.evaluate(async (img) => {
    await img.decode();
    const canvas = document.createElement("canvas");
    const ctx = canvas.getContext("2d");
    // Bitmap rows are stored bottom first. Sample one pixel from each block.
    return [100, 800, 1600, 2350, 2900].map((row) => {
      ctx.drawImage(img, 0, 3071 - row, 1, 1, 0, 0, 1, 1);
      return ctx.getImageData(0, 0, 1, 1).data[0];
    });
  });
  expect(pixels).toEqual(expected);
}

test("a disconnected repeated block resumes into a complete preview and download", async ({ page, client, signIn, problems }, info) => {
  const drive = await client.drive();
  await signIn();
  await page.goto(drive.url());
  const name = "Survey #2.bmp";
  const bytes = bitmap();
  const blocks = shades.map((_, i) => createHash("sha256").update(bytes.subarray(i * block, (i + 1) * block)).digest("hex"));
  const distinct = [...new Set(blocks)];
  const expected = distinct.slice().sort();
  const size = Buffer.alloc(8);
  size.writeBigUInt64BE(BigInt(bytes.length));
  const cid = createHash("sha256").update("bonito-content-1\n").update(size).update(blocks.join("")).digest("hex");
  const modified = new Date("2024-06-21T12:34:56Z");
  const upload = async (file) => {
    const path = info.outputPath(file);
    await writeFile(path, bytes);
    // Windows WebKit reads file times to whole seconds. Right on a second
    // boundary it can round consecutive slices differently and reject the file
    // as changed. Stay inside that same second on this platform.
    const mtime = process.platform === "win32" && info.project.name === "webkit" ? new Date(+modified + 500) : modified;
    await utimes(path, modified, mtime);
    await page.getByRole("button", { name: "New", exact: true }).click();
    const [chooser] = await Promise.all([page.waitForEvent("filechooser"), page.getByRole("menuitem", { name: "Upload files…" }).click()]);
    await chooser.setFiles(path);
    return page.getByRole("region", { name: "Uploads" }).getByRole("group", { name: file, exact: true });
  };

  const base = client.url + drive.base;
  const checks = [], puts = [], reads = [];
  let online = false, failed = 0, commits = 0;
  const outage = Promise.withResolvers(), commit = Promise.withResolvers();
  await page.route(base + "/blocks/*", async (route) => {
    const req = route.request();
    const hash = req.url().split("/").at(-1);
    if (hash === "missing") checks.push(...req.postDataJSON().hashes);
    if (req.method() === "PUT") {
      if (hash === blocks[1] && !online) {
        failed++;
        await outage.promise;
        return disconnect(route, problems);
      }
      puts.push(hash);
    }
    if (req.method() === "GET") {
      const interrupt = hash === blocks.at(-1) && !reads.includes(hash);
      reads.push(hash);
      if (interrupt) return disconnect(route, problems);
    }
    await route.continue();
  });
  await page.route(base + "/commits", async (route) => {
    commits++;
    await commit.promise;
    await route.continue();
  });

  const batch = await upload(name);
  const progress = batch.getByRole("progressbar");
  try {
    await expect(progress).toHaveJSProperty("max", bytes.length);
    await expect(progress).toHaveJSProperty("value", bytes.length - 2 * block);
    expect(failed).toBe(1);
    expect(commits).toBe(0);
    outage.resolve();
    await expect(batch).toContainText("Cannot reach the server", { timeout: 15_000 });
    expect(failed).toBeGreaterThan(1);
    expect(commits).toBe(0);
    expect(await drive.paths()).toEqual([]);
    expect(puts.slice().sort()).toEqual(expected.filter((hash) => hash !== blocks[1]));
    online = true;
    checks.length = 0;
    await batch.getByRole("button", { name: "Try again" }).click();
    await expect.poll(() => commits).toBe(1);
    // The DOM value property clamps excess bytes to max. Check the raw count too.
    await expect(progress).toHaveAttribute("value", String(bytes.length));
    await expect(progress).toHaveJSProperty("position", 1);
    expect(checks.sort()).toEqual(expected);
    expect(puts.slice().sort()).toEqual(expected);
  } finally {
    outage.resolve();
    commit.resolve();
  }
  await expect(batch).toContainText("Done");
  await expect(progress).toBeHidden();
  await page.getByRole("region", { name: "Uploads" }).getByRole("button", { name: "Close" }).click();
  const entry = await drive.stat(name);
  expect(entry).toMatchObject({ kind: "file", parent: "root", name, path: name, rev: 1, size: bytes.length, cid });
  expect(Date.parse(entry.mod_time)).toBe(modified.getTime());
  expect(await client.send("GET", drive.base + "/manifest?id=" + entry.id + "&rev=" + entry.rev)).toEqual({ entry, blocks });

  checks.length = 0;
  const copy = "Copy.bmp";
  await expect(await upload(copy)).toContainText("Done");
  expect(checks.sort()).toEqual(expected);
  expect(puts.slice().sort()).toEqual(expected);
  const second = await drive.stat(copy);
  expect(second.id).not.toBe(entry.id);
  expect(second).toMatchObject({ name: copy, path: copy, size: bytes.length, cid });
  expect(commits).toBe(2);

  await link(page, name).click();
  await checkPicture(page.locator(".picture img"), shades);
  await page.getByRole("button", { name: "More actions", exact: true }).click();
  const [download] = await Promise.all([page.waitForEvent("download"), page.getByRole("menuitem", { name: "Download", exact: true }).click()]);
  expect(download.suggestedFilename()).toBe(name);
  expect((await readFile(await download.path())).equals(bytes)).toBe(true);
  expect(reads).toEqual([]);

  // Draft comparison reads the original through its manifest, unlike the file viewer.
  const { id } = await client.send("POST", drive.base + "/drafts", { name: "Change contrast" });
  const draft = new Drive(client, id, "Change contrast");
  await draft.write(name, Buffer.from(bytes).fill(64, 54, block));
  await page.goto(drive.url(id, "drafts"));
  await checkPicture(page.getByRole("img", { name: "Before: " + name }), shades);
  await checkPicture(page.getByRole("img", { name: "After: " + name }), [64, ...shades.slice(1)]);
  expect(reads).toEqual([...distinct, blocks.at(-1)]);
});
