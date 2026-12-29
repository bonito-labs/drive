import { Client, expect, link, test, toast } from "./helpers.js";

const button = (page, name) => page.getByRole("button", { name, exact: true });
const path = (i) => `Readings/station-${i}.csv`;

async function pending(client, count, agent) {
  // Existing measurements count even when a device deletes the copies it just made.
  const drive = await client.drive({ "outside.txt": "before" });
  const content = { size: 6, inline: Buffer.from("before").toString("base64") };
  await drive.commit(Array.from({ length: count }, (_, i) => ({ kind: "put", path: path(i), content })));
  const { seq } = await client.send("GET", drive.base);
  let sender = client;
  if (agent) {
    const { secret } = await client.send("POST", "/v1/tokens", { label: "Cleanup", kind: "agent", grants: [{ drive: drive.id, write: true }] });
    sender = new Client({ url: client.url, token: secret });
  }
  await expect(sender.send("POST", drive.base + "/commits", {
    key: crypto.randomUUID(), deletes: "hold", ops: [{ kind: "delete", path: "Readings", base: seq }],
  })).rejects.toThrow(/held/);
  return drive;
}

test("a review distinguishes the original request from the files still at risk", async ({ page, browser, client, signIn, problems }) => {
  const drive = await pending(client, 516, true);
  await drive.write(path(0), "edited while waiting");
  await signIn();
  await page.goto(drive.url("", "needs"));
  await expect(page.getByRole("row", { name: /Delete 516 files/ })).toBeVisible();
  await expect(page.getByRole("heading", { name: "Delete 515 files" })).toBeVisible();
  const note = page.getByText("The request covered 516 files. 1 file will be kept because it changed or was added later.");
  await expect(note).toBeVisible();
  await expect(button(page, "Delete all 515")).toBeEnabled();

  const { url } = await client.send("POST", drive.base + "/invites", { role: "viewer" });
  const context = await browser.newContext();
  try {
    const viewer = await context.newPage();
    viewer.on("pageerror", (error) => problems.seen.push(error.message));
    await viewer.goto(url);
    await viewer.getByLabel("Your name").fill("Vic Jones");
    await viewer.getByRole("button", { name: "Join", exact: true }).click();
    await expect(link(viewer, "outside.txt")).toBeVisible();
    await viewer.goto(drive.url("", "needs"));
    await expect(viewer.getByText("Nothing needs you")).toBeVisible();
    await expect(viewer.getByText(/The request covered/)).toHaveCount(0);
    await expect(button(viewer, "Delete all 515")).toHaveCount(0);
  } finally {
    await context.close();
  }

  await page.setViewportSize({ width: 640, height: 568 });
  await expect(note).toBeInViewport({ ratio: 1 });
  await expect(button(page, "Delete all 515")).toBeInViewport({ ratio: 1 });
  await button(page, "Keep the files").click();
  await expect(toast(page, "The files are kept.")).toBeVisible();
  expect((await drive.paths()).filter((name) => name.endsWith(".csv"))).toHaveLength(516);
  expect(await drive.read(path(0))).toBe("edited while waiting");
});

test("a device request shows the count once when all the files change", async ({ page, client, signIn }) => {
  const drive = await pending(client, 21, false);
  await signIn();
  await page.goto(drive.url("", "needs"));
  await expect(button(page, "Delete them")).toBeEnabled();
  await expect(page.getByText(/The request covered/)).toHaveCount(0);
  const trash = page.getByText("You can restore these files from Trash.");
  await expect(trash).toBeVisible();
  const { seq } = await client.send("GET", drive.base);
  const content = { size: 3, inline: Buffer.from("new").toString("base64") };
  await drive.commit(Array.from({ length: 21 }, (_, i) => ({ kind: "put", path: path(i), base: seq, content })));
  await page.reload();
  await expect(page.getByText("No files will be deleted.")).toBeVisible();
  await expect(trash).toHaveCount(0);
  await expect(page.getByText("All 21 files will be kept because they changed or were added later.")).toBeVisible();
  await expect(page.getByRole("button", { name: /^Delete/ })).toHaveCount(0);
  await button(page, "Keep the files").click();
  await expect(toast(page, "The files are kept.")).toBeVisible();
});

test("a new batch in the list does not relabel a preview already open", async ({ page, client, signIn }) => {
  const drive = await pending(client, 21, false);
  await signIn();
  await page.goto(drive.url("", "needs"));
  await expect(button(page, "Delete them")).toBeEnabled();
  const content = { size: 6, inline: Buffer.from("before").toString("base64") };
  await drive.commit(Array.from({ length: 21 }, (_, i) => ({ kind: "put", path: `Later/${i}.csv`, content })));
  const { seq } = await client.send("GET", drive.base);
  await expect(client.send("POST", drive.base + "/commits", {
    key: crypto.randomUUID(), deletes: "hold", ops: [{ kind: "delete", path: "Later", base: seq }],
  })).rejects.toThrow(/held/);
  await expect(page.getByRole("row", { name: /Delete 42 files/ })).toBeVisible();
  await expect(page.getByRole("heading", { name: "Delete 21 files" })).toBeVisible();
  await expect(page.getByText(/The request covered/)).toHaveCount(0);
});

test("a change that waits says how many files it is about, not how many folders and moves", async ({ page, client, signIn }) => {
  const drive = await client.drive(Object.fromEntries(Array.from({ length: 30 }, (_, i) => [`notes/${i}/a.md`, "x"])));
  const { rev } = await client.send("GET", `${drive.base}/rules`);
  await client.send("PUT", `${drive.base}/rules`, { rev, rules: [{ id: "own", name: "Agents ask first", where: ["**"], effect: "hold" }] });
  const { secret } = await client.send("POST", "/v1/tokens", { label: "Codex", kind: "agent", grants: [{ drive: drive.id, write: true }] });
  const bot = new Client({ url: client.url, token: secret });
  const notes = await drive.stat("notes");
  const ask = (op) => expect(bot.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), ops: [op] })).rejects.toThrow(/held/);
  await ask({ kind: "move", id: notes.id, base: notes.rev, to: "archive" });
  await signIn();
  await page.goto(drive.url("", "needs"));
  await expect(page.getByRole("row", { name: "a.md and 29 more" })).toBeVisible();
  await expect(page.getByRole("heading", { name: "Change a.md and 29 more" })).toBeVisible();
});

test("a request with one file left to delete offers recovery only for that file", async ({ page, client, signIn }) => {
  const drive = await pending(client, 21, false);
  const { seq } = await client.send("GET", drive.base);
  const content = { size: 3, inline: Buffer.from("new").toString("base64") };
  await drive.commit(Array.from({ length: 20 }, (_, i) => ({ kind: "put", path: path(i), base: seq, content })));
  await signIn();
  await page.goto(drive.url("", "needs"));
  await expect(page.getByRole("heading", { name: "Delete 1 file", exact: true })).toBeVisible();
  await expect(page.getByText("You can restore this file from Trash.")).toBeVisible();
  await button(page, "Delete them").click();
  await expect(toast(page, "Deleted. Restore from Trash if needed.")).toBeVisible();
  expect((await drive.paths()).filter((name) => name.endsWith(".csv")).sort()).toEqual(Array.from({ length: 20 }, (_, i) => path(i)).sort());
});
