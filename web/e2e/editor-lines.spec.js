import { expect, test } from "./helpers.js";

const lines = (page) => page.locator(".editor-lines > div");
const numbers = async (page) => (await lines(page).textContent()).split("\n");

async function edit({ page, client, signIn }, name, text) {
  const drive = await client.drive();
  await drive.write(name, text);
  await signIn();
  await page.goto(drive.url(name));
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  const area = page.getByRole("textbox", { name: `Text of ${name}` });
  await expect(area).toBeFocused();
  return area;
}

test("line numbers follow typing and scrolling", async ({ page, client, signIn }) => {
  const area = await edit({ page, client, signIn }, "gauge.js", "one();\ntwo();\nthree();");
  await expect(lines(page)).toHaveText("1\n2\n3", { useInnerText: true });
  await area.press("Enter");
  await expect(lines(page)).toHaveText("1\n2\n3\n4", { useInnerText: true });

  await area.fill(Array.from({ length: 3000 }, (_, i) => `line(${i + 1}, "${"wide ".repeat(60)}");`).join("\n"));
  await area.evaluate((el) => { el.scrollTop = 1500 * 18 + 8; el.scrollLeft = 400; });
  await expect.poll(async () => (await numbers(page))[0]).toBe("1501");
  expect((await numbers(page)).length).toBeLessThan(100);
  const [text, sheet] = [await area.boundingBox(), await lines(page).boundingBox()];
  expect(Math.abs(sheet.y - text.y)).toBeLessThan(1);
  expect(sheet.x + sheet.width).toBeLessThanOrEqual(text.x);

  await area.evaluate((el) => { el.scrollTop = el.scrollHeight; });
  await expect.poll(async () => (await numbers(page)).at(-1)).toBe("3000");
});

test("code starts in the same place when reading and editing", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "gauge.js": "one();\ntwo();" });
  await signIn();
  await page.goto(drive.url("gauge.js"));
  const read = await page.locator(".code .src").first().boundingBox();
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  const area = page.getByRole("textbox", { name: "Text of gauge.js" });
  const start = await area.evaluate((el) => {
    const box = el.getBoundingClientRect();
    const { paddingLeft, paddingTop } = getComputedStyle(el);
    return { x: box.x + parseFloat(paddingLeft), y: box.y + parseFloat(paddingTop) };
  });
  expect(Math.abs(start.x - read.x)).toBeLessThan(1);
  expect(Math.abs(start.y - read.y)).toBeLessThan(1);
});

test("prose has no line numbers", async ({ page, client, signIn }) => {
  await edit({ page, client, signIn }, "note.md", "# One\n\nTwo");
  await expect(page.locator(".editor-lines")).toHaveCount(0);
});
