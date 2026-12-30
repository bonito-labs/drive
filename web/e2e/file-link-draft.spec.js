import { dialog, expect, test } from "./helpers.js";

const note = "Update.md";
const input = (page) => page.getByRole("textbox", { name: "Text of " + note });
const button = (root, name) => root.getByRole("button", { name, exact: true });

async function share(page) {
  await button(page, "More actions").click();
  await page.getByRole("menuitem", { name: "Share…" }).click();
  return dialog(page);
}

async function write(page, drive, value) {
  await page.goto(drive.url(note));
  await button(page, "Edit").click();
  await input(page).fill(value);
  await button(page, "Keep draft").click();
  await expect(page.getByText("Unsaved draft")).toBeVisible();
  await expect(page.locator(".toast")).toHaveCount(0);
}

test("a draft on an empty file can be finished before a link is made", async ({ page, client, signIn }) => {
  const drive = await client.drive({ [note]: "" });
  await page.setViewportSize({ width: 640, height: 640 });
  await signIn();
  await write(page, drive, "first update");
  await expect(page.getByRole("heading", { name: "Unsaved draft" })).toBeVisible();
  await expect(page.getByRole("heading", { name: "This file is empty" })).toHaveCount(0);
  await expect(button(page, "Edit")).toHaveCount(0);
  await expect(button(page, "Continue")).toBeFocused();
  const sheet = await share(page);
  await expect(sheet).toContainText("The saved file is empty.");
  await expect(sheet).toContainText("Unsaved changes");
  await expect(sheet).toContainText("only works on this computer");
  expect(await sheet.getByRole("status").evaluate((el) => el.clientWidth)).toBeGreaterThan(200);
  expect(await sheet.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  await button(sheet, "Continue editing").click();
  await expect(input(page)).toHaveValue("first update");
  expect((await client.send("GET", drive.base + "/links")).links).toHaveLength(0);
  expect(await drive.read(note)).toBe("");
  await button(page, "Save").click();
  await expect(button(page, "Save")).toBeDisabled();
  await button(page, "Done").click();
  await share(page);
  await expect(sheet).not.toContainText("Unsaved changes");
  await button(sheet, "Copy link").click();
  await expect(sheet).toContainText("only works on this computer");
  const url = await sheet.getByRole("group", { name: "Link" }).textContent();
  expect(await (await fetch(url)).text()).toBe("first update");
});

test("a full browser warns before closing and keeps just one copy until Save", async ({ page, client, signIn }) => {
  const drive = await client.drive({ [note]: "" });
  await signIn();
  await page.goto(drive.url(note));
  await button(page, "Edit").click();
  await expect(input(page)).toBeEditable();
  await page.evaluate(() => {
    const put = Storage.prototype.setItem;
    Storage.prototype.setItem = function(key, value) {
      if (key.startsWith("bonito.draft:")) throw new DOMException("Full", "QuotaExceededError");
      return put.call(this, key, value);
    };
  });
  // Finish before the idle timer writes the first draft.
  await input(page).evaluate(async (field) => {
    field.value = "first words";
    field.dispatchEvent(new Event("input", { bubbles: true }));
    await Promise.resolve();
    [...document.querySelectorAll("button")].find((b) => b.textContent === "Keep draft").click();
  });
  await expect(page.getByText("This browser cannot keep unsaved changes.", { exact: false })).toBeVisible();
  await expect(input(page)).toHaveValue("first words");
  await button(page, "Close").click();
  await expect(page.getByText("Unsaved changes will be lost if you close or reload this tab.")).toBeVisible();
  const sheet = await share(page);
  await expect(sheet).toContainText("close or reload this tab");
  await button(sheet, "Cancel").click();
  await button(page, "Continue").click();
  await expect(input(page)).toHaveValue("first words");
  await input(page).fill("finished");
  await button(page, "Save").click();
  await expect(button(page, "Save")).toBeDisabled();
  await button(page, "Done").click();
  await expect(page.getByText("finished", { exact: true })).toBeVisible();
  await expect(button(page, "Continue")).toHaveCount(0);
  expect(await drive.read(note)).toBe("finished");
});

test("a link carries saved edits but never the local draft", async ({ page, client, signIn }) => {
  const drive = await client.drive({ [note]: "first", "Other.md": "elsewhere" });
  await signIn();
  await write(page, drive, "still local");
  const sheet = await share(page);
  await expect(sheet).toContainText("Unsaved changes");
  await expect(sheet).not.toContainText("empty");
  await sheet.getByRole("radio", { name: /Include future edits/ }).check();
  await button(sheet, "Copy link").click();
  const url = await sheet.getByRole("group", { name: "Link" }).textContent();
  expect(await (await fetch(url)).text()).toBe("first");
  await drive.write(note, "second");
  expect(await (await fetch(url)).text()).toBe("second");
  await button(sheet, "Done").click();
  await page.goto(drive.url("Other.md"));
  await share(page);
  await expect(sheet).not.toContainText("Unsaved changes");
  await expect(button(sheet, "Continue editing")).toHaveCount(0);
});

test("a draft in another tab updates the open link dialog", async ({ page, client, signIn }) => {
  const drive = await client.drive({ [note]: "shared" });
  await signIn();
  await page.goto(drive.url(note));
  const sheet = await share(page);
  const other = await page.context().newPage();
  try {
    await write(other, drive, "private");
    await expect(sheet).toContainText("Unsaved changes");
    await button(other, "Discard").click();
    await expect(sheet).not.toContainText("Unsaved changes");
  } finally {
    await other.close();
  }
});

test("the link dialog follows changes to the saved file while a draft is local", async ({ page, client, signIn }) => {
  const drive = await client.drive({ [note]: "" });
  await signIn();
  await write(page, drive, "local");
  const sheet = await share(page);
  await expect(sheet).toContainText("The saved file is empty.");
  await drive.write(note, "someone else's edit");
  await expect(sheet).toContainText("A newer version was saved");
  await expect(sheet).toContainText("The saved file is empty.");
  await sheet.getByRole("radio", { name: /Include future edits/ }).check();
  await expect(sheet).not.toContainText("The saved file is empty.");
  await expect(sheet).toContainText("Unsaved changes");
});

test("a shared server on a local console gets the right link warning", async ({ page, client, signIn }) => {
  const drive = await client.drive({ [note]: "read me" });
  await signIn();
  await page.goto(drive.url(note));
  const status = page.waitForResponse("**/v1/server");
  await page.route("**/v1/server", (route) => route.fulfill({ json: { share: true, url: "https://studio.example.test" } }));
  const sheet = await share(page);
  await status;
  await expect(sheet).not.toContainText("only works on this computer");
  // The actual link decides if the server's address changed as it was made.
  await button(sheet, "Copy link").click();
  await expect(sheet).toContainText("only works on this computer");
});

test("active links can be recovered and stopped after a failed lookup", async ({ page, client, signIn, problems }) => {
  const drive = await client.drive({ [note]: "previously shared" });
  const { id } = await drive.stat(note);
  const link = await client.send("POST", drive.base + "/links", { id });
  await signIn();
  await page.goto(drive.url(note));
  problems.allow(/status of 500 .*\/links$/);
  await page.route("**" + drive.base + "/links", (route) => route.fulfill({ status: 500 }), { times: 1 });
  const sheet = await share(page);
  await expect(sheet.getByRole("alert")).toContainText("Could not load active links");
  await button(sheet, "Try again").click();
  await button(sheet, "Stop link").click();
  await expect(sheet.getByRole("listitem")).toHaveCount(0);
  await expect(sheet.getByRole("alert")).toHaveCount(0);
  expect((await fetch(link.url)).status).toBe(404);
});
