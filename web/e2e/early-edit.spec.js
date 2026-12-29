import { expect, test } from "./helpers.js";

for (const modifier of ["metaKey", "ctrlKey"]) {
  test(`${modifier === "metaKey" ? "Cmd" : "Ctrl"}+E works as soon as Edit appears, before the preview loads`, async ({ page, client, signIn }) => {
    const drive = await client.drive({ "plan.txt": "Take the train." });
    await signIn();
    await page.goto(drive.url());
    await expect(page.getByRole("grid")).toBeFocused();
    const hold = Promise.withResolvers();
    await page.route("**/v1/drives/*/files/plan.txt*", async (route) => {
      await hold.promise;
      await route.continue();
    });
    // Send the key on the first render. Waiting for a second browser round trip can hide the race.
    const key = await page.evaluateHandle((modifier) => {
      const { promise, resolve } = Promise.withResolvers();
      const observer = new MutationObserver(() => {
        const edit = document.querySelector("main > .file .edit-button");
        if (!edit?.getClientRects().length || edit.disabled) return;
        observer.disconnect();
        const loaded = Boolean(document.querySelector("main .file-body .code"));
        const event = new KeyboardEvent("keydown", { key: "e", [modifier]: true, bubbles: true, cancelable: true });
        document.activeElement.dispatchEvent(event);
        resolve({ loaded, handled: event.defaultPrevented });
      });
      observer.observe(document.querySelector("main"), { childList: true, subtree: true });
      return { promise };
    }, modifier);
    try {
      await page.keyboard.press("Enter");
      expect(await key.evaluate(({ promise }) => promise)).toEqual({ loaded: false, handled: true });
      await expect(page).toHaveURL(drive.url("plan.txt") + "?edit=1");
      await expect(page.getByRole("button", { name: "Done", exact: true })).toBeVisible();
    } finally {
      hold.resolve();
    }
    const editor = page.getByRole("textbox", { name: "Text of plan.txt" });
    await expect(editor).toBeFocused();
    await expect(editor).toHaveValue("Take the train.");
  });
}

test("Edit leaves the search field, dialogs and an open editor alone", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "note.txt": "Next stop." });
  await signIn();
  await page.goto(drive.url("note.txt"));
  const edit = page.getByRole("button", { name: "Edit", exact: true });
  await expect(edit).toBeVisible();
  const unused = async () => {
    expect(await page.evaluate(() => {
      const key = new KeyboardEvent("keydown", { key: "e", ctrlKey: true, bubbles: true, cancelable: true });
      document.activeElement.dispatchEvent(key);
      return key.defaultPrevented;
    })).toBe(false);
  };
  await page.getByRole("searchbox").focus();
  await unused();
  await page.getByRole("button", { name: "Create a drive" }).click();
  const dialog = page.getByRole("dialog", { name: "Create a drive" });
  await expect(dialog).toBeVisible();
  await dialog.getByRole("button", { name: "Cancel" }).focus();
  await unused();
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await expect(page).toHaveURL(drive.url("note.txt"));
  await edit.press("Control+e");
  const editor = page.getByRole("textbox", { name: "Text of note.txt" });
  await expect(editor).toBeFocused();
  await unused();
  await page.getByRole("button", { name: "Done", exact: true }).focus();
  await unused();
  await expect(editor).toHaveValue("Next stop.");
});
