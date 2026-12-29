import { expect, test } from "./helpers.js";

const button = (page, name) => page.getByRole("button", { name, exact: true });
const editor = (page, name = "long.md") => page.getByRole("textbox", { name: `Text of ${name}` });
const field = (page) => page.getByRole("textbox", { name: "Find in text" });
const count = (page) => page.locator(".find-count");
const saveState = (page) => page.locator(".file > .bar").getByRole("status");
const selection = (area) => area.evaluate((el) => [el.selectionStart, el.selectionEnd, el.value.slice(el.selectionStart, el.selectionEnd)]);

// The End key does not move the caret on a Mac.
const toEnd = (area) => area.evaluate((el) => el.setSelectionRange(el.value.length, el.value.length));

const paragraph = "Plain words that wrap across the line in prose, with enough of them to fill more than one row. ".repeat(3);
const long = [
  "needle at the top",
  ...Array.from({ length: 200 }, (_, i) => `${i} ${paragraph}`),
  `${paragraph}${paragraph}a Needle deep in a wrapped paragraph`,
  ...Array.from({ length: 200 }, (_, i) => `${i} ${paragraph}`),
  "the last NEEDLE",
].join("\n");

async function edit({ page, client, signIn }, files = { "long.md": long }) {
  const name = Object.keys(files)[0];
  const drive = await client.drive();
  await drive.write(name, files[name]);
  const writes = [];
  page.on("request", (request) => request.url().includes("/commits") && writes.push(request.url()));
  await signIn();
  await page.goto(drive.url(name));
  await button(page, "Edit").click();
  await expect(editor(page, name)).toBeFocused();
  await editor(page, name).evaluate((el) => el.setSelectionRange(0, 0));
  return { drive, writes };
}

/** The mark is on screen, and a real click in the middle of it lands on the selected text. */
async function expectMarked(page, area) {
  const [from, to] = await selection(area);
  const mark = await page.locator(".find-mark").first().boundingBox();
  const box = await area.boundingBox();
  expect(mark.y).toBeGreaterThanOrEqual(box.y);
  expect(mark.y + mark.height).toBeLessThanOrEqual(box.y + box.height);
  expect(mark.x).toBeGreaterThanOrEqual(box.x);
  expect(mark.x + mark.width).toBeLessThanOrEqual(box.x + box.width);
  const top = await area.evaluate((el) => el.scrollTop);
  await page.mouse.click(mark.x + mark.width / 2, mark.y + mark.height / 2);
  const [caret] = await selection(area);
  expect(caret).toBeGreaterThan(from);
  expect(caret).toBeLessThan(to);
  expect(await area.evaluate((el) => el.scrollTop)).toBe(top);
  await area.evaluate((el, range) => el.setSelectionRange(...range), [from, to]);
}

for (const size of [{ width: 1100, height: 750 }, { width: 640, height: 400 }]) {
  test(`finds offscreen matches in long prose at ${size.width}x${size.height}`, async ({ page, client, signIn }) => {
    await page.setViewportSize(size);
    const { writes } = await edit({ page, client, signIn });
    const area = editor(page);
    await area.press("ControlOrMeta+f");
    await expect(field(page)).toBeFocused();
    await field(page).pressSequentially("needle");
    await expect(field(page)).toBeFocused();
    await expect(count(page)).toHaveText("1 of 3");
    await expectMarked(page, area);
    await field(page).focus();

    await field(page).press("Enter");
    await expect(count(page)).toHaveText("2 of 3");
    expect((await selection(area))[2]).toBe("Needle");
    await expect(field(page)).toBeFocused();
    await expectMarked(page, area);

    await button(page, "Next match").click();
    await expect(count(page)).toHaveText("3 of 3");
    await expectMarked(page, area);
    await field(page).focus();
    await field(page).press("Enter");
    await expect(count(page)).toHaveText("1 of 3");
    await field(page).press("Shift+Enter");
    await expect(count(page)).toHaveText("3 of 3");
    await button(page, "Previous match").click();
    await expect(count(page)).toHaveText("2 of 3");
    await field(page).press("ControlOrMeta+g");
    await expect(count(page)).toHaveText("3 of 3");
    await field(page).press("Shift+ControlOrMeta+g");
    await expect(count(page)).toHaveText("2 of 3");

    const [from, to] = await selection(area);
    await field(page).press("Escape");
    await expect(field(page)).toHaveCount(0);
    await expect(page.locator(".find-mark")).toHaveCount(0);
    await expect(area).toBeFocused();
    expect((await selection(area)).slice(0, 2)).toEqual([from, to]);
    await expect(area).toHaveValue(long);
    await expect(saveState(page)).toHaveText("");
    await expect(button(page, "Save")).toBeDisabled();
    expect(writes).toEqual([]);
  });
}

test("scrolls long code lines sideways", async ({ page, client, signIn }) => {
  const code = `${"const a = 1;\n".repeat(120)}${"x".repeat(900)} target ${"y".repeat(300)}\n${"const b = 2;\n".repeat(120)}`;
  await edit({ page, client, signIn }, { "wide.js": code });
  const area = editor(page, "wide.js");
  await button(page, "Find").click();
  await field(page).fill("target");
  await expect(count(page)).toHaveText("1 of 1");
  expect(await area.evaluate((el) => el.scrollLeft)).toBeGreaterThan(0);
  await expectMarked(page, area);
});

test("Unicode, punctuation, no match and the selection as a start", async ({ page, client, signIn }) => {
  const text = "İstanbul 🧭 Ärger (a+b) ärger 🧭 ÄRGER";
  await edit({ page, client, signIn }, { "long.md": text });
  const area = editor(page);
  await area.evaluate((el) => el.setSelectionRange(el.value.indexOf("Ärger"), el.value.indexOf("Ärger") + 5));
  await button(page, "Find").click();
  await expect(field(page)).toHaveValue("Ärger");
  await expect(count(page)).toHaveText("1 of 3");
  await field(page).press("Enter");
  expect(await selection(area)).toEqual([text.indexOf("ärger"), text.indexOf("ärger") + 5, "ärger"]);

  await field(page).fill("🧭");
  await expect(count(page)).toHaveText("2 of 2");
  await field(page).fill("(a+b)");
  await expect(count(page)).toHaveText("1 of 1");
  expect((await selection(area))[2]).toBe("(a+b)");

  const before = await selection(area);
  await field(page).fill("nowhere");
  await expect(count(page)).toHaveText("No matches");
  await expect(button(page, "Next match")).toBeDisabled();
  await expect(page.locator(".find-mark")).toHaveCount(0);
  await field(page).press("Enter");
  await field(page).press("Escape");
  await expect(area).toBeFocused();
  // The last step was to "ärger", which is where the search started from.
  expect((await selection(area))[2]).toBe("ärger");
  expect(before[2]).toBe("(a+b)");
});

test("a dirty draft keeps its text and undo, saves only when asked, and closes Find for Preview", async ({ page, client, signIn }) => {
  const { drive, writes } = await edit({ page, client, signIn }, { "long.md": "# one two" });
  const area = editor(page);
  await toEnd(area);
  await area.pressSequentially(" two");
  await area.press("ControlOrMeta+f");
  await field(page).fill("two");
  await expect(count(page)).toHaveText("1 of 2");

  await area.focus();
  await toEnd(area);
  await expect(count(page)).toHaveText("2 matches");
  await area.pressSequentially(" two");
  await expect(count(page)).toHaveText("3 matches");
  await area.press("ControlOrMeta+g");
  await expect(count(page)).toHaveText("1 of 3");
  await expect(area).toBeFocused();
  await area.press("Escape");
  await expect(field(page)).toHaveCount(0);
  await expect(area).toBeFocused();
  await area.press("ControlOrMeta+z");
  await expect(area).not.toHaveValue("# one two two two");
  await area.press("ControlOrMeta+Shift+z");
  await expect(area).toHaveValue("# one two two two");
  expect(writes).toEqual([]);

  await area.press("ControlOrMeta+f");
  // Escape from a button of Find closes Find, not the editor.
  await button(page, "Next match").focus();
  await page.keyboard.press("Escape");
  await expect(area).toBeFocused();

  await area.press("ControlOrMeta+f");
  await button(page, "Preview").click();
  await expect(field(page)).toHaveCount(0);
  await expect(button(page, "Find")).toHaveCount(0);
  expect(await page.evaluate(() => document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "f", metaKey: true, ctrlKey: false, bubbles: true, cancelable: true })))).toBe(true);
  await button(page, "Write").click();
  await expect(area).toBeFocused();
  await expect(field(page)).toHaveCount(0);

  await area.press("ControlOrMeta+f");
  await field(page).press("ControlOrMeta+s");
  await expect.poll(() => drive.read("long.md")).toBe("# one two two two");
  expect(writes).toHaveLength(1);
});

test("Find leaves an unfinished edit recoverable and the find shortcut alone elsewhere", async ({ page, client, signIn }) => {
  const { drive, writes } = await edit({ page, client, signIn }, { "long.md": "kept" });
  await editor(page).fill("kept words");
  await button(page, "Find").click();
  await field(page).fill("words");
  await button(page, "Keep draft").click();
  await button(page, "Continue").click();
  await expect(editor(page)).toHaveValue("kept words");
  await expect(field(page)).toHaveCount(0);
  const untouched = await page.getByRole("searchbox").evaluate((el) => el.dispatchEvent(new KeyboardEvent("keydown", { key: "f", metaKey: true, ctrlKey: false, bubbles: true, cancelable: true })));
  expect(untouched).toBe(true);
  expect(await drive.read("long.md")).toBe("kept");
  expect(writes).toEqual([]);
});

test("an unsuccessful search restores the original selection and reading position", async ({ page, client, signIn }) => {
  const { writes } = await edit({ page, client, signIn });
  const area = editor(page);
  const original = await area.evaluate((el) => {
    const start = el.value.indexOf("at the top");
    el.setSelectionRange(start, start + 2, "backward");
    el.scrollTop = 0;
    return [el.selectionStart, el.selectionEnd, el.selectionDirection];
  });
  await area.press("ControlOrMeta+f");
  await field(page).fill("last NEEDLE");
  await expect(count(page)).toHaveText("1 of 1");
  expect(await area.evaluate((el) => el.scrollTop)).toBeGreaterThan(1000);
  await field(page).fill("last NEEDLEs");
  await expect(count(page)).toHaveText("No matches");
  await field(page).press("Escape");
  await expect(area).toBeFocused();
  expect(await area.evaluate((el) => [el.selectionStart, el.selectionEnd, el.selectionDirection])).toEqual(original);
  expect(await area.evaluate((el) => el.scrollTop)).toBe(0);
  expect(writes).toEqual([]);
});

test("Find stays above the text and a large paste never runs a partial search", async ({ page, client, signIn }) => {
  await page.setViewportSize({ width: 640, height: 400 });
  const { writes } = await edit({ page, client, signIn }, { "long.md": "a".repeat(5000) + " ends here" });
  const area = editor(page);
  await area.press("ControlOrMeta+f");
  await field(page).fill("a".repeat(4400));
  await expect(count(page)).toHaveText("Shorten search");
  await expect(button(page, "Next match")).toBeDisabled();
  await field(page).fill("a");
  await expect(count(page)).toHaveText("1 of 5000");
  const box = await field(page).boundingBox();
  expect(box.y + box.height).toBeLessThan((await area.boundingBox()).y);
  await field(page).press("Shift+Enter");
  await expect(count(page)).toHaveText("5000 of 5000");
  await field(page).fill("ends here");
  await expectMarked(page, area);
  await button(page, "Close find").click();
  await expect(area).toBeFocused();
  expect(writes).toEqual([]);
});

test("a match on a single long line stays aligned with the editable text", async ({ page, client, signIn }) => {
  const prefix = "const a = 1; ".repeat(9500);
  const { drive } = await edit({ page, client, signIn }, { "bundle.js": prefix + "feathers ! " });
  const area = editor(page, "bundle.js");
  await area.press("ControlOrMeta+f");
  await field(page).fill("feathers");
  await expect(count(page)).toHaveText("1 of 1");
  expect((await selection(area))[0]).toBe(prefix.length);
  await expectMarked(page, area);
  await area.press("Escape");
  await page.keyboard.insertText("wings");
  await button(page, "Save").click();
  await expect.poll(async () => await drive.read("bundle.js") === prefix + "wings ! ").toBe(true);
});
