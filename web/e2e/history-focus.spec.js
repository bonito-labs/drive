import { expect, test, toggleHistory } from "./helpers.js";

const button = (page, name) => page.getByRole("button", { name, exact: true });
const history = (page) => page.getByRole("complementary", { name: "History" });
const area = (page) => page.locator(".editor textarea");
const text = "Delivery is Wednesday.";

async function edit({ page, client, signIn }, name) {
  const drive = await client.drive({ [name]: "First draft" });
  await drive.write(name, "Second draft");
  await drive.write(name, text);
  await signIn();
  await page.goto(drive.url(name));
  await button(page, "Edit").click();
  await expect(area(page)).toBeFocused();
  return drive;
}

test("Tab cannot type behind History in a narrow window", async ({ page, client, signIn, browserName }) => {
  await page.setViewportSize({ width: 640, height: 844 });
  const drive = await edit({ page, client, signIn }, "note.md");
  await button(page, "History").click();
  await expect(history(page).getByRole("listitem")).toHaveCount(3);
  const tab = browserName === "webkit" ? "Alt+Tab" : "Tab";
  await page.keyboard.press(tab);
  await page.keyboard.press(tab);
  await page.keyboard.type("XYZ");
  await expect(area(page)).toHaveValue(text);
  await expect(history(page).locator(":focus")).toHaveCount(1);
  await expect(button(page, "Save")).toBeDisabled();
  await button(page, "Close the history").click();
  await expect(button(page, "History")).toBeFocused();
  await expect(area(page)).toHaveValue(text);
  expect(await drive.read("note.md")).toBe(text);
});

test("History keeps the draft and blocks saving while it covers the editor", async ({ page, client, signIn }) => {
  await page.setViewportSize({ width: 680, height: 720 });
  const drive = await edit({ page, client, signIn }, "note.txt");
  await area(page).fill("New draft");
  await area(page).press("ArrowLeft");
  await button(page, "History").click();
  await expect(button(page, "Close the history")).toBeFocused();
  await expect(page.getByRole("textbox", { name: "Text of note.txt" })).toHaveCount(0);
  await expect(button(page, "Save")).toBeDisabled();
  await page.keyboard.press("ControlOrMeta+s");
  await page.keyboard.press("Escape");
  await expect(history(page)).toHaveCount(0);
  await expect(button(page, "History")).toBeFocused();
  await expect(button(page, "Save")).toBeEnabled();
  expect(await drive.read("note.txt")).toBe(text);
  await area(page).focus();
  await page.keyboard.type("!");
  await expect(area(page)).toHaveValue("New draf!t");
  await page.keyboard.press("ControlOrMeta+s");
  await expect(page.locator(".save-state")).toHaveText("Saved");
  expect(await drive.read("note.txt")).toBe("New draf!t");
});

test("side by side editing remains available when resizing with History open", async ({ page, client, signIn }) => {
  const drive = await edit({ page, client, signIn }, "note.md");
  await area(page).fill("Draft");
  await button(page, "History").click();
  await expect(button(page, "Save")).toBeEnabled();
  await page.setViewportSize({ width: 640, height: 844 });
  await expect(button(page, "Close the history")).toBeFocused();
  await expect(button(page, "Save")).toBeDisabled();
  await page.setViewportSize({ width: 1150, height: 800 });
  await expect(button(page, "Save")).toBeEnabled();
  await area(page).fill("Visible draft");
  await page.keyboard.press("ControlOrMeta+s");
  await expect(page.locator(".save-state")).toHaveText("Saved");
  await expect(history(page)).toBeVisible();
  expect(await drive.read("note.md")).toBe("Visible draft");
});

test("a preview covered by History returns to the chosen version in a narrow window", async ({ page, client, signIn }) => {
  await page.setViewportSize({ width: 680, height: 720 });
  const drive = await client.drive({ "note.txt": "First" });
  await drive.write("note.txt", "Second");
  await signIn();
  await page.goto(drive.url("note.txt"));
  await toggleHistory(page);
  await expect(button(page, "Close the history")).toBeFocused();
  const code = page.locator(".file-body .code");
  await code.focus();
  await expect(button(page, "Close the history")).toBeFocused();
  await history(page).getByRole("listitem").last().getByRole("button").click();
  await expect(history(page)).toHaveCount(0);
  await expect(code).toHaveText("First\n");
  await expect(button(page, "More actions")).toBeFocused();
});

test("a narrow desktop pane also protects its preview when History covers it", async ({ page, client, signIn }) => {
  await page.setViewportSize({ width: 840, height: 740 });
  const drive = await client.drive({ "README.md": "# Schedule" });
  await signIn();
  await page.goto(drive.url());
  const pane = page.locator(".split-detail .file");
  const opener = button(pane, "More actions");
  await opener.click();
  await page.getByRole("menuitem", { name: "History" }).click();
  await expect(button(pane, "Close the history")).toBeFocused();
  await pane.locator(".file-body").focus();
  await expect(button(pane, "Close the history")).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(opener).toBeFocused();
  await expect(pane.getByRole("heading", { name: "Schedule" })).toBeVisible();
});

test("Edit reveals the editor and Enter chooses a visible version", async ({ page, client, signIn, browserName }) => {
  await page.setViewportSize({ width: 640, height: 844 });
  const drive = await client.drive({ "note.md": "First" });
  await drive.write("note.md", text);
  await signIn();
  await page.goto(drive.url("note.md"));
  await toggleHistory(page);
  await expect(button(page, "Close the history")).toBeFocused();
  await page.keyboard.press("Control+e");
  await expect(history(page)).toHaveCount(0);
  await expect(area(page)).toBeFocused();
  await button(page, "History").click();
  await expect(button(page, "Close the history")).toBeFocused();
  const tab = browserName === "webkit" ? "Alt+Tab" : "Tab";
  await page.keyboard.press(tab);
  await page.keyboard.press(tab);
  await expect(history(page).getByRole("listitem").last().getByRole("button")).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(history(page)).toHaveCount(0);
  await expect(page.locator(".file-body .prose")).toHaveText("First");
  expect(await drive.read("note.md")).toBe(text);
});

test("Write from History restores the insertion point in an existing draft", async ({ page, client, signIn }) => {
  await page.setViewportSize({ width: 640, height: 844 });
  const drive = await edit({ page, client, signIn }, "note.md");
  await area(page).fill("Next week");
  await area(page).press("ArrowLeft");
  await button(page, "Preview").click();
  await button(page, "History").click();
  await button(page, "Write").click();
  await expect(history(page)).toHaveCount(0);
  await expect(area(page)).toBeFocused();
  await page.keyboard.type("!");
  await expect(area(page)).toHaveValue("Next wee!k");
  await button(page, "History").click();
  await button(page, "Keep draft").click();
  await expect(button(page, "Edit")).toBeVisible();
  await expect(button(page, "Close the history")).toBeFocused();
  expect(await drive.read("note.md")).toBe(text);
});
