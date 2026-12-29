import { Client, expect, row, test } from "./helpers.js";

const content = (text) => ({ size: Buffer.byteLength(text), inline: Buffer.from(text).toString("base64") });
const feed = (page) => page.getByRole("grid", { name: "Activity" }).getByRole("row");

test.describe("the activity of one file", () => {
  let drive, agent;
  test.beforeEach(async ({ client }) => {
    drive = await client.drive({ "Drafts/": "", "Reports/": "" });
    const { secret } = await client.send("POST", "/v1/tokens", { label: "Helper", kind: "agent", grants: [{ drive: drive.id, write: true }] });
    const bot = new Client({ url: client.url, token: secret });
    agent = (session, ops) => bot.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), ops }, { "Bonito-Session": session });
    await agent("s1", [{ kind: "put", path: "Drafts/plan.md", content: content("by the agent\n") }, { kind: "put", path: "Drafts/other.md", content: content("other\n") }]);
  });
  const move = async (from, to) => { const { id, rev } = await drive.stat(from); await drive.commit([{ kind: "move", id, base: rev, to }]); };

  test("still says which agent wrote a file that was renamed since", async ({ page, signIn }) => {
    await move("Drafts/plan.md", "Reports/final.md");
    await drive.write("Drafts/plan.md", "another file under the old name\n");
    await signIn();
    await page.goto(drive.url("Reports"));
    await row(page, "final.md").click({ button: "right" });
    await page.getByRole("menuitem", { name: "Show activity" }).click();
    await expect(feed(page).filter({ hasText: "Helper" })).toHaveText(/Added plan\.md/);
    await expect(page.getByRole("status").filter({ hasText: "Only" })).toHaveText(/Only Reports\/final\.md, earlier Drafts\/plan\.md/);
    await expect(feed(page).filter({ hasText: "Moved final.md" })).toBeVisible();
    await expect(page.getByRole("grid", { name: "Activity" })).not.toContainText("other");

    // The file now under the old name has a history of its own.
    await page.goto(drive.url("Drafts/plan.md", "activity"));
    await expect(feed(page).filter({ hasText: "Added plan.md" })).toBeVisible();
    await expect(page.getByRole("grid", { name: "Activity" })).not.toContainText("Helper");
    await expect(page.getByRole("grid", { name: "Activity" })).not.toContainText("final.md");
  });

  test("covers a file whose folder was renamed", async ({ page, signIn }) => {
    await move("Drafts", "Archive");
    await signIn();
    await page.goto(drive.url("Archive/plan.md", "activity"));
    await expect(feed(page).filter({ hasText: "Helper" })).toHaveText(/Added plan\.md/);
    await expect(page.getByRole("status").filter({ hasText: "Only" })).toHaveText(/Only Archive\/plan\.md, earlier Drafts\/plan\.md/);
  });

  test("an old address, and an open page, follow the file to its new name", async ({ page, problems, signIn }) => {
    await signIn();
    await page.goto(drive.url("Drafts/plan.md", "activity"));
    await expect(feed(page).filter({ hasText: "Helper" })).toBeVisible();
    await move("Drafts/plan.md", "Reports/final.md");
    const { id, rev } = await drive.stat("Reports/final.md");
    await agent("s2", [{ kind: "put", id, path: "Reports/final.md", base: rev, content: content("changed later\n") }]);
    const all = async () => {
      await expect(feed(page).filter({ hasText: "Changed final.md" })).toContainText("Helper");
      await expect(feed(page).filter({ hasText: "Added plan.md" })).toContainText("Helper");
      await expect(page.getByRole("status").filter({ hasText: "Only" })).toHaveText(/Only Reports\/final\.md, earlier Drafts\/plan\.md/);
    };
    await all();
    problems.allow(/status of 404 .*\/stat\?path=/);
    await page.reload();
    await all();
  });

  test("reaches past the first page to the agent that began a renamed file", async ({ page, signIn }) => {
    await move("Drafts/plan.md", "Reports/final.md");
    for (let i = 0; i < 205; i++) await drive.write("Reports/final.md", `${i}\n`);
    await signIn();
    await page.goto(drive.url("Reports/final.md", "activity"));
    await expect(feed(page).filter({ hasText: "Added plan.md" })).toContainText("Helper");
  });

  test("a folder still shows what happened in it, and a deleted file what happened to it", async ({ page, problems, signIn }) => {
    await signIn();
    await page.goto(drive.url("Drafts", "activity"));
    await expect(feed(page).filter({ hasText: "Added 2 files" })).toContainText("Helper");
    const { id, rev } = await drive.stat("Drafts/other.md");
    await drive.commit([{ kind: "delete", id, base: rev }]);
    await expect(feed(page).filter({ hasText: "Moved other.md to the trash" })).toBeVisible();
    problems.allow(/status of 404 .*\/stat\?(path|id)=/);
    await page.goto(drive.url("Drafts/other.md", "activity"));
    await expect(feed(page).filter({ hasText: "Moved other.md to the trash" })).toBeVisible();
    await expect(feed(page).filter({ hasText: "Added other.md" })).toContainText("Helper");
  });
});
