import { Client, dialog, expect, forgive, link, test, toast } from "./helpers.js";

const put = (path, text = "draft", base = 0) => ({
  kind: "put", path, base, content: { size: Buffer.byteLength(text), inline: Buffer.from(text).toString("base64") },
});

async function workingSession(client) {
  const drive = await client.drive();
  const { secret } = await client.send("POST", "/v1/tokens", { label: "Helper", kind: "agent", grants: [{ drive: drive.id, write: true }] });
  const bot = new Client({ url: client.url, token: secret });
  const commit = (ops) => bot.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), ops }, { "Bonito-Session": "working" });
  return { drive, commit };
}

const undo = (page) => dialog(page).getByRole("button", { name: "Undo", exact: true });
const trash = (page) => dialog(page).getByRole("list", { name: "Will go to the trash" }).getByRole("listitem");

async function preview(page, drive) {
  await page.goto(drive.url("", "activity"));
  await page.getByRole("button", { name: /^Undo what .* did: / }).click();
}

// Keep the original preview response shape when testing older servers.
async function originalPreview(page, drive, omitSeqs = false) {
  await page.route(`**${drive.base}/undo`, async (route) => {
    const response = await route.fetch();
    const { seqs, commits, done, left } = await response.json();
    await route.fulfill({ response, json: { seqs: omitSeqs ? undefined : seqs, commits, done, left } });
  }, { times: 1 });
  await preview(page, drive);
}

test("Undo covers the reviewed session across groups, even if the agent keeps working", async ({ client, page, signIn }) => {
  const { drive, commit } = await workingSession(client);
  const first = await commit([put("first.txt")]);
  await drive.write("mine.txt", "mine");
  const second = await commit([put("second.txt")]);
  await signIn();
  await preview(page, drive);
  await expect(trash(page)).toHaveText(["first.txt", "second.txt"]);

  const later = Array.from({ length: 25 }, (_, i) => `later-${i}.txt`);
  await commit(later.map((path) => put(path)));
  await expect(trash(page)).toHaveText(["first.txt", "second.txt"]);
  // The preview of the whole session can still be on its way.
  const apply = page.waitForRequest((r) => r.url().endsWith(`${drive.base}/undo`) && !r.postDataJSON().dry_run);
  await undo(page).click();
  await expect(toast(page, "Undone.")).toBeVisible();
  expect(await drive.paths()).toEqual(["mine.txt", ...later].sort());
  expect((await apply).postDataJSON()).toMatchObject({ session: "working", seqs: [first.seq, second.seq] });
  await toast(page, "Undone.").getByRole("button", { name: "Undo" }).click();
  await expect(toast(page, "Brought back.")).toBeVisible();
  expect(await drive.paths()).toEqual(["first.txt", "mine.txt", "second.txt", ...later].sort());
});

test("Undo leaves a conflicting file and a later edit by the same agent alone", async ({ client, page, signIn }) => {
  const { drive, commit } = await workingSession(client);
  await commit([put("mine.txt")]);
  await drive.write("mine.txt", "my changes");
  const { seq } = await commit([put("editing.txt"), put("done.txt")]);
  await signIn();
  await originalPreview(page, drive);
  await expect(dialog(page).getByRole("list", { name: "Will be left alone" })).toContainText("mine.txt");
  await expect(trash(page)).toHaveText(["done.txt", "editing.txt"]);
  await commit([put("editing.txt", "new work", seq)]);
  await undo(page).click();
  await expect(toast(page, "Undone.")).toBeVisible();
  expect(await drive.paths()).toEqual(["editing.txt", "mine.txt"]);
  expect(await drive.read("editing.txt")).toBe("new work");
  expect(await drive.read("mine.txt")).toBe("my changes");
  await expect(toast(page, "2 files left as they are.")).toBeVisible();
});

test("a session preview without commit numbers cannot authorize a live session undo", async ({ client, page, signIn }) => {
  const { drive, commit } = await workingSession(client);
  await commit([put("reviewed.txt")]);
  await signIn();
  await originalPreview(page, drive, true);
  await expect(trash(page)).toContainText("reviewed.txt");
  await expect(dialog(page).getByRole("alert")).toContainText("preview");
  await expect(undo(page)).toHaveCount(0);
  await dialog(page).getByRole("button", { name: "Try again" }).click();
  await undo(page).click();
  await expect(toast(page, "Undone.")).toBeVisible();
  expect(await drive.paths()).toEqual([]);
});

test("a preview does not preserve an editor's permission to undo", async ({ client, page, problems }) => {
  const { drive, commit } = await workingSession(client);
  await commit([put("reviewed.txt")]);
  const { url } = await client.send("POST", drive.base + "/invites", { role: "editor" });
  await page.goto(url);
  await page.getByLabel("Your name").fill("Undo reviewer");
  await page.getByRole("button", { name: "Join", exact: true }).click();
  await expect(link(page, "reviewed.txt")).toBeVisible();
  forgive(problems);
  const { members } = await client.send("GET", drive.base + "/members");
  const editor = members.find((member) => member.role === "editor");
  await preview(page, drive);
  await expect(trash(page)).toContainText("reviewed.txt");
  await page.route(`**${drive.base}/undo`, async (route) => {
    await client.send("PUT", drive.base + "/members/" + editor.user.id, { role: "viewer" });
    await route.continue();
  }, { times: 1 });
  await undo(page).click();
  await expect(toast(page, "Nothing was changed.")).toBeVisible();
  expect(await drive.read("reviewed.txt")).toBe("draft");
});
