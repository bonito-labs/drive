import { expect, link, row, test, toast } from "./helpers.js";

const TYPED = "typed and not saved\n";
const OTHER = "a different file\n";
const button = (page, name) => page.getByRole("button", { name, exact: true });
const box = (page) => page.getByRole("textbox", { name: /^Text of / });

test.describe("Go back after leaving the editor", () => {
  let drive, id;
  test.beforeEach(async ({ page, client, signIn }) => {
    drive = await client.drive({ "plan.txt": "saved words\n", "notes.txt": "notes\n" });
    ({ id } = await drive.stat("plan.txt"));
    await signIn();
    await page.goto(drive.url());
  });

  const type = async (page) => {
    await row(page, "plan.txt").dblclick();
    await expect(page).toHaveURL(drive.url("plan.txt"));
    await button(page, "Edit").click();
    await expect(box(page)).toBeFocused();
    await box(page).fill(TYPED);
  };

  /** Someone renames the file, and another one takes its old name. */
  const replace = async () => {
    const { rev } = await drive.stat("plan.txt");
    await drive.commit([{ kind: "move", id, base: rev, to: "renamed.txt" }]);
    await drive.write("plan.txt", OTHER);
  };

  const goBackAndSave = async (page, message, name) => {
    await button(toast(page, message), "Go back").click();
    await expect(page).toHaveURL(`${drive.url(name)}?edit=1`);
    await expect(page.getByRole("textbox", { name: `Text of ${name}` })).toHaveValue(TYPED);
    await button(page, "Save").click();
    await expect.poll(() => drive.read(name)).toBe(TYPED);
    expect((await drive.stat(name)).id).toBe(id);
  };

  test("Back, then Go back, opens the same file with what was typed", async ({ page }) => {
    await type(page);
    await button(page, "Back").click();
    await expect(page).toHaveURL(drive.url());
    await goBackAndSave(page, "Your changes to plan.txt are kept in this browser.", "plan.txt");
  });

  test("after opening another file, Go back follows a rename and leaves the new owner of the old name alone", async ({ page }) => {
    await row(page, "notes.txt").dblclick();
    await expect(page).toHaveURL(drive.url("notes.txt"));
    await button(page, "Back").click();
    await type(page);
    await page.getByRole("searchbox").click();
    await page.getByRole("region", { name: "Recently opened" }).getByRole("link", { name: "notes.txt" }).click();
    await expect(page).toHaveURL(drive.url("notes.txt"));
    await replace();
    await goBackAndSave(page, "Your changes to plan.txt are kept in this browser.", "renamed.txt");
    expect(await drive.read("plan.txt")).toBe(OTHER);
  });

  test("Go back leads to the trash, not to another file with the old name", async ({ page, problems }) => {
    problems.allow(/status of 404 .*\/stat\?id=/);
    await type(page);
    await button(page, "Back").click();
    const { rev } = await drive.stat("plan.txt");
    const { results: [{ entry: deleted }] } = await drive.commit([{ kind: "delete", id, base: rev }]);
    await drive.write("plan.txt", OTHER);
    await button(toast(page, "Your changes to plan.txt are kept in this browser."), "Go back").click();
    await expect(page).toHaveURL(drive.url("", "trash"));
    expect(await drive.read("plan.txt")).toBe(OTHER);
    await drive.commit([{ kind: "restore", id, base: deleted.rev, to: "recovered.txt" }]);
    await page.goto(`${drive.url("recovered.txt")}?edit=1`);
    await expect(box(page)).toHaveValue(TYPED);
    expect((await drive.stat("recovered.txt")).id).toBe(id);
  });

  for (const action of ["Edit", "New note"]) {
    test(`${action}: Forward reopens the restored file with the draft after its old name is reused`, async ({ page }) => {
      const path = action === "Edit" ? "plan.txt" : "ideas.md";
      if (action === "Edit") await type(page);
      else {
        await button(page, "New").click();
        await page.getByRole("menuitem", { name: "New note…" }).click();
        await page.getByRole("dialog").getByLabel("Name").fill(path);
        await button(page, "Create note").click();
        await box(page).fill(TYPED);
      }
      await page.goBack();
      await expect(page).toHaveURL(drive.url());
      const { id, rev } = await drive.stat(path);
      const { results: [{ entry: deleted }] } = await drive.commit([{ kind: "delete", id, base: rev }]);
      await drive.write(path, OTHER);
      const replacement = await drive.stat(path);
      const to = `recovered-${path}`;
      await drive.commit([{ kind: "restore", id, base: deleted.rev, to }]);
      await expect(link(page, to)).toBeVisible();

      await page.goForward();
      await expect(page).toHaveURL(`${drive.url(to)}?edit=1`);
      await expect(box(page)).toHaveValue(TYPED);
      expect(await drive.read(to)).toBe(action === "Edit" ? "saved words\n" : "");
      await button(page, "Save").click();
      await expect.poll(() => drive.read(to)).toBe(TYPED);
      expect((await drive.stat(to)).id).toBe(id);
      expect(await drive.stat(path)).toMatchObject({ id: replacement.id, rev: replacement.rev });
      expect(await drive.read(path)).toBe(OTHER);
    });
  }

  test("Back to a typed editor URL follows the draft across drives after a rename", async ({ page, client }) => {
    const other = await client.drive({ "plan.txt": "other drive\n" });
    await page.goto(`${drive.url("plan.txt")}?edit=1`);
    await box(page).fill(TYPED);
    await page.goto(`${other.url("plan.txt")}?edit=1`);
    await expect(box(page)).toHaveValue("other drive\n");
    await replace();
    await page.goBack();
    await expect(box(page)).toHaveValue(TYPED);
    await expect(page).toHaveURL(`${drive.url("renamed.txt")}?edit=1`);
    await expect(page).toHaveTitle("renamed.txt - Bonito Drive");
    await button(page, "Save").click();
    await expect.poll(() => drive.read("renamed.txt")).toBe(TYPED);
    expect((await drive.stat("renamed.txt")).id).toBe(id);
    expect(await drive.read("plan.txt")).toBe(OTHER);
    await page.goForward();
    await expect(box(page)).toHaveValue("other drive\n");
    await expect(page).toHaveTitle("plan.txt - Bonito Drive");
  });

  test("a live deletion keeps a directly opened editor on screen", async ({ page }) => {
    await page.goto(`${drive.url("plan.txt")}?edit=1`);
    await box(page).fill(TYPED);
    const { rev } = await drive.stat("plan.txt");
    await drive.commit([{ kind: "delete", id, base: rev }]);
    await expect(page.getByText(/This file was moved to the trash/)).toBeVisible();
    await drive.write("plan.txt", OTHER);
    await expect(box(page)).toHaveValue(TYPED);
  });

  test("Back from another drive clears its title when the edited file is gone", async ({ page, client, problems }) => {
    problems.allow(/status of 404 .*\/stat\?id=/);
    const other = await client.drive({ "plan.txt": OTHER });
    await page.reload();
    await type(page);
    await page.getByRole("button", { name: /^You are/ }).click();
    await page.getByRole("menuitem", { name: "Settings…" }).click();
    await page.getByRole("navigation", { name: "Settings" }).getByRole("link", { name: "My drives" }).click();
    await page.getByRole("main", { name: "My drives" }).getByRole("link", { name: other.name }).click();
    await page.getByRole("link", { name: "Open drive" }).click();
    await expect(page).toHaveTitle(`${other.name} - Bonito Drive`);
    const { rev } = await drive.stat("plan.txt");
    await drive.commit([{ kind: "delete", id, base: rev }]);
    await page.goBack();
    await expect(page.getByRole("heading", { name: "There is nothing here" })).toBeVisible();
    await expect(page).toHaveTitle("plan.txt - Bonito Drive");
    await expect(box(page)).toHaveCount(0);
    await page.goForward();
    await expect(page).toHaveTitle(`${other.name} - Bonito Drive`);
  });

  test("a save that fails after leaving still leads back to the renamed file", async ({ page, problems }) => {
    problems.allow(/status of 500 .*\/commits$/);
    await type(page);
    const sent = Promise.withResolvers();
    const held = Promise.withResolvers();
    // A 500 is an answer, so unlike a lost connection it is not tried again.
    await page.route("**/commits", async (route) => {
      sent.resolve();
      await held.promise;
      await route.fulfill({ status: 500, json: { error: { code: "internal", message: "The server had a problem." } } });
    }, { times: 1 });
    try {
      await button(page, "Save").click();
      await sent.promise;
      await button(page, "Back").click();
      await expect(page).toHaveURL(drive.url());
      await replace();
      await expect(link(page, "renamed.txt")).toBeVisible();
      await expect(page.locator(".toast")).toHaveCount(0);
    } finally {
      held.resolve();
    }
    await goBackAndSave(page, "Your changes to plan.txt were not saved. They are kept in this browser.", "renamed.txt");
    expect(await drive.read("plan.txt")).toBe(OTHER);
  });

  test("a failed lookup leaves the draft in place and Try again finds the same file", async ({ page, problems }) => {
    problems.allow(/status of 500 .*\/stat\?id=/);
    await type(page);
    await button(page, "Back").click();
    await expect(page).toHaveURL(drive.url());
    await replace();
    await expect(link(page, "renamed.txt")).toBeVisible();
    await expect(link(page, "plan.txt")).toBeVisible();
    await page.route((url) => url.pathname === `${drive.base}/stat` && url.searchParams.get("id") === id,
      (route) => route.fulfill({ status: 500 }), { times: 1 });
    await button(toast(page, "Your changes to plan.txt are kept in this browser."), "Go back").click();
    const warning = toast(page, "Couldn’t reopen plan.txt.");
    await expect(warning.or(box(page))).toBeVisible();
    await expect(box(page)).toHaveCount(0);
    await expect(page).toHaveURL(drive.url());
    expect(await drive.read("plan.txt")).toBe(OTHER);
    await button(warning, "Try again").click();
    await expect(page.getByRole("textbox", { name: "Text of renamed.txt" })).toHaveValue(TYPED);
    await button(page, "Save").click();
    await expect.poll(() => drive.read("renamed.txt")).toBe(TYPED);
    await button(page, "Done").click();
    await expect(page).toHaveURL(drive.url("renamed.txt"));
    await page.goBack();
    await expect(page).toHaveURL(drive.url());
    await page.goto(`${drive.url("plan.txt")}?edit=1`);
    await expect(box(page)).toHaveValue(OTHER);
  });

  test("a second rename between Go back and opening the editor still follows the original ID", async ({ page }) => {
    await type(page);
    await button(page, "Back").click();
    await expect(page).toHaveURL(drive.url());
    await replace();
    await expect(link(page, "renamed.txt")).toBeVisible();
    await page.route((url) => url.pathname === `${drive.base}/stat` && url.searchParams.get("id") === id, async (route) => {
      const response = await route.fetch();
      const { rev } = await response.json();
      await drive.commit([{ kind: "move", id, base: rev, to: "final.txt" }]);
      await drive.write("renamed.txt", "second replacement");
      await route.fulfill({ response });
    }, { times: 1 });
    await goBackAndSave(page, "Your changes to plan.txt are kept in this browser.", "final.txt");
    expect(await drive.read("plan.txt")).toBe(OTHER);
    expect(await drive.read("renamed.txt")).toBe("second replacement");
  });
});
