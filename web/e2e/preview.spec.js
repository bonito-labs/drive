import { readFile } from "node:fs/promises";
import { expect, showFileMode, test } from "./helpers.js";

// The Windows WebKit build can advertise WAV support while rejecting even
// an in-memory PCM file. Probe the decoder without involving the drive.
async function canPlayWav(page, browserName) {
  if (browserName !== "webkit" || process.platform !== "win32") return true;
  return page.evaluate((samples) => new Promise((resolve, reject) => {
    const player = new Audio();
    const url = URL.createObjectURL(new Blob([Uint8Array.from(samples)], { type: "audio/wav" }));
    player.onloadedmetadata = () => { URL.revokeObjectURL(url); resolve(true); };
    player.onerror = () => {
      URL.revokeObjectURL(url);
      if (player.error.code === MediaError.MEDIA_ERR_SRC_NOT_SUPPORTED) resolve(false);
      else reject(new Error("WAV capability check failed with media error " + player.error.code));
    };
    player.preload = "metadata";
    player.src = url;
  }), [...silentWav(1)]);
}

async function downloadInstead(page, name) {
  await expect(page.getByRole("heading", { name: "This file did not play" })).toBeVisible();
  const [download] = await Promise.all([
    page.waitForEvent("download"),
    page.getByRole("link", { name: /^Download / }).click(),
  ]);
  expect(download.suggestedFilename()).toBe(name);
  return readFile(await download.path());
}

test.describe("previews", () => {
  let base;
  const left = [];
  test.beforeEach(async ({ page, context, client, server, signIn }) => {
    await signIn();
    const { id } = await client.send("GET", "/v1/drives/Field%20notes");
    base = `${server.url}/files/${id}/`;
    left.length = 0;
    context.on("request", (request) => /^(data|blob|about):/.test(request.url()) || request.url().startsWith(`${server.url}/`) || left.push(request.url()));
  });
  const show = (page, path) => page.goto(base + path);

  test("markdown, CSV, code and a long log", async ({ page }) => {
    await show(page, "README.md");
    await expect(page.locator(".prose h1")).toHaveText("Field notes");
    await expect(page.locator(".prose table")).toBeVisible();
    await showFileMode(page, "Source");
    await expect(page.locator(".code")).toContainText("## How we work");

    await show(page, "Surveys/2026/readings.csv");
    await expect(page.locator(".sheet th")).toContainText(["date", "station", "temperature_c"]);
    await expect(page.getByText("200 rows")).toBeVisible();

    await show(page, "Scripts/upload.go");
    await expect(page.locator(".code")).toContainText('fmt.Printf("uploading station %d\\n", station)');

    await show(page, "Logs/sync.log");
    await expect(page.locator(".code .line")).toHaveCount(5000);
    await page.locator(".code .line").last().scrollIntoViewIfNeeded();
    await expect(page.locator(".code .line").last()).toContainText("sent=4999");
  });

  test("pictures, sound, PDF, empty, binary", async ({ page, browserName }) => {
    await show(page, "Media/marsh%20at%20dawn.png");
    await expect(page.getByText("640 × 420")).toBeVisible();
    await show(page, "Media/station%204.jpg");
    await expect(page.getByText("640 × 420")).toBeVisible();
    await show(page, "Media/bittern%20call.wav");
    if (await canPlayWav(page, browserName)) {
      await expect.poll(() => page.locator("audio").evaluate((audio) => audio.duration)).toBeCloseTo(1, 1);
    } else {
      const file = await downloadInstead(page, "bittern call.wav");
      expect(file.subarray(0, 4).toString()).toBe("RIFF");
      expect(file.readUInt32LE(4)).toBe(file.length - 8);
    }
    await show(page, "Permits/site%20permit.pdf");
    await expect(page.locator("iframe.page")).toBeVisible();
    await page.waitForLoadState("networkidle").catch(() => {});
    await show(page, "Logs/empty.log");
    await expect(page.getByRole("heading", { name: "This file is empty" })).toBeVisible();
    await show(page, "Exports/station.bin");
    await expect(page.getByRole("heading", { name: "No preview for this kind of file" })).toBeVisible();
    const [download] = await Promise.all([page.waitForEvent("download"), page.getByRole("link", { name: /Download/ }).click()]);
    expect(download.suggestedFilename()).toBe("station.bin");
  });

  test("SVG and HTML that try to run script", async ({ page, server, problems }) => {
    // The browser reports each script and picture the sandbox stopped.
    problems.allow(/Blocked script execution/, /sandbox/i, /img-src/);
    await show(page, "Media/map.svg");
    await expect(page.locator(".picture img")).toBeVisible();
    await show(page, "Exports/summary.html");
    await expect(page.frameLocator("iframe.page").getByRole("heading", { name: "Season summary" })).toBeVisible();
    await expect(page).toHaveTitle("summary.html - Bonito Drive");
    await showFileMode(page, "Source");
    await expect(page.locator(".code")).toContainText("<script>");

    // Opened on their own, as a link from elsewhere would.
    for (const path of ["Media/map.svg", "Exports/summary.html"]) {
      const file = base.replace("/files/", "/v1/drives/").replace(/\/$/, "/files/") + path;
      // From a sandboxed page WebKit would count the next visit as another site's and send no cookie.
      await page.goto(server.url);
      await page.goto(file);
      await page.waitForTimeout(200);
      expect(await page.title()).not.toBe("owned");
    }
    expect(left).toEqual([]);
  });

  test("UTF-16 text and hostile markdown", async ({ page, client }) => {
    const drive = await client.drive();
    await drive.write("wide.txt", new Uint8Array(Buffer.from("﻿héllo wörld\n", "utf16le")));
    await drive.write("bad.md", "[x](javascript:alert(1)) <script>document.title='owned'</script> ![r](http://example.com/a.png)\n");
    await page.goto(drive.url("wide.txt"));
    await expect(page.locator(".code")).toContainText("héllo wörld");
    await page.goto(drive.url("bad.md"));
    await expect(page.locator(".prose")).toContainText("x");
    await expect(page.locator(".prose a[href^=javascript], .prose script, .prose img[src^=http]")).toHaveCount(0);
    await expect(page).toHaveTitle("bad.md - Bonito Drive");
    expect(left).toEqual([]);
  });
});

test("a long table keeps its header and row count in view", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "parts.csv": `name,count\n${Array.from({ length: 200 }, (_, i) => `Part ${i},${i}`).join("\n")}\n` });
  await signIn();
  await page.goto(drive.url("parts.csv"));
  const header = page.getByRole("columnheader", { name: "name" });
  const { y } = await header.boundingBox();
  await page.getByRole("cell", { name: "Part 199", exact: true }).scrollIntoViewIfNeeded();
  expect((await header.boundingBox()).y).toBeCloseTo(y, 0);
  await expect(page.getByText("200 rows")).toBeInViewport();
});

test("the edge of a table fades only while there are more columns", async ({ page, client, signIn }) => {
  const names = Array.from({ length: 40 }, (_, i) => `column ${i}`).join(",");
  const drive = await client.drive({ "wide.csv": `${names}\n${names}\n`, "small.csv": "a,b\n1,2\n" });
  await signIn();
  const sheet = page.locator(".sheet");
  const fade = () => sheet.evaluate((el) => getComputedStyle(el).getPropertyValue("--more-columns"));
  await page.goto(drive.url("wide.csv"));
  await expect(sheet).toBeVisible();
  test.skip(!await page.evaluate(() => CSS.supports("animation-timeline: scroll()")), "no scroll-driven animations");
  await expect.poll(fade).toBe("40px");
  await sheet.evaluate((el) => { el.scrollLeft = el.scrollWidth; });
  await expect.poll(fade).toBe("0px");
  await page.goto(drive.url("small.csv"));
  await expect(page.getByRole("columnheader", { name: "a", exact: true })).toBeVisible();
  await expect.poll(fade).toBe("0px");
});

test("the first column of a wide table stays while the others scroll", async ({ page, client, signIn }) => {
  const names = Array.from({ length: 40 }, (_, i) => `column ${i}`).join(",");
  const drive = await client.drive({ "wide.csv": `${names}\n${names.replaceAll("column", "cell")}\n` });
  await signIn();
  await page.goto(drive.url("wide.csv"));
  const cells = [page.getByRole("columnheader", { name: "column 0", exact: true }), page.getByRole("cell", { name: "cell 0", exact: true })];
  await expect(cells[1]).toBeVisible();
  const before = await Promise.all(cells.map((cell) => cell.boundingBox()));
  await page.locator(".sheet").evaluate((el) => { el.scrollLeft = 900; });
  expect(await Promise.all(cells.map((cell) => cell.boundingBox()))).toEqual(before);
  for (const cell of cells) {
    expect(await cell.evaluate((el) => {
      const { x, y } = el.getBoundingClientRect();
      return document.elementFromPoint(x + 20, y + 10) === el;
    })).toBe(true);
  }
});

function silentWav(seconds) {
  const rate = 3000, samples = rate * seconds;
  const wav = Buffer.alloc(44 + samples, 128);
  wav.write("RIFF", 0); wav.writeUInt32LE(36 + samples, 4); wav.write("WAVEfmt ", 8); wav.writeUInt32LE(16, 16);
  wav.writeUInt16LE(1, 20); wav.writeUInt16LE(1, 22); wav.writeUInt32LE(rate, 24); wav.writeUInt32LE(rate, 28);
  wav.writeUInt16LE(1, 32); wav.writeUInt16LE(8, 34); wav.write("data", 36); wav.writeUInt32LE(samples, 40);
  return wav;
}

test("a sound plays, moves and mutes from its own controls or downloads when unsupported", async ({ page, client, signIn, browserName }) => {
  const wav = silentWav(20);
  const drive = await client.drive({ "beep.wav": wav });
  await signIn();
  await page.goto(drive.url("beep.wav"));
  if (!await canPlayWav(page, browserName)) {
    const bytes = await downloadInstead(page, "beep.wav");
    expect(bytes.equals(wav)).toBe(true);
    return;
  }
  const player = page.getByRole("group", { name: "beep.wav" });
  const position = player.getByRole("slider", { name: "Position" });
  await expect(position).toHaveAttribute("aria-valuetext", "0:00 of 0:20");
  await player.getByRole("button", { name: "Play" }).click();
  await expect.poll(async () => Number(await position.inputValue())).toBeGreaterThan(0);
  await player.getByRole("button", { name: "Pause" }).press("Enter");
  await expect(player.getByRole("button", { name: "Play" })).toBeFocused();
  await position.fill("10");
  await expect(position).toHaveAttribute("aria-valuetext", "0:10 of 0:20");
  expect(await player.locator("audio").evaluate((audio) => audio.currentTime)).toBeCloseTo(10, 0);
  await player.getByRole("button", { name: "Mute", exact: true }).click();
  await expect(player.getByRole("button", { name: "Unmute" })).toBeVisible();
});

test("the edge of a table in a note fades only while there are more columns", async ({ page, client, signIn }) => {
  const line = (word, n) => `|${Array.from({ length: n }, (_, i) => `${word}${i}`).join("|")}|\n`;
  const table = (n) => line("heading", n) + `|${"-|".repeat(n)}\n` + line("cell", n);
  const drive = await client.drive({ "note.md": `${table(30)}\n${table(2)}` });
  await signIn();
  await page.goto(drive.url("note.md"));
  const [wide, small] = [page.locator(".md-table").first(), page.locator(".md-table").last()];
  const fade = (box) => box.evaluate((el) => getComputedStyle(el).getPropertyValue("--more-columns"));
  await expect(wide).toBeVisible();
  test.skip(!await page.evaluate(() => CSS.supports("animation-timeline: scroll()")), "no scroll-driven animations");
  await expect.poll(() => fade(wide)).toBe("40px");
  expect(await fade(small)).toBe("0px");
  await wide.evaluate((el) => el.scrollTo(el.scrollWidth, 0));
  await expect.poll(() => fade(wide)).toBe("0px");
});
