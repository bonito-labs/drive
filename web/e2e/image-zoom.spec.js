import { expect, link, test } from "./helpers.js";

async function makePNG(page, width, height) {
  const data = await page.evaluate(([w, h]) => {
    const canvas = document.createElement("canvas");
    canvas.width = w;
    canvas.height = h;
    const ctx = canvas.getContext("2d");
    ctx.fillStyle = "#2268c4";
    ctx.fillRect(0, 0, w, h);
    ctx.fillStyle = "#d86833";
    ctx.fillRect(w / 2, 0, w / 2, h);
    return canvas.toDataURL().split(",")[1];
  }, [width, height]);
  return Buffer.from(data, "base64");
}

function makeSVG(width, height) {
  return `<svg xmlns="http://www.w3.org/2000/svg" width="${width}" height="${height}">
    <rect width="100%" height="100%" fill="#2268c4"/>
    <circle cx="50%" cy="50%" r="25%" fill="#d86833"/>
  </svg>`;
}

async function parseTransform(img) {
  return img.evaluate((el) => {
    const raw = el.style.transform || "";
    const m = /scale\(([-0-9.eE]+)\)\s*translate\(([-0-9.eE]+)px(?:,\s*([-0-9.eE]+)px)?\)/.exec(raw);
    return m ? { raw, scale: Number(m[1]), x: Number(m[2]), y: Number(m[3] ?? 0) } : { raw, scale: 1, x: 0, y: 0 };
  });
}

async function setTheme(page, theme) {
  await page.evaluate((t) => {
    document.documentElement.dataset.theme = t;
  }, theme);
}

test.describe("image zoom inspection", () => {
  test.beforeEach(async ({ signIn }) => {
    await signIn();
  });

  test("preserves simple fitted preview until zoomed, keeps URL/dimensions/Original, and writes no data", async ({ page, client }) => {
    const drive = await client.drive();
    await drive.write("large.png", await makePNG(page, 2400, 1600));
    const writes = [];
    page.on("request", (req) => {
      if (!["GET", "HEAD"].includes(req.method()) && req.url().includes("/v1/drives/")) writes.push(`${req.method()} ${req.url()}`);
    });

    await page.setViewportSize({ width: 1200, height: 800 });
    await page.goto(drive.url("large.png"));

    const stage = page.locator(".picture-stage");
    const img = page.locator(".picture img");
    await expect(img).toHaveJSProperty("naturalWidth", 2400);
    await expect(page.getByText("2400 × 1600")).toBeVisible();
    await expect(stage).toHaveAttribute("data-mode", "fit");
    expect((await parseTransform(img)).raw).toBe("");
    expect(await stage.evaluate((el) => el.style.userSelect)).toBe("");

    const original = page.getByRole("link", { name: "Original" });
    await expect(original).toBeVisible();
    const imgSrc = await img.getAttribute("src");
    const origHref = await original.getAttribute("href");
    expect(origHref).toBe(imgSrc);
    expect(await original.getAttribute("target")).toBe("_blank");

    const zoomOut = page.getByRole("button", { name: "Zoom out" });
    const zoomIn = page.getByRole("button", { name: "Zoom in" });
    const fitBtn = page.getByRole("button", { name: "Fit", exact: true });
    const actualBtn = page.getByRole("button", { name: "Actual size", exact: true });
    const scaleReadout = page.getByLabel("Current scale");

    await expect(zoomOut).toBeDisabled();
    await expect(zoomIn).toBeEnabled();
    await expect(fitBtn).toHaveAttribute("aria-pressed", "true");
    await expect(actualBtn).toHaveAttribute("aria-pressed", "false");
    const fitPct = parseInt(await scaleReadout.textContent(), 10);
    expect(fitPct).toBeGreaterThan(0);
    expect(fitPct).toBeLessThan(100);

    // Ensure the image fits cleanly inside the stage with no overflow.
    const boxCheck = await Promise.all([stage.boundingBox(), img.boundingBox()]);
    expect(boxCheck[1].width).toBeLessThanOrEqual(boxCheck[0].width + 1);
    expect(boxCheck[1].height).toBeLessThanOrEqual(boxCheck[0].height + 1);

    // Activate 100% actual pixels.
    await actualBtn.click();
    await expect(stage).toHaveAttribute("data-mode", "zoom");
    await expect(scaleReadout).toHaveText("100%");
    await expect(actualBtn).toHaveAttribute("aria-pressed", "true");
    await expect(fitBtn).toHaveAttribute("aria-pressed", "false");
    await expect(zoomOut).toBeEnabled();
    await expect.poll(() => parseTransform(img)).toMatchObject({ scale: 1, x: 0, y: 0 });
    await expect(img).toHaveCSS("width", "2400px");
    await expect(img).toHaveCSS("height", "1600px");

    // Zoom in further, then back out to fit.
    await zoomIn.click();
    await expect(scaleReadout).toHaveText("125%");
    await expect.poll(() => parseTransform(img)).toMatchObject({ scale: 1.25 });

    await fitBtn.click();
    await expect(stage).toHaveAttribute("data-mode", "fit");
    expect((await parseTransform(img)).raw).toBe("");
    await expect(zoomOut).toBeDisabled();
    expect(writes).toEqual([]);
  });

  test("handles drag clamping, wheel pan, Alt+wheel zoom, Ctrl+wheel passthrough, and double-click", async ({ page, client }) => {
    const drive = await client.drive();
    await drive.write("wide.png", await makePNG(page, 3000, 1200));
    await page.setViewportSize({ width: 1200, height: 800 });
    await page.goto(drive.url("wide.png"));

    const stage = page.locator(".picture-stage");
    const img = page.locator(".picture img");
    const scaleReadout = page.getByLabel("Current scale");
    await expect(page.getByText("3000 × 1200")).toBeVisible();

    // Double-click zooms in to 100%.
    const stageBox = await stage.boundingBox();
    await page.mouse.dblclick(stageBox.x + stageBox.width / 2, stageBox.y + stageBox.height / 2);
    await expect(stage).toHaveAttribute("data-mode", "zoom");
    await expect(scaleReadout).toHaveText("100%");

    // Drag far to the right and verify x is clamped at the image edge (no void).
    const startX = stageBox.x + stageBox.width / 2;
    const startY = stageBox.y + stageBox.height / 2;
    await page.mouse.move(startX, startY);
    await page.mouse.down();
    await page.mouse.move(startX + 2000, startY, { steps: 5 });
    await page.mouse.up();

    const maxPan = await stage.evaluate((el) => {
      const style = getComputedStyle(el);
      const innerW = el.clientWidth - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight);
      return (3000 - innerW) / 2;
    });
    await expect.poll(async () => (await parseTransform(img)).x).toBeCloseTo(maxPan, 0);

    // Drag slightly left to pan back inside.
    await page.mouse.move(startX, startY);
    await page.mouse.down();
    await page.mouse.move(startX - 100, startY, { steps: 3 });
    await page.mouse.up();
    await expect.poll(async () => (await parseTransform(img)).x).toBeCloseTo(maxPan - 100, 0);

    // Ctrl+wheel must NOT be prevented (preserve browser zoom).
    const ctrlPrevented = await stage.evaluate((el) => {
      const ev = new WheelEvent("wheel", { deltaY: -120, ctrlKey: true, cancelable: true, bubbles: true });
      el.dispatchEvent(ev);
      return ev.defaultPrevented;
    });
    expect(ctrlPrevented).toBe(false);

    // Plain wheel pans when zoomed and prevents default scrolling.
    const beforeWheel = await parseTransform(img);
    const plainPrevented = await stage.evaluate((el) => {
      const ev = new WheelEvent("wheel", { deltaX: 80, deltaY: 0, cancelable: true, bubbles: true });
      el.dispatchEvent(ev);
      return ev.defaultPrevented;
    });
    expect(plainPrevented).toBe(true);
    await expect.poll(async () => (await parseTransform(img)).x).toBeLessThan(beforeWheel.x);

    // Alt+wheel zooms toward cursor.
    const beforeAlt = (await parseTransform(img)).scale;
    const altPrevented = await stage.evaluate((el) => {
      const rect = el.getBoundingClientRect();
      const ev = new WheelEvent("wheel", {
        deltaY: -120,
        altKey: true,
        clientX: rect.left + rect.width * 0.75,
        clientY: rect.top + rect.height * 0.5,
        cancelable: true,
        bubbles: true,
      });
      el.dispatchEvent(ev);
      return ev.defaultPrevented;
    });
    expect(altPrevented).toBe(true);
    await expect.poll(async () => (await parseTransform(img)).scale).toBeGreaterThan(beforeAlt);

    // Double-click again resets to fit.
    await page.mouse.dblclick(startX, startY);
    await expect(stage).toHaveAttribute("data-mode", "fit");
    expect((await parseTransform(img)).raw).toBe("");
  });

  test("handles multiple aspect ratios including small image, wide panorama, tall strip, and square", async ({ page, client }) => {
    const drive = await client.drive();
    await drive.write("small.png", await makePNG(page, 240, 160));
    await drive.write("panorama.png", await makePNG(page, 4000, 400));
    await drive.write("tall.png", await makePNG(page, 400, 3200));
    await drive.write("square.png", await makePNG(page, 1200, 1200));
    await page.setViewportSize({ width: 1200, height: 800 });

    // Small image fits at 100% (never upscaled initially) and can zoom in.
    await page.goto(drive.url("small.png"));
    const stage = page.locator(".picture-stage");
    const img = page.locator(".picture img");
    const scaleReadout = page.getByLabel("Current scale");
    await expect(page.getByText("240 × 160")).toBeVisible();
    await expect(scaleReadout).toHaveText("100%");
    await expect(stage).toHaveAttribute("data-mode", "fit");
    await page.getByRole("button", { name: "Zoom in" }).click();
    await expect(scaleReadout).toHaveText("125%");
    await expect(stage).toHaveAttribute("data-mode", "zoom");

    // Wide panorama: at 100%, pans horizontally while remaining centered vertically (y === 0).
    await page.goto(drive.url("panorama.png"));
    await expect(page.getByText("4000 × 400")).toBeVisible();
    await page.getByRole("button", { name: "Actual size", exact: true }).click();
    await stage.focus();
    await page.keyboard.press("ArrowRight");
    await page.keyboard.press("ArrowDown");
    await expect.poll(async () => (await parseTransform(img)).x).toBeLessThan(0);
    await expect.poll(() => parseTransform(img)).toMatchObject({ scale: 1, y: 0 });

    // Tall strip: at 100%, pans vertically while remaining centered horizontally (x === 0).
    await page.goto(drive.url("tall.png"));
    await expect(page.getByText("400 × 3200")).toBeVisible();
    await page.getByRole("button", { name: "Actual size", exact: true }).click();
    await stage.focus();
    await page.keyboard.press("ArrowRight");
    await page.keyboard.press("ArrowDown");
    await expect.poll(async () => (await parseTransform(img)).y).toBeLessThan(0);
    await expect.poll(() => parseTransform(img)).toMatchObject({ scale: 1, x: 0 });

    // Square image: fits cleanly inside 640×400 too.
    await page.setViewportSize({ width: 640, height: 400 });
    await page.goto(drive.url("square.png"));
    await expect(page.getByText("1200 × 1200")).toBeVisible();
    await expect(stage).toHaveAttribute("data-mode", "fit");
    const [sb, ib] = await Promise.all([stage.boundingBox(), img.boundingBox()]);
    expect(ib.width).toBeLessThanOrEqual(sb.width + 1);
    expect(ib.height).toBeLessThanOrEqual(sb.height + 1);
  });

  test("renders SVG as img and supports zooming large and small SVGs", async ({ page, client }) => {
    const drive = await client.drive();
    await drive.write("diagram.svg", makeSVG(2400, 1600));
    await drive.write("icon.svg", makeSVG(64, 64));
    await page.setViewportSize({ width: 1200, height: 800 });

    await page.goto(drive.url("diagram.svg"));
    await expect(page.locator(".picture img")).toBeVisible();
    await expect(page.locator(".picture-stage svg, .picture object, .picture embed")).toHaveCount(0);
    await expect(page).toHaveTitle("diagram.svg - Bonito Drive");
    await expect(page.getByText("2400 × 1600")).toBeVisible();
    await page.getByRole("button", { name: "Actual size", exact: true }).click();
    await expect(page.getByLabel("Current scale")).toHaveText("100%");
    await expect.poll(() => parseTransform(page.locator(".picture img"))).toMatchObject({ scale: 1 });

    await page.goto(drive.url("icon.svg"));
    await expect(page.getByText("64 × 64")).toBeVisible();
    await expect(page.getByLabel("Current scale")).toHaveText("100%");
    await page.getByRole("button", { name: "Zoom in" }).click();
    await expect(page.getByLabel("Current scale")).toHaveText("125%");
    await expect.poll(() => parseTransform(page.locator(".picture img"))).toMatchObject({ scale: 1.25 });
  });

  test("an SVG without its own size grows when zoomed in, also after the window changes", async ({ page, client }) => {
    const drive = await client.drive();
    await drive.write("logo.svg", '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 400 100"><rect width="400" height="100" fill="#2268c4"/></svg>');
    await page.setViewportSize({ width: 1200, height: 800 });
    await page.goto(drive.url("logo.svg"));
    const img = page.locator(".picture img");
    const width = () => img.evaluate((el) => el.getBoundingClientRect().width);
    for (const size of [{ width: 1200, height: 800 }, { width: 900, height: 700 }]) {
      await page.setViewportSize(size);
      const stage = await page.locator(".picture-stage").evaluate((el) => el.clientWidth);
      await expect.poll(width).toBe(stage);
      await expect(page.getByLabel("Current scale")).toHaveText("100%");
      await page.getByRole("button", { name: "Zoom in" }).click();
      await expect(page.getByLabel("Current scale")).toHaveText("125%");
      await expect.poll(async () => Math.round(await width())).toBe(Math.round(stage * 1.25));
    }
    await page.getByRole("button", { name: "Fit", exact: true }).click();
    await expect(page.getByText("300 × 75")).toHaveCount(0);
  });

  test("keeps split pane compact in both themes at 640x400 and 1200x800 and fits on resize", async ({ page, client }) => {
    const drive = await client.drive();
    await drive.write("photo.png", await makePNG(page, 2400, 1600));
    await drive.write("notes.txt", "hello world\n");

    await page.setViewportSize({ width: 1200, height: 800 });
    await page.goto(drive.url());
    await link(page, "photo.png").click();
    await expect(page.getByText("2400 × 1600")).toBeVisible();

    await setTheme(page, "dark");

    // Zoom in, then resize to 640×400 -> must reset to fit cleanly without clipping.
    const stage = page.locator(".picture-stage");
    await page.getByRole("button", { name: "Actual size", exact: true }).click();
    await expect(stage).toHaveAttribute("data-mode", "zoom");

    await page.setViewportSize({ width: 640, height: 400 });
    await expect(stage).toHaveAttribute("data-mode", "fit");
    expect((await parseTransform(page.locator(".picture img"))).raw).toBe("");

    // Every control button in the bar fits within the detail pane bounds.
    const bar = page.locator(".picture-bar");
    const pane = page.locator(".split-detail");
    const [barBox, paneBox] = await Promise.all([bar.boundingBox(), pane.boundingBox()]);
    expect(barBox.x + barBox.width).toBeLessThanOrEqual(paneBox.x + paneBox.width + 1);
    expect(barBox.y + barBox.height).toBeLessThanOrEqual(paneBox.y + paneBox.height + 1);
    for (const btn of await bar.locator("button, a").all()) {
      const box = await btn.boundingBox();
      expect(box.width).toBeGreaterThan(0);
      expect(box.height).toBeGreaterThan(0);
      expect(box.x + box.width).toBeLessThanOrEqual(paneBox.x + paneBox.width + 1);
    }
    await setTheme(page, "light");

    // Switch to text file and back: clean state, fitted.
    await link(page, "notes.txt").click();
    await expect(page.locator(".code")).toContainText("hello world");
    await link(page, "photo.png").click();
    await expect(stage).toHaveAttribute("data-mode", "fit");
  });

  test("preserves Quick Look navigation when fitted, pans when zoomed, and resets on switch", async ({ page, client }) => {
    const drive = await client.drive();
    await drive.write("a-first.png", await makePNG(page, 2400, 1600));
    await drive.write("b-second.png", await makePNG(page, 1800, 1200));
    await page.setViewportSize({ width: 1200, height: 800 });
    await page.goto(drive.url());

    await link(page, "a-first.png").click();
    await page.keyboard.press(" ");
    const look = page.getByRole("dialog", { name: /^Quick look/ });
    await expect(look).toHaveAccessibleName("Quick look at a-first.png");
    await expect(look.getByText("2400 × 1600")).toBeVisible();

    // When fitted, ArrowDown navigates to the next file as before.
    await page.keyboard.press("ArrowDown");
    await expect(look).toHaveAccessibleName("Quick look at b-second.png");
    await expect(look.getByText("1800 × 1200")).toBeVisible();
    await page.keyboard.press("ArrowUp");
    await expect(look).toHaveAccessibleName("Quick look at a-first.png");

    // Zoom in and focus stage: ArrowRight pans instead of switching items!
    const stage = look.locator(".picture-stage");
    const img = look.locator(".picture img");
    await look.getByRole("button", { name: "Actual size", exact: true }).click();
    await stage.focus();
    await page.keyboard.press("ArrowRight");
    await expect(look).toHaveAccessibleName("Quick look at a-first.png");
    await expect.poll(async () => (await parseTransform(img)).x).toBeLessThan(0);

    // Space still closes Quick Look even when zoomed and stage focused.
    await page.keyboard.press("Space");
    await expect(look).toHaveCount(0);

    // Reopen at 640×400 in dark theme and verify compact layout & Next item reset.
    await page.setViewportSize({ width: 640, height: 400 });
    await setTheme(page, "dark");
    await page.keyboard.press(" ");
    await expect(look).toBeVisible();
    await expect(stage).toHaveAttribute("data-mode", "fit");
    await look.getByRole("button", { name: "Actual size", exact: true }).click();
    await expect(stage).toHaveAttribute("data-mode", "zoom");

    // Switching via Next button resets the next picture to fit.
    await look.getByRole("button", { name: "Next item" }).click();
    await expect(look).toHaveAccessibleName("Quick look at b-second.png");
    await expect(look.locator(".picture-stage")).toHaveAttribute("data-mode", "fit");

    // Escape closes Quick Look cleanly.
    await page.keyboard.press("Escape");
    await expect(look).toHaveCount(0);
  });

  test("keeps focus on keyboard zoom out to fit and never hijacks page or browser shortcuts", async ({ page, client }) => {
    const drive = await client.drive();
    await drive.write("focus.png", await makePNG(page, 2400, 1600));
    await page.setViewportSize({ width: 1200, height: 800 });
    await page.goto(drive.url("focus.png"));

    const stage = page.locator(".picture-stage");
    const zoomIn = page.getByRole("button", { name: "Zoom in" });
    const zoomOut = page.getByRole("button", { name: "Zoom out" });
    const scaleReadout = page.getByLabel("Current scale");
    await expect(page.getByText("2400 × 1600")).toBeVisible();

    // Keyboard zoom on focused stage.
    await stage.focus();
    await page.keyboard.press("+");
    await expect(stage).toHaveAttribute("data-mode", "zoom");
    const zoomedText = await scaleReadout.textContent();
    await page.keyboard.press("1");
    await expect(scaleReadout).toHaveText("100%");
    await page.keyboard.press("0");
    await expect(stage).toHaveAttribute("data-mode", "fit");
    expect(zoomedText).not.toBe("100%");

    // Ctrl/Meta zoom keys must NOT be prevented on stage.
    for (const [key, mod] of [["+", "ctrlKey"], ["-", "ctrlKey"], ["0", "ctrlKey"], ["=", "metaKey"], ["-", "metaKey"], ["0", "metaKey"]]) {
      const prevented = await stage.evaluate((el, { k, m }) => {
        const ev = new KeyboardEvent("keydown", { key: k, [m]: true, cancelable: true, bubbles: true });
        el.dispatchEvent(ev);
        return ev.defaultPrevented;
      }, { k: key, m: mod });
      expect(prevented).toBe(false);
    }

    // Zoom in once, focus Zoom out, press Enter to return to Fit -> focus moves to Zoom in (never body).
    await zoomIn.click();
    await expect(stage).toHaveAttribute("data-mode", "zoom");
    await zoomOut.focus();
    await page.keyboard.press("Enter");
    await expect(stage).toHaveAttribute("data-mode", "fit");
    await expect(zoomIn).toBeFocused();

    // '?' still opens Keyboard shortcuts dialog.
    await stage.focus();
    await page.keyboard.press("?");
    await expect(page.getByRole("dialog", { name: "Settings" })).toBeVisible();
  });

  test("double click keeps the proof detail under the pointer", async ({ page, client }) => {
    const drive = await client.drive();
    await drive.write("poster.png", await makePNG(page, 2400, 1600));
    await page.setViewportSize({ width: 1152, height: 760 });
    await page.goto(drive.url("poster.png"));
    await expect(page.getByText("2400 × 1600")).toBeVisible();
    const image = page.locator(".picture img");
    const box = await image.boundingBox();
    const x = Math.floor(box.x + .67 * box.width);
    const y = Math.floor(box.y + .27 * box.height);
    const point = (b) => [(x - b.x) * 2400 / b.width, (y - b.y) * 1600 / b.height];
    const [px, py] = point(box);
    await page.mouse.dblclick(x, y);
    await expect(page.getByLabel("Current scale")).toHaveText("100%");
    await expect.poll(async () => {
      const bounds = await image.boundingBox();
      const [a, b] = point(bounds);
      return Math.max(Math.abs(bounds.width - 2400), Math.abs(a - px), Math.abs(b - py));
    }).toBeLessThan(3);
    await page.mouse.dblclick(x, y);
    await expect(page.locator(".picture-stage")).toBeFocused();
    await expect.poll(() => image.boundingBox()).toEqual(box);
  });

  test("keyboard focus stays on a working control at maximum zoom and after resizing", async ({ page, client }) => {
    const drive = await client.drive();
    await drive.write("map.svg", makeSVG(1400, 900));
    await page.goto(drive.url("map.svg"));
    const plus = page.getByRole("button", { name: "Zoom in" });
    const minus = page.getByRole("button", { name: "Zoom out" });
    await plus.focus();
    await page.keyboard.press("1");
    for (let i = 0; i < 10 && await plus.isEnabled(); i++) await page.keyboard.press("Enter");
    await expect(plus).toBeDisabled();
    await expect(minus).toBeFocused();
    await page.setViewportSize({ width: 860, height: 536 });
    await expect(minus).toBeDisabled();
    await expect(plus).toBeFocused({ timeout: 1500 });
    await page.keyboard.press("Enter");
    await expect(minus).toBeEnabled();
  });

  test("refuses zooming broken, empty, and zero-dimension SVG images", async ({ page, client }) => {
    const drive = await client.drive();
    await drive.write("broken.png", Buffer.from("not a real png"));
    await drive.write("empty.png", Buffer.alloc(0));
    await drive.write("zero.svg", `<svg xmlns="http://www.w3.org/2000/svg" width="0" height="0"></svg>`);
    await page.setViewportSize({ width: 1200, height: 800 });

    await page.goto(drive.url("broken.png"));
    await expect(page.getByRole("heading", { name: "This picture did not open" })).toBeVisible();
    await expect(page.getByRole("group", { name: "Image zoom" })).toHaveCount(0);

    await page.goto(drive.url("empty.png"));
    await expect(page.getByRole("heading", { name: "This file is empty" })).toBeVisible();
    await expect(page.getByRole("group", { name: "Image zoom" })).toHaveCount(0);

    await page.goto(drive.url("zero.svg"));
    await expect(page.locator(".picture img")).toBeAttached();
    await expect(page.getByRole("group", { name: "Image zoom" })).toHaveCount(0);
  });

  test("preserves revision query on media URL and Original link for older versions", async ({ page, client }) => {
    const drive = await client.drive();
    await drive.write("chart.png", await makePNG(page, 1200, 800));
    const v1 = await drive.stat("chart.png");
    await drive.write("chart.png", await makePNG(page, 1600, 900));

    await page.setViewportSize({ width: 1200, height: 800 });
    await page.goto(`${drive.url("chart.png")}?v=${v1.rev}`);
    await expect(page.getByText("1200 × 800")).toBeVisible();
    const imgSrc = await page.locator(".picture img").getAttribute("src");
    const origHref = await page.getByRole("link", { name: "Original" }).getAttribute("href");
    expect(imgSrc).toContain(`rev=${v1.rev}`);
    expect(imgSrc).toContain(`id=${v1.id}`);
    expect(origHref).toBe(imgSrc);
  });
});
