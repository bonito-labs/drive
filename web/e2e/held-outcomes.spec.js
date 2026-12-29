import { Client, expect, test, toast } from "./helpers.js";

const put = (path, text, options = {}) => ({
  kind: "put", path, content: { size: Buffer.byteLength(text), inline: Buffer.from(text).toString("base64") }, ...options,
});

async function ask(client, drive, ...ops) {
  const { rev } = await client.send("GET", `${drive.base}/rules`);
  await client.send("PUT", `${drive.base}/rules`, { rev, rules: [{ id: "ask-first" }] });
  const { secret } = await client.send("POST", "/v1/tokens", { label: "Helper", kind: "agent", grants: [{ drive: drive.id, write: true }] });
  const bot = new Client({ url: client.url, token: secret });
  await expect(bot.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), ops })).rejects.toThrow(/held/);
}

test("a merge shows the edit against its base and preserves the newer line", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "plan.md": "first\nsecond\nthird\n" });
  const { id, rev: base } = await drive.stat("plan.md");
  await ask(client, drive, put("plan.md", "sent\nsecond\nthird\n", { id, base, on_conflict: "merge" }));
  await drive.write("plan.md", "first\nsecond\ntheirs\n");
  await signIn();
  await page.goto(drive.url("", "needs"));
  const edit = page.getByRole("region", { name: "Merge plan.md" });
  await expect(edit).toContainText(`revision ${base}`);
  await expect(edit.locator(".line.del")).toHaveCount(1);
  await expect(edit.locator(".line.del")).toContainText("first");
  await expect(edit.locator(".line.add")).toContainText("sent");
  await page.getByRole("button", { name: "Allow" }).click();
  await expect(toast(page, "Allowed.")).toBeVisible();
  expect(await drive.read("plan.md")).toBe("sent\nsecond\ntheirs\n");
});

test("a reused path gets a conflict copy without removing the replacement", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "plan.md": "old\n" });
  const { rev: base } = await drive.stat("plan.md");
  await ask(client, drive, put("plan.md", "sent\n", { base, on_conflict: "copy" }));
  await drive.commit([{ kind: "move", path: "plan.md", to: "away.md", base }, put("plan.md", "replacement\n")]);
  await signIn();
  await page.goto(drive.url("", "needs"));
  const copy = page.getByRole("region", { name: "Conflict copy plan.md" });
  await expect(copy.locator(".line.add")).toContainText("sent");
  await expect(copy.locator(".line.del")).toHaveCount(0);
  await page.getByRole("button", { name: "Allow" }).click();
  await expect(toast(page, "Allowed.")).toBeVisible();
  expect(await drive.read("away.md")).toBe("old\n");
  expect(await drive.read("plan.md")).toBe("replacement\n");
  const saved = (await drive.paths()).filter((path) => path.includes("(conflict"));
  expect(saved).toHaveLength(1);
  expect(await drive.read(saved[0])).toBe("sent\n");
});

test("a stale request cannot replace a different file or apply the other edit", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "plan.md": "old\n" });
  const { rev: base } = await drive.stat("plan.md");
  await ask(client, drive, put("plan.md", "sent\n", { base }), put("also.md", "another\n"));
  await drive.write("plan.md", "theirs\n");
  await signIn();
  await page.goto(drive.url("", "needs"));
  await expect(page.getByText(/Approving this request would change nothing/)).toBeVisible();
  await expect(page.locator(".line.del, .line.add")).toHaveCount(0);
  await page.getByRole("button", { name: "Close request" }).click();
  await expect(toast(page, "Nothing was changed.")).toBeVisible();
  expect(await drive.paths()).toEqual(["plan.md"]);
  expect(await drive.read("plan.md")).toBe("theirs\n");
});

for (const width of [1280, 640]) {
  test(`the review distinguishes a kept folder and a kept file from deletions at ${width}px`, async ({ page, client, signIn }) => {
    const drive = await client.drive({ "old/a.txt": "a", "old/b.txt": "b", "keep.txt": "first", "drop.txt": "last" });
    const { seq: base } = await client.send("GET", drive.base);
    await ask(client, drive, ...["old", "keep.txt", "drop.txt"].map((path) => ({ kind: "delete", path, base })));
    await drive.commit([{ kind: "mkdir", path: "old/empty" }, put("keep.txt", "later", { base })]);
    await page.setViewportSize({ width, height: 720 });
    await signIn();
    await page.goto(drive.url("", "needs"));
    await expect(page.getByRole("region", { name: "Folder stays old" })).toBeVisible();
    await expect(page.getByRole("region", { name: "Kept keep.txt" })).toBeVisible();
    await expect(page.getByRole("region", { name: "Deleted drop.txt" })).toBeVisible();
    const files = page.getByRole("list", { name: "What would be deleted" });
    await expect(files).toContainText("old/a.txt");
    await expect(files).not.toContainText("keep.txt");
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
    await page.getByRole("button", { name: "Allow" }).click();
    await expect(toast(page, "Allowed.")).toBeVisible();
    expect(await drive.paths()).toEqual(["keep.txt", "old/", "old/empty/"]);
    expect(await drive.read("keep.txt")).toBe("later");
  });
}
