import { expect, row, test } from "./helpers.js";

test.use({ viewport: { width: 1180, height: 700 } });

const button = (pane, name) => pane.getByRole("button", { name, exact: true });
const text = (pane) => pane.locator(".file-body .code");
const editor = (page) => page.getByRole("textbox", { name: /^Text of / });

for (const action of ["move", "delete"]) {
  for (const mode of ["view", "edit"]) {
    test(`desktop ${mode}: reload and Forward keep the chosen ID after ${action} and path reuse`, async ({ page, client, signIn, problems }) => {
      const drive = await client.drive({ "a.txt": "needle other", "note.txt": "needle original" });
      const { id, rev } = await drive.stat("note.txt");
      const deleted = action === "delete";
      if (deleted) problems.allow(new RegExp("status of 404 .*/stat\\?id=" + id + "$"));
      // Hold live changes so only the reload can discover the rename or deletion.
      await page.route(`**${drive.base}/changes?*`, () => {});
      await signIn();
      const search = drive.url("", "search") + "?q=needle";
      await page.goto(search);
      const chosen = row(page, "note.txt");
      await chosen.click();
      const preview = page.locator(".split-detail");
      await expect(text(preview)).toHaveText("needle original");
      const edit = mode === "edit";
      const suffix = edit ? "?edit=1" : "";
      if (edit) await button(preview, "Edit").click();
      else await chosen.dblclick();
      const original = async () => {
        if (edit) await expect(editor(page)).toHaveValue("needle original");
        else await expect(text(page)).toHaveText("needle original");
      };
      await expect(page).toHaveURL(drive.url("note.txt") + suffix);
      await original();
      await drive.commit([deleted ? { kind: "delete", id, base: rev } : { kind: "move", id, base: rev, to: "kept.txt" }]);
      await drive.write("note.txt", "needle replacement");
      const replacement = await drive.stat("note.txt");
      expect(replacement.id).not.toBe(id);
      const writes = [];
      page.on("request", (request) => {
        if (request.url() === client.url + drive.base + "/commits" && request.method() === "POST") {
          writes.push(...request.postDataJSON().ops.map((op) => [op.kind, op.id]));
        }
      });

      const check = async () => {
        if (deleted) {
          await expect(page.getByText("There is nothing here", { exact: true })).toBeVisible();
          await expect(page.getByRole("link", { name: "Look in the trash" })).toBeVisible();
          await expect(editor(page)).toHaveCount(0);
          await expect(button(page, "Edit")).toHaveCount(0);
          await expect(button(page, "Save")).toHaveCount(0);
        } else {
          await original();
        }
        await expect(page).toHaveURL(drive.url(deleted ? "note.txt" : "kept.txt") + suffix);
        await expect(page.locator("main")).not.toContainText("needle replacement");
        expect(await page.evaluate(() => history.state.editID)).toBe(id);
      };
      await page.reload();
      await check();
      await page.goBack();
      await expect(page).toHaveURL(search);
      await expect(row(page, "note.txt")).toContainText("needle replacement");
      await page.goForward();
      await check();
      expect(writes).toEqual([]);

      if (!deleted) {
        if (!edit) await button(page, "Edit").click();
        await editor(page).fill("needle edited");
        await button(page, "Save").click();
        await expect(page.getByRole("status").filter({ hasText: /^Saved$/ })).toBeVisible();
        expect(writes).toEqual([["put", id]]);
        expect((await drive.stat("kept.txt")).id).toBe(id);
        expect(await drive.read("kept.txt")).toBe("needle edited");
      }
      const historyOf = async (key) => (await client.send("GET", drive.base + "/history?id=" + key)).changes.map((change) => change.kind);
      expect(await historyOf(id)).toEqual(deleted ? ["delete", "put"] : ["put", "move", "put"]);
      expect(await historyOf(replacement.id)).toEqual(["put"]);
      expect(await drive.stat("note.txt")).toMatchObject({ id: replacement.id, rev: replacement.rev });
      expect(await drive.read("note.txt")).toBe("needle replacement");
    });
  }
}
