import { expect, row, test, toast } from "./helpers.js";

const TEXT = Array.from({ length: 300 }, (_, i) => `line ${i} of a long plan`).join("\n");
const PHRASE = "line 150 of a long plan";
const START = TEXT.indexOf(PHRASE);
const MESSAGE = "Your changes to plan.txt are kept in this browser.";

test.describe("Go back returns to the same place in the editor", () => {
  let drive, id;

  const box = (page, name) => page.getByRole("textbox", { name: `Text of ${name}` });
  const place = (page, name) => box(page, name).evaluate((el) => [el.selectionStart, el.selectionEnd, el.selectionDirection, el.scrollTop]);

  const selectAndLeave = async (page) => {
    await row(page, "plan.txt").dblclick();
    await page.getByRole("button", { name: "Edit", exact: true }).click();
    await expect(box(page, "plan.txt")).toBeFocused();
    await box(page, "plan.txt").fill(`${TEXT}\nunsaved`);
    await box(page, "plan.txt").evaluate((el, [start, end]) => {
      el.setSelectionRange(start, end, "backward");
      el.scrollTop = el.scrollHeight / 3;
    }, [START, START + PHRASE.length]);
    const left = await place(page, "plan.txt");
    expect(left.slice(0, 3)).toEqual([START, START + PHRASE.length, "backward"]);
    expect(left[3]).toBeGreaterThan(0);
    await page.getByRole("button", { name: "Back", exact: true }).click();
    await expect(page).toHaveURL(drive.url());
    const { rev } = await drive.stat("plan.txt");
    await drive.commit([{ kind: "move", id, base: rev, to: "renamed.txt" }]);
    return left;
  };

  test.beforeEach(async ({ page, client, signIn }) => {
    drive = await client.drive({ "plan.txt": TEXT });
    ({ id } = await drive.stat("plan.txt"));
    await signIn();
    await page.goto(drive.url());
  });

  test("keeps the selection, its direction and the scroll after a rename", async ({ page }) => {
    const left = await selectAndLeave(page);
    await toast(page, MESSAGE).getByRole("button", { name: "Go back" }).click();
    await expect(page).toHaveURL(`${drive.url("renamed.txt")}?edit=1`);
    await expect(box(page, "renamed.txt")).toBeFocused();
    expect(await place(page, "renamed.txt")).toEqual(left);
  });

  test("leaves the focus with a person who has moved to the search field", async ({ page }) => {
    const left = await selectAndLeave(page);
    const asked = Promise.withResolvers();
    const held = Promise.withResolvers();
    await page.route("**/stat?id=*", async (route) => {
      asked.resolve();
      await held.promise;
      await route.continue();
    }, { times: 1 });
    try {
      await toast(page, MESSAGE).getByRole("button", { name: "Go back" }).click();
      await asked.promise;
      await page.getByRole("searchbox").focus();
    } finally {
      held.resolve();
    }
    await expect(box(page, "renamed.txt")).toHaveValue(`${TEXT}\nunsaved`);
    await expect(page.getByRole("searchbox")).toBeFocused();
    expect(await place(page, "renamed.txt")).toEqual(left);
  });

  test("the insertion point and scroll survive leaving from Markdown Preview", async ({ page }) => {
    await drive.write("notes.md", TEXT);
    await row(page, "notes.md").dblclick();
    await expect(page).toHaveURL(drive.url("notes.md"));
    await page.getByRole("button", { name: "Edit", exact: true }).click();
    const field = box(page, "notes.md");
    await field.fill(`${TEXT}\nunsaved`);
    await field.evaluate((el, at) => {
      el.setSelectionRange(at, at);
      el.scrollTop = el.scrollHeight / 3;
    }, START);
    const before = await place(page, "notes.md");
    expect(before[3]).toBeGreaterThan(0);
    await page.getByRole("button", { name: "Preview", exact: true }).click();
    await expect(field).toBeHidden();
    await page.getByRole("button", { name: "Back", exact: true }).click();
    await toast(page, "Your changes to notes.md").getByRole("button", { name: "Go back" }).click();
    await expect(field).toBeFocused();
    expect(await place(page, "notes.md")).toEqual(before);
    await page.keyboard.type("Next ");
    await expect(field).toHaveValue(`${TEXT.slice(0, START)}Next ${TEXT.slice(START)}\nunsaved`);
    expect(await drive.read("notes.md")).toBe(TEXT);
  });
});
