import { expect, showFileMode, test } from "./helpers.js";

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

  test("pictures, sound, PDF, empty, binary", async ({ page }) => {
    await show(page, "Media/marsh%20at%20dawn.png");
    await expect(page.getByText("640 × 420")).toBeVisible();
    await show(page, "Media/station%204.jpg");
    await expect(page.getByText("640 × 420")).toBeVisible();
    await show(page, "Media/bittern%20call.wav");
    await expect.poll(() => page.locator("audio").evaluate((audio) => audio.duration)).toBeCloseTo(1, 1);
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
