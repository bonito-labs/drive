import { expect, test } from "./helpers.js";

const button = (page, name) => page.getByRole("button", { name, exact: true });
const status = (page) => page.locator(".file > .bar").getByRole("status");
const editor = (page) => page.getByRole("textbox", { name: "Text of plan.md" });

async function edit({ page, client, signIn }) {
  const drive = await client.drive({ "plan.md": "# Plan" });
  await signIn();
  await page.goto(drive.url("plan.md"));
  await button(page, "Edit").click();
  await expect(editor(page)).toBeFocused();
  return drive;
}

test("Preview and Write share one action and return to the same insertion point", async ({ page, client, signIn }) => {
  const drive = await edit({ page, client, signIn });
  await expect(button(page, "Write")).toHaveCount(0);
  await editor(page).fill("# Draft");
  await editor(page).press("ArrowLeft");
  await button(page, "Preview").click();
  await expect(button(page, "Preview")).toHaveCount(0);
  await expect(page.getByRole("heading", { name: "Draft" })).toBeVisible();
  await button(page, "Write").click();
  await expect(editor(page)).toBeFocused();
  await page.keyboard.type("!");
  await expect(editor(page)).toHaveValue("# Draf!t");
  await button(page, "History").click();
  await expect(page.getByRole("complementary", { name: "History" })).toBeVisible();
  await button(page, "Close the history").click();
  await expect(status(page)).toHaveText("Unsaved");
  expect(await drive.read("plan.md")).toBe("# Plan");
});

test("a narrow editor keeps its actions together and Preview uncovers the draft", async ({ page, client, signIn }) => {
  await page.setViewportSize({ width: 760, height: 760 });
  await edit({ page, client, signIn });
  await editor(page).fill("# Draft");
  const bar = page.locator(".file > .bar");
  for (const width of [760, 640]) {
    await page.setViewportSize({ width, height: 760 });
    const save = await button(page, "Save").boundingBox();
    for (const action of ["Preview", "History", "Keep draft", "Save"]) {
      const control = button(page, action);
      await expect(control).toBeInViewport({ ratio: 1 });
      const box = await control.boundingBox();
      expect(Math.abs(box.y + box.height / 2 - save.y - save.height / 2)).toBeLessThan(1);
    }
    await expect(status(page)).toHaveText("Unsaved");
    expect(width - save.x - save.width).toBe(16);
    await expect(status(page)).toBeInViewport();
    const name = bar.getByRole("link", { name: "plan.md" });
    expect(await name.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
    expect(await bar.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  }
  await button(page, "Preview").click();
  await expect(page.getByRole("heading", { name: "Draft" })).toBeVisible();
  await button(page, "Write").click();
  await expect(editor(page)).toBeFocused();
  await button(page, "History").click();
  const history = page.getByRole("complementary", { name: "History" });
  await expect(history).toBeVisible();
  await button(page, "Preview").click();
  await expect(history).toHaveCount(0);
  await button(page, "Write").click();
  await expect(editor(page)).toHaveValue("# Draft");
});

test("a completed save leaves newer typing marked unsaved", async ({ page, client, signIn }) => {
  const drive = await edit({ page, client, signIn });
  await expect(status(page)).toBeEmpty();
  await editor(page).fill("# First");
  const held = Promise.withResolvers();
  await page.route("**/commits", async (route) => {
    await held.promise;
    await route.continue();
  }, { times: 1 });
  try {
    await page.keyboard.press("ControlOrMeta+s");
    await expect(status(page)).toHaveText("Saving…");
    await expect(button(page, "Save")).toBeDisabled();
    await editor(page).fill("# Second");
  } finally {
    held.resolve();
  }
  await expect(button(page, "Save")).toBeEnabled();
  await expect(status(page)).toHaveText("Unsaved");
  expect(await drive.read("plan.md")).toBe("# First");
  await button(page, "Save").click();
  await expect(status(page)).toHaveText("Saved");
  expect(await drive.read("plan.md")).toBe("# Second");
});
