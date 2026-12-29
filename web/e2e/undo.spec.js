import { Client, dialog, expect, test, toast } from "./helpers.js";

const content = (text) => ({ size: Buffer.byteLength(text), inline: Buffer.from(text).toString("base64") });

test.describe("what an agent did", () => {
  let drive, agent;
  test.beforeEach(async ({ client }) => {
    drive = await client.drive({ "plan.md": "one\ntwo\nthree\n", "notes.txt": "mine\n", ...Object.fromEntries(Array.from({ length: 60 }, (_, i) => [`old/${i}.txt`, `${i}`])) });
    const { secret } = await client.send("POST", "/v1/tokens", { label: "Helper", kind: "agent", grants: [{ drive: drive.id, write: true }] });
    const bot = new Client({ url: client.url, token: secret });
    agent = (session, ops) => bot.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), ops }, { "Bonito-Session": session });
  });

  test("a session is undone around later edits, and brought back", async ({ page, signIn }) => {
    const [plan, notes] = [await drive.stat("plan.md"), await drive.stat("notes.txt")];
    await agent("s1", [{ kind: "put", path: "plan.md", base: plan.rev, content: content("one\nTWO\nthree\n") }, { kind: "put", path: "made.txt", content: content("x") }]);
    await agent("s1", [{ kind: "move", id: notes.id, base: notes.rev, to: "renamed.txt" }]);
    await drive.write("plan.md", "one\nTWO\nthree\nfour, by me\n");
    await signIn();
    await page.goto(drive.url("", "activity"));
    await page.getByRole("grid", { name: "Activity" }).getByRole("row").filter({ hasText: "plan.md" }).filter({ hasText: "Helper" }).click();
    await page.getByRole("button", { name: /^Undo what .* did: / }).click();
    await expect(dialog(page).getByRole("list", { name: "Will be put back" }).getByRole("listitem")).toHaveCount(2);
    await expect(dialog(page).getByRole("list", { name: "Will go to the trash" }).getByRole("listitem")).toContainText("made.txt");
    await dialog(page).getByRole("button", { name: "Undo", exact: true }).click();
    await expect(toast(page, "Undone")).toBeVisible();
    expect(await drive.read("plan.md")).toBe("one\ntwo\nthree\nfour, by me\n");
    expect((await drive.paths()).filter((path) => !path.startsWith("old/"))).toEqual(["notes.txt", "plan.md"]);
    await toast(page, "Undone").getByRole("button", { name: "Undo" }).click();
    await expect(toast(page, "Brought back")).toBeVisible();
    expect(await drive.read("plan.md")).toBe("one\nTWO\nthree\nfour, by me\n");
  });

  test("undo takes back the change on the screen, and offers the whole session beside it", async ({ page, signIn }) => {
    await agent("s1", [{ kind: "put", path: "first.txt", content: content("1") }]);
    // Somebody edits what the agent made, so its later work is a change of its own.
    await drive.write("first.txt", "1, and mine");
    const first = await drive.stat("first.txt");
    await agent("s1", [{ kind: "put", path: "first.txt", base: first.rev, content: content("2") }, { kind: "put", path: "second.txt", content: content("2") }]);
    await signIn();
    await page.goto(drive.url("", "activity"));
    const button = page.getByRole("button", { name: /^Undo what .* did: / });
    await expect(button).toHaveText("Undo 2 files…");
    await page.getByRole("grid", { name: "Activity" }).getByRole("row").filter({ hasText: "Added first.txt" }).click();
    await expect(button).toHaveText("Undo 1 file…");
    await page.getByRole("grid", { name: "Activity" }).getByRole("row").filter({ hasText: "first.txt and 1 other file" }).click();
    await button.click();
    const list = (name) => dialog(page).getByRole("list", { name }).getByRole("listitem");
    await expect(list("Will be put back")).toContainText(["first.txt"]);
    await expect(list("Will go to the trash")).toContainText(["second.txt"]);
    await dialog(page).getByRole("button", { name: /^Review session \(\d+\)$/ }).click();
    await expect(dialog(page).getByRole("heading", { name: "Undo Helper’s session?" })).toBeVisible();
    await expect(dialog(page).getByRole("button", { name: /^Undo \d+ items?$/ })).toBeVisible();
    await expect(dialog(page)).toContainText("from this session");
    await dialog(page).getByRole("button", { name: "Only this change" }).click();
    await expect(dialog(page).getByRole("heading", { name: "Undo Helper’s change?" })).toBeVisible();
    await expect(dialog(page)).not.toContainText("from this session");
    await dialog(page).getByRole("button", { name: "Undo", exact: true }).click();
    await expect(toast(page, "Undone")).toBeVisible();
    expect(await drive.read("first.txt")).toBe("1, and mine");
    expect(await drive.paths()).not.toContain("second.txt");
  });

  test("a file’s Activity can review and undo the whole session", async ({ page, signIn }) => {
    await agent("s1", [{ kind: "put", path: "first.txt", content: content("1") }]);
    await agent("s1", [{ kind: "put", path: "second.txt", content: content("2") }]);
    await signIn();
    await page.goto(drive.url("second.txt", "activity"));
    await page.getByRole("button", { name: /^Undo what Helper did: / }).click();
    const preview = dialog(page);
    await expect(preview.getByRole("listitem")).toHaveText(["second.txt"]);
    await preview.getByRole("button", { name: "Review session (2)" }).click();
    await expect(preview.getByRole("listitem")).toHaveText(["first.txt", "second.txt"]);
    await preview.getByRole("button", { name: "Undo 2 items", exact: true }).click();
    await expect(toast(page, "Undone")).toBeVisible();
    expect(await drive.paths()).not.toContain("first.txt");
    expect(await drive.paths()).not.toContain("second.txt");
  });

  test("undo shows the file and folder once and keeps the action in view", async ({ page, signIn }) => {
    await drive.commit([{ kind: "mkdir", path: "Meetings" }]);
    const path = "Meetings/Summary for Monday.md";
    await agent("s1", [{ kind: "put", path, content: content("summary") }]);
    await signIn();
    await page.goto(drive.url("", "activity"));
    await page.getByRole("button", { name: /^Undo what Helper did: / }).click();
    const preview = dialog(page);
    await expect(preview.getByRole("listitem")).toHaveText(path);
    await expect(preview.getByText("Move this file to Trash.")).toBeVisible();
    await expect(preview.getByText(/Writers who share it cannot be undone separately/)).toBeVisible();
    await expect(preview).not.toContainText("Later edits stay intact.");
    for (const width of [1280, 640]) {
      await page.setViewportSize({ width, height: 568 });
      await expect(preview.getByRole("button", { name: "Undo", exact: true })).toBeInViewport({ ratio: 1 });
      expect(await preview.evaluate((el) => el.scrollWidth - el.clientWidth)).toBe(0);
    }
  });

  test("undo keeps scope and actions inside a narrow dialog when warnings stack", async ({ page, signIn }) => {
    const path = "shared/תוכנית-הרבעון-הרביעי-אישור-משותף-ולאחר-שחזור-נתונים-סופי.md";
    const file = content("synthetic shared content\n");
    const { seq } = await agent("s-stack", [{ kind: "put", path, content: file }]);
    // Second save requests the same creation so the server flags shared_create.
    await drive.commit([{ kind: "put", path, content: file }]);
    const first = await drive.client.send("POST", `${drive.base}/undo`, { seqs: [seq], dry_run: true, review: "" });
    const undone = await drive.client.send("POST", `${drive.base}/undo`, { seqs: [seq], review: first.review });
    const back = await drive.client.send("POST", `${drive.base}/undo`, { seqs: undone.commits, dry_run: true, review: "" });
    await drive.client.send("POST", `${drive.base}/undo`, { seqs: undone.commits, review: back.review });

    await signIn();
    await page.goto(`${drive.url("", "activity")}?item=group%2F${seq}`);
    for (const vp of [{ width: 640, height: 400 }, { width: 900, height: 540 }]) {
      await page.setViewportSize(vp);
      await page.getByRole("button", { name: /^Undo what Helper did: / }).click();
      const preview = dialog(page);
      await expect(preview.getByText(/Commit \d+ brought back work.*undo it again/)).toBeInViewport({ ratio: 1 });
      await expect(preview.getByRole("button", { name: "Cancel" })).toBeInViewport({ ratio: 1 });
      await expect(preview.getByRole("button", { name: "Undo", exact: true })).toBeInViewport({ ratio: 1 });
      expect(await preview.evaluate((el) => el.scrollWidth - el.clientWidth)).toBe(0);
      expect(await preview.evaluate((el) => el.scrollHeight - el.clientHeight)).toBe(0);
      await preview.getByRole("button", { name: "Cancel" }).click();
    }
  });

  test("a large delete waits until a person decides", async ({ page, client, signIn }) => {
    const { entries } = await client.send("GET", `${drive.base}/entries?folder=old&limit=1000`);
    const all = entries.map(({ id, rev }) => ({ kind: "delete", id, base: rev }));
    const left = async () => (await client.send("GET", `${drive.base}/entries?folder=old&limit=1000`)).entries.length;
    await expect(agent("s1", all)).rejects.toThrow(/held/);
    await signIn();
    await page.goto(drive.url());
    const needs = page.getByRole("link", { name: /^Needs you/ });
    await needs.click();
    await expect(page.getByRole("row").filter({ hasText: "Delete 60 files" })).toContainText("Helper");
    await page.getByRole("button", { name: "Keep the files" }).click();
    await expect(toast(page, "The files are kept.")).toBeVisible();
    expect(await left()).toBe(60);

    await expect(agent("s2", all)).rejects.toThrow(/held/);
    await page.reload();
    await page.getByRole("button", { name: "Delete them" }).click();
    await expect(toast(page, "Deleted.")).toBeVisible();
    expect(await left()).toBe(0);
  });
});
