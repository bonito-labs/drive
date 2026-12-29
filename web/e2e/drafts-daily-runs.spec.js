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

test("a review says when a file becomes a program or stops being one", async ({ page, client, signIn }) => {
  const { drive, work } = await draftOf(client, { "run.sh": "echo hi\n", "plain.sh": "echo a\n" });
  await put(drive, "stop.sh", "echo no\n", { exec: true });
  await put(drive, "same.sh", "echo one\n", { exec: true });
  await client.send("POST", `${work.base}/update`);
  await put(work, "run.sh", "echo hi\n", { exec: true });
  await put(work, "stop.sh", "echo no\n");
  await put(work, "same.sh", "echo two\n", { exec: true });
  await put(work, "plain.sh", "echo b\n");
  await put(work, "new.sh", "echo new\n", { exec: true });
  await signIn();
  await page.goto(drive.url(work.id, "drafts"));
  await expect(change(page, "plain.sh").locator(".line.add")).toContainText("echo b");
  await expect(change(page, "plain.sh")).not.toContainText("program");
  await expect(change(page, "same.sh").locator(".line.add")).toContainText("echo two");
  await expect(change(page, "same.sh")).not.toContainText("program");
  await expect(change(page, "run.sh")).toContainText("The text is the same.");
  await expect.soft(change(page, "run.sh")).toContainText("It can be run as a program.");
  await expect.soft(change(page, "new.sh")).toContainText("It can be run as a program.");
  await expect.soft(change(page, "stop.sh")).toContainText("It can no longer be run as a program.");
  await page.getByRole("button", { name: "Accept all", exact: true }).click();
  await expect(toast(page, "5 changes accepted.")).toBeVisible();
  expect((await drive.stat("run.sh")).exec).toBe(true);
  expect((await drive.stat("stop.sh")).exec).toBeFalsy();
});

test("a move can also change the run permission, while a deletion cannot", async ({ page, client, signIn }) => {
  const { drive, work } = await draftOf(client, { "before.sh": "echo hi\n" });
  await put(drive, "gone.sh", "echo old\n", { exec: true });
  await client.send("POST", `${work.base}/update`);
  const moved = await work.stat("before.sh");
  const gone = await work.stat("gone.sh");
  await work.commit([
    { kind: "move", id: moved.id, base: moved.rev, to: "after.sh" },
    { kind: "delete", id: gone.id, base: gone.rev },
  ]);
  await put(work, "after.sh", "echo hi\n", { exec: true });
  await signIn();
  await page.goto(drive.url(work.id, "drafts"));
  await expect(change(page, "after.sh")).toContainText("Moved from before.sh");
  await expect(change(page, "after.sh")).toContainText("It can be run as a program.");
  await expect(change(page, "gone.sh").locator(".line.del")).toContainText("echo old");
  await expect(change(page, "gone.sh")).not.toContainText("program");
});

async function conflictOf(client, executable) {
  const { drive, work } = await draftOf(client, { "run.sh": "first\n" });
  await put(work, "run.sh", "draft\n", { exec: executable });
  await drive.write("run.sh", "parent\n");
  const { changed } = await client.send("POST", `${work.base}/update`);
  const { entry, was, conflict } = changed[0];
  expect(Boolean(entry.exec)).toBe(executable);
  expect(was.exec).toBeFalsy();
  expect(conflict.cid).toBe(was.cid);
  expect(conflict.exec).toBeFalsy();
  return { drive, work, conflict };
}

test("when the conflict copy still matches the drive, the draft's run permission is explicit", async ({ page, client, signIn }) => {
  const { drive, work } = await conflictOf(client, true);
  await signIn();
  await page.goto(drive.url(work.id, "drafts"));
  const row = change(page, "run.sh");
  await expect(row.getByRole("button", { name: "Use the drive's" })).toBeEnabled();
  await expect(row).toContainText("Only the draft's version can be run as a program.");
  await expect(page.getByRole("button", { name: "Accept 0" })).toBeDisabled();
});

for (const executable of [true, false]) {
  test(executable ? "changing just the copy's run permission does not hide the draft's change"
    : "only the edited copy can run when both originals are plain", async ({ page, client, signIn }) => {
    const { drive, work, conflict } = await conflictOf(client, executable);
    await put(work, conflict.path, "parent\n", { exec: true });
    const { changed } = await client.send("GET", `${work.base}/review`);
    expect(changed[0].conflict.cid).toBe(changed[0].was.cid);
    expect(changed[0].conflict.exec).toBe(true);
    expect(changed[0].was.exec).toBeFalsy();
    await signIn();
    await page.goto(drive.url(work.id, "drafts"));
    const row = change(page, "run.sh");
    await expect(row.getByRole("button", { name: "Use edited copy" })).toBeEnabled();
    await expect(row.getByRole("button", { name: "Use the drive's" })).toHaveCount(0);
    await expect(row).toContainText(executable ? "Only the draft's version and the edited copy can be run as a program."
      : "Only the edited copy can be run as a program.");
    await expect(page.getByRole("button", { name: "Accept 0" })).toBeDisabled();
  });
}

test("the edited copy has its own label and supplies exactly the bytes and permission shown", async ({ page, client, signIn }) => {
  await page.setViewportSize({ width: 680, height: 640 });
  const { drive, work, conflict } = await conflictOf(client, false);
  await put(work, conflict.path, "edited\n", { exec: true });
  await signIn();
  await page.goto(drive.url(work.id, "drafts"));
  const row = change(page, "run.sh");
  await expect(row.locator(".line.del")).toContainText("edited");
  await expect(row.locator(".line.add")).toContainText("draft");
  await expect(row).toContainText("− edited copy + the draft's");
  await expect(row).not.toContainText("the drive's");
  const use = row.getByRole("button", { name: "Use edited copy" });
  await expect(use).toBeInViewport({ ratio: 1 });
  await use.press("Enter");
  const accept = page.getByRole("button", { name: "Accept change", exact: true });
  await expect(accept).toBeEnabled();
  expect(await work.paths()).toEqual(["run.sh"]);
  expect(await work.read("run.sh")).toBe("edited\n");
  expect((await work.stat("run.sh")).exec).toBe(true);
  expect(await drive.read("run.sh")).toBe("parent\n");
  expect((await drive.stat("run.sh")).exec).toBeFalsy();
  await accept.click();
  await expect(toast(page, "1 change accepted.")).toBeVisible();
  expect(await drive.read("run.sh")).toBe("edited\n");
  expect((await drive.stat("run.sh")).exec).toBe(true);
});

test("only the reviewed drive version can run after the copy loses its permission", async ({ page, client, signIn }) => {
  const { drive, work } = await draftOf(client, { "run.sh": "first\n" });
  await put(drive, "run.sh", "first\n", { exec: true });
  await client.send("POST", `${work.base}/update`);
  await put(work, "run.sh", "draft\n");
  await put(drive, "run.sh", "parent\n", { exec: true });
  const { changed } = await client.send("POST", `${work.base}/update`);
  const { entry, was, conflict } = changed[0];
  expect(entry.exec).toBeFalsy();
  expect(was.exec).toBe(true);
  expect(conflict.exec).toBe(true);
  await put(work, conflict.path, "parent\n");
  await signIn();
  await page.goto(drive.url(work.id, "drafts"));
  const row = change(page, "run.sh");
  await expect(row.getByRole("button", { name: "Use edited copy" })).toBeEnabled();
  await expect(row).toContainText("Only the reviewed drive version can be run as a program.");
  await expect(page.getByRole("button", { name: "Accept 0" })).toBeDisabled();
  expect((await drive.stat("run.sh")).exec).toBe(true);
});
