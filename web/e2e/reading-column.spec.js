import { expect, row, test } from "./helpers.js";

test("a full page reads and edits down the same centred column", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Plan.md": `# Plan\n\n${"Walk the marsh at dawn and count every bird. ".repeat(20)}\n` });
  await page.setViewportSize({ width: 1440, height: 900 });
  await signIn();
  const gaps = (inner) => inner.evaluate((el) => {
    const pane = el.closest(".file-body").getBoundingClientRect();
    const style = getComputedStyle(el);
    const box = el.getBoundingClientRect();
    return [box.left + parseFloat(style.paddingLeft) - pane.left, pane.right - box.right + parseFloat(style.paddingRight)];
  });

  await page.goto(drive.url("Plan.md"));
  const text = page.locator(".prose");
  const [left, right] = await gaps(text);
  expect(left).toBeGreaterThan(200);
  expect(Math.abs(left - right)).toBeLessThan(2);

  await page.getByRole("button", { name: "Edit", exact: true }).click();
  const [editLeft, editRight] = await gaps(page.getByRole("textbox", { name: "Text of Plan.md" }));
  expect(Math.abs(editLeft - left)).toBeLessThan(2);
  expect(Math.abs(editRight - right)).toBeLessThan(2);

  await page.goto(drive.url());
  await row(page, "Plan.md").click();
  await expect(text).toBeVisible();
  expect((await gaps(text))[0]).toBe(20);

  await page.setViewportSize({ width: 640, height: 400 });
  await page.goto(drive.url("Plan.md"));
  await expect(text).toBeVisible();
  expect(await text.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
});
