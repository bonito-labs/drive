import { Client, Drive, expect, test, toast } from "./helpers.js";

test.use({ seed: "empty" });

async function draftOf(client, files) {
  const drive = await client.drive(files);
  const { secret } = await client.send("POST", "/v1/tokens", { label: "Codex", kind: "agent", grants: [{ drive: drive.id, write: true }] });
  const bot = new Client({ url: client.url, token: secret });
  const { id, name } = await bot.send("POST", `${drive.base}/drafts`, { name: "Daily work" });
  return { drive, work: new Drive(bot, id, name) };
}

const put = async (on, path, text, more = {}) => {
  const base = await on.stat(path).then((entry) => entry.rev, () => 0);
  const bytes = Buffer.from(text);
  await on.commit([{ kind: "put", path, base, content: { size: bytes.length, inline: bytes.toString("base64") }, ...more }]);
};
const change = (page, path) => page.getByRole("region", { name: new RegExp(`^\\w+ ${path}$`) });

test("a review does not call a long file the same when only its start was compared", async ({ page, client, signIn }) => {
  const long = "a line of the log\n".repeat(32_000);
  const { drive, work } = await draftOf(client, { "app.log": "", "short.log": "one\n" });
  await drive.write("app.log", long);
  await client.send("POST", `${work.base}/update`);
  await work.write("app.log", `${long}a new line at the end\n`);
  await put(work, "short.log", "one\n", { exec: true });
  await signIn();
  await page.goto(drive.url(work.id, "drafts"));
  const app = change(page, "app.log");
  await expect(change(page, "short.log")).toContainText("The text is the same.");
  await expect(app).toContainText("Only the start of the file is compared.");
  await expect.soft(app).not.toContainText("The text is the same.");
  await expect.soft(app.locator(".change-counts")).toHaveText("");
  await expect.soft(app).toContainText("What is after it is not shown here.");
  await page.getByRole("button", { name: "Accept all", exact: true }).click();
  await expect(toast(page, "2 changes accepted.")).toBeVisible();
  expect(await drive.read("app.log")).toContain("a new line at the end");
});

test("a comparison cutoff in the middle of a line is not the end of the file", async ({ page, client, signIn }) => {
  const { drive, work } = await draftOf(client, { "brief.txt": "Last line" });
  const prefix = ("a".repeat(63) + "\n").repeat(8191);
  await drive.write("changes.log", prefix + "b".repeat(64) + "\nSame ending\n");
  await client.send("POST", work.base + "/update");
  // The first 512 KiB now end with a newline. Both complete files already did.
  await work.write("changes.log", prefix + "b".repeat(63) + "\nSame ending\n");
  await work.write("brief.txt", "Last line\n");
  await signIn();
  await page.goto(drive.url(work.id, "drafts"));
  const note = "A newline was added at the end of the file.";
  await expect(change(page, "brief.txt")).toContainText(note);
  const log = change(page, "changes.log");
  await expect(log).toContainText("Only the start of the file is compared.");
  await expect(log).not.toContainText(note);
  await expect(log.locator(".line.add")).toHaveCount(1);
  await expect(log.locator(".change-counts")).toHaveText("");
});
