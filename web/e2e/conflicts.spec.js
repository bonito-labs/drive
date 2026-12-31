import { expect, link, test, toast } from "./helpers.js";

const content = (text) => ({ size: Buffer.byteLength(text), inline: Buffer.from(text).toString("base64") });

/** A drive with one file that two people changed at once. */
async function split(client) {
  const drive = await client.drive({ "plan.md": "first\n" });
  const { rev } = await drive.stat("plan.md");
  await drive.write("plan.md", "kept\n");
  const [{ outcome, copy }] = (await drive.commit([{ kind: "put", path: "plan.md", base: rev, on_conflict: "copy", content: content("other\n") }])).results;
  expect(outcome).toBe("copied");
  return { drive, copy: copy.path };
}

const pair = (page) => page.locator(".split-detail");
const none = (page) => page.getByRole("heading", { name: "Nothing needs you" });

test.describe("second versions", () => {
  let drive, copy;
  test.beforeEach(async ({ page, client, signIn }) => {
    ({ drive, copy } = await split(client));
    await signIn();
    await page.goto(drive.url("", "conflicts"));
    await expect(pair(page)).toContainText("other");
  });

  const state = async () => Object.fromEntries(await Promise.all((await drive.paths()).map(async (path) => [path, await drive.read(path)])));

  for (const [choice, said, after] of [
    ["Keep version 1", "Version 2 is in the trash.", () => ({ "plan.md": "kept\n" })],
    ["Keep version 2", "plan.md now has version 2.", () => ({ "plan.md": "other\n" })],
    ["Keep both", "Version 2 is now called", () => ({ "plan.md": "kept\n", "plan 2.md": "other\n" })],
  ]) {
    test(`${choice}, then undo`, async ({ page }) => {
      await pair(page).getByRole("button", { name: choice }).click();
      await expect(toast(page, said)).toBeVisible();
      await expect(none(page)).toBeVisible();
      expect(await state()).toEqual(after());
      await toast(page, said).getByRole("button", { name: "Undo" }).click();
      await expect(toast(page, "Undone.")).toBeVisible();
      await expect(pair(page)).toContainText("other");
      const message = await toast(page, "Undone.").boundingBox();
      expect(message.y + message.height).toBeLessThanOrEqual((await pair(page).getByRole("button", { name: choice }).boundingBox()).y);
      expect(await state()).toEqual({ "plan.md": "kept\n", [copy]: "other\n" });
    });
  }

  for (const [choice, after] of [["Keep it", { "plan.md": "other\n" }], ["Move to trash", {}]]) {
    test(`the original is gone: ${choice}, then undo`, async ({ page, problems }) => {
      // Asking for an original that is in the trash answers 404, which says it is gone.
      problems.allow(/status of 404 .*\/stat\?id=/);
      const { id, rev } = await drive.stat("plan.md");
      await drive.commit([{ kind: "delete", id, path: "plan.md", base: rev }]);
      await expect(pair(page)).toContainText("The original is gone.");
      await pair(page).getByRole("button", { name: choice }).click();
      await expect(none(page)).toBeVisible();
      expect(await state()).toEqual(after);
      await toast(page, /^It is /).getByRole("button", { name: "Undo" }).click();
      await expect(toast(page, "Undone.")).toBeVisible();
      await expect(pair(page)).toContainText("The original is gone.");
      expect(await state()).toEqual({ [copy]: "other\n" });
    });
  }

  test("the version count opens the comparison", async ({ page }) => {
    await page.goto(drive.url("plan.md"));
    const compare = page.getByRole("link", { name: "Compare 2 versions", exact: true });
    await expect(compare).toBeVisible();
    await expect(compare).toHaveText("2 versions");
    await compare.click();
    await expect(pair(page)).toBeVisible();
    await expect(pair(page)).toContainText("other");
    await page.getByRole("navigation", { name: "Drive" }).getByRole("link", { name: "Files" }).click();
    await expect(link(page, "plan.md")).toBeVisible();
  });
});
