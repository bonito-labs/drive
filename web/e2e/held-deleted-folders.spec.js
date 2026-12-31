import { Client, expect, test, toast } from "./helpers.js";

const roots = (page) => page.getByRole("list", { name: "Going to the trash" });
const content = { size: 6, inline: Buffer.from("before").toString("base64") };

async function agent(client, drive) {
  const { secret } = await client.send("POST", "/v1/tokens", { label: "Helper", kind: "agent", grants: [{ drive: drive.id, write: true }] });
  return new Client({ url: client.url, token: secret });
}

async function ask(client, drive, ...ops) {
  const { rev } = await client.send("GET", `${drive.base}/rules`);
  await client.send("PUT", `${drive.base}/rules`, { rev, rules: [{ id: "ask-first" }] });
  const bot = await agent(client, drive);
  await expect(bot.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), ops })).rejects.toThrow(/held/);
}

/** Five earlier guarded deletes make the next one wait. */
async function guarded(client, files, target, change) {
  const drive = await client.drive(files);
  await drive.commit(Array.from({ length: 5 }, (_, i) => ({ kind: "put", path: `old/${i}.md`, content }))
    .concat({ kind: "put", path: "notes/memo.md", content }));
  const { seq } = await client.send("GET", drive.base);
  const remove = async (path) => {
    const { id } = await drive.stat(path);
    return client.send("POST", `${drive.base}/commits`, {
      key: crypto.randomUUID(), deletes: "hold", ops: [{ kind: "delete", id, path, base: seq }],
    });
  };
  await remove("old");
  await expect(remove(target)).rejects.toThrow(/held/);
  if (change) await change(drive);
  return drive;
}

async function open(page, signIn, drive) {
  await signIn();
  await page.goto(drive.url("", "needs"));
}

const fits = async (page) => expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(page.viewportSize().width);

for (const width of [1280, 640]) {
  const on = `at ${width}px`;

  test(`a one-file review tells a file from its folder ${on}`, async ({ page, client, signIn }) => {
    for (const target of ["notes/memo.md", "notes"]) {
      const drive = await guarded(client, { "outside.txt": "before", "notes/empty/": "" }, target);
      await page.setViewportSize({ width, height: 720 });
      await open(page, signIn, drive);
      const allow = page.getByRole("button", { name: "Delete them" });
      await expect(allow).toBeEnabled();
      await expect(page.getByRole("list", { name: "What would be deleted" })).toHaveText("memo.md");
      await expect(page.getByText("In notes", { exact: true })).toHaveCount(target === "notes" ? 0 : 1);
      if (target === "notes") {
        await expect(roots(page).getByRole("listitem")).toHaveText(["notes · 1 file"]);
      } else await expect(roots(page)).toHaveCount(0);
      await fits(page);
      await allow.click();
      await expect(toast(page, "Deleted.").last()).toBeVisible();
      expect(await drive.paths()).toEqual(target === "notes" ? ["outside.txt"] : ["notes/", "notes/empty/", "outside.txt"]);
    }
  });

  test(`a folder that stays names the old empty child that goes ${on}`, async ({ page, client, signIn }) => {
    const drive = await guarded(client, { "outside.txt": "before", "notes/empty/": "" }, "notes",
      (drive) => drive.write("notes/new.md", "later"));
    await page.setViewportSize({ width, height: 720 });
    await open(page, signIn, drive);
    await expect(roots(page).getByRole("listitem")).toHaveText(["notes/empty · No files"]);
    await expect(page.getByText("This folder goes to the trash with everything in it.")).toBeVisible();
    await fits(page);
    await page.getByRole("button", { name: "Delete them" }).click();
    await expect(toast(page, "Deleted.")).toBeVisible();
    expect(await drive.paths()).toEqual(["notes/", "notes/new.md", "outside.txt"]);
  });

  test(`a review with no files lists the empty folders ${on}`, async ({ page, client, signIn }) => {
    const long = `shelf/${"a-very-long-folder-name-".repeat(5)}end`;
    const drive = await client.drive({ "outside.txt": "before", [`${long}/`]: "", "side/": "" });
    const { seq: base } = await client.send("GET", drive.base);
    await ask(client, drive, { kind: "delete", path: long, base }, { kind: "delete", path: "side", base });
    await page.setViewportSize({ width, height: 720 });
    await open(page, signIn, drive);
    await expect(roots(page).getByRole("listitem")).toHaveText([`${long} · No files`, "side · No files"]);
    await expect(page.getByRole("list", { name: "What would be deleted" })).toHaveCount(0);
    await fits(page);
    await page.getByRole("button", { name: "Allow" }).click();
    await expect(toast(page, "Allowed.")).toBeVisible();
    expect(await drive.paths()).toEqual(["outside.txt", "shelf/"]);
  });

  test(`a rule review lists what goes from a folder that stays ${on}`, async ({ page, client, signIn }) => {
    const drive = await client.drive({ "outside.txt": "before", "in/drop/": "", "in/files/a.txt": "a", "in/files/b.txt": "b", "in/spare/": "" });
    const { seq: base } = await client.send("GET", drive.base);
    await ask(client, drive, { kind: "delete", path: "in", base });
    await drive.commit([{ kind: "put", path: "in/new.txt", content }]);
    await page.setViewportSize({ width, height: 720 });
    await open(page, signIn, drive);
    await expect(page.getByRole("region", { name: "Folder stays in" })).toBeVisible();
    await expect(roots(page).getByRole("listitem")).toHaveText(["in/drop · No files", "in/files · 2 files", "in/spare · No files"]);
    await expect(page.getByRole("list", { name: "What would be deleted" }).getByRole("listitem")).toHaveText(["in/files/a.txt", "in/files/b.txt"]);
    await fits(page);
    await page.getByRole("button", { name: "Allow" }).click();
    await expect(toast(page, "Allowed.")).toBeVisible();
    expect(await drive.paths()).toEqual(["in/", "in/new.txt", "outside.txt"]);
  });
}

// Real hold, altered preview: an older server, and more than the server names.
test("a review says nothing of folders an older server does not name, and warns of omitted ones", async ({ page, client, signIn }) => {
  const drive = await guarded(client, { "outside.txt": "before", "notes/empty/": "" }, "notes");
  const { holds: [hold] } = await client.send("GET", `${drive.base}/holds`);
  const url = `${client.url}${drive.base}/holds/${hold.id}`;
  let extra;
  await page.route(url, async (route) => {
    const response = await route.fetch();
    const { deleted_folders, deleted_folders_truncated, ...detail } = await response.json();
    await route.fulfill({ response, json: { ...detail, ...extra } });
  });
  await open(page, signIn, drive);
  await expect(page.getByRole("button", { name: "Delete them" })).toBeEnabled();
  await expect(roots(page)).toHaveCount(0);
  await expect(page.locator(".needs-detail")).not.toContainText("folder");
  extra = { deleted_folders: Array.from({ length: 1000 }, (_, i) => `gone/${String(i).padStart(4, "0")}`), deleted_folders_truncated: true };
  await page.reload();
  await expect(page.getByText("More folders would go than the 1,000 listed here.")).toBeVisible();
  await expect(roots(page).getByRole("listitem")).toHaveCount(51);
  await page.getByRole("button", { name: "Show 950 more folders" }).click();
  await expect(roots(page).getByRole("listitem")).toHaveCount(1000);
});

test("a file trashed separately does not count as part of the deleted folder", async ({ page, client, signIn }) => {
  const drive = await client.drive({ "Notes/first.txt": "first", "Notes/second.txt": "second", "outside.txt": "safe" });
  const { seq: base } = await client.send("GET", drive.base);
  const file = await drive.stat("Notes/first.txt");
  await ask(client, drive, { kind: "delete", id: file.id, base: file.rev }, { kind: "delete", path: "Notes", base });
  await open(page, signIn, drive);
  await expect(roots(page).getByRole("listitem")).toHaveText(["Notes"]);
  await expect(page.getByRole("list", { name: "Folders" })).toHaveCount(0);
  await expect(page.getByRole("list", { name: "What would be deleted" }).getByRole("listitem")).toHaveText(["Notes/first.txt", "Notes/second.txt"]);
  await page.getByRole("button", { name: "Allow" }).click();
  await expect(toast(page, "Allowed.")).toBeVisible();
  expect(await drive.paths()).toEqual(["outside.txt"]);
  const { entries } = await client.send("GET", `${drive.base}/entries?recursive=true&deleted=true`);
  const { id, rev } = entries.find((entry) => entry.deleted && entry.path === "Notes");
  await drive.commit([{ kind: "restore", id, base: rev }]);
  expect(await drive.paths()).toEqual(["Notes/", "Notes/second.txt", "outside.txt"]);
});

for (const [rule, byID] of [[false, false], [false, true], [true, true]]) {
  test(`a ${rule ? "rule" : "bulk"} review shows both folders deleted at the same path in order (first by ${byID ? "ID" : "path"})`, async ({ page, client, signIn }) => {
    const files = Array.from({ length: 5 }, (_, i) => `old/sub/${i}`);
    const drive = await client.drive({
      "old/keep": "original", incoming: "first", "next/keep": "second",
      ...Object.fromEntries(files.map((path) => [path, path])),
    });
    const { seq: base } = await client.send("GET", drive.base);
    const [saved, incoming, old, next] = await Promise.all(["old/keep", "incoming", "old", "next"].map((path) => drive.stat(path)));
    const ops = [
      { kind: "move", id: saved.id, base, to: "saved" },
      { kind: "move", id: incoming.id, base, to: "old/keep" },
      byID ? { kind: "delete", id: old.id, base } : { kind: "delete", path: "old", base },
      { kind: "move", id: next.id, base, to: "old" },
      { kind: "delete", id: next.id, base },
      { kind: "mkdir", path: "old" },
    ];
    if (rule) await ask(client, drive, ...ops, { kind: "put", path: "CLAUDE.md", content });
    else {
      const bot = await agent(client, drive);
      await expect(bot.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), ops })).rejects.toThrow(/held/);
    }
    const lookups = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (url.pathname === drive.base + "/stat") lookups.push(url.search);
    });
    if (rule) await page.setViewportSize({ width: 640, height: 720 });
    await open(page, signIn, drive);
    await expect(roots(page).getByRole("listitem")).toHaveText(["old"]);
    const detail = page.locator(".needs-detail");
    await expect(detail).toContainText(rule ? "7 file deletions" : "Delete 7 files");
    const paths = ["old/keep", "old/keep", ...files];
    await expect(page.getByRole("list", { name: "What would be deleted" }).getByRole("listitem"))
      .toHaveText(rule ? paths : paths.map((path) => path.slice(4)));
    await expect(detail.locator(".change-word")).toHaveText([
      "Moved", "Moved", "Deleted", "Renamed", "Comes with it", "Deleted", "New folder", ...(rule ? ["New"] : []),
    ]);
    const unnamed = byID && !rule;
    await expect(page.getByRole("region", { name: "Deleted old", exact: true })).toHaveCount(unnamed ? 1 : 2);
    if (unnamed) await expect(detail.getByRole("region", { name: "Deleted", exact: true })).toContainText("An item from the list above");
    if (!rule) expect(lookups.sort()).toEqual([saved, incoming, next].map((entry) => "?id=" + entry.id).sort());
    await expect(detail).toContainText("Each folder path is listed once.");
    await fits(page);
    await page.getByRole("button", { name: rule ? "Allow" : "Allow all", exact: true }).click();
    await expect(toast(page, rule ? "Allowed." : "Deleted.")).toBeVisible();
    expect(await drive.read("saved")).toBe("original");
    expect(await drive.paths()).toEqual([...(rule ? ["CLAUDE.md"] : []), "old/", "saved"]);
    const { entries } = await client.send("GET", `${drive.base}/entries?deleted=true`);
    expect(entries.map((entry) => entry.id).sort()).toEqual([old.id, next.id].sort());
  });
}

for (const size of [50, 51, "joined"]) {
  test(`reused folder paths in a bulk review with ${size === "joined" ? "two commits" : size + " operations"}`, async ({ page, client, signIn }) => {
    const files = Object.fromEntries(Array.from({ length: 6 }, (_, i) => [`old/${i}`, "x"]));
    const drive = await client.drive({ ...files, "next/keep": "second", later: "extra" });
    const { seq: base } = await client.send("GET", drive.base);
    const { id } = await drive.stat("next");
    const bot = await agent(client, drive);
    const submit = (ops) => expect(bot.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), ops })).rejects.toThrow(/held/);
    await submit([
      { kind: "delete", path: "old", base },
      { kind: "move", id, base, to: "old" },
      { kind: "delete", id, base },
      { kind: "mkdir", path: "old" },
      ...Array.from({ length: size === "joined" ? 0 : size - 4 }, (_, i) => ({ kind: "mkdir", path: `project-${i}` })),
    ]);
    if (size === "joined") await submit([{ kind: "delete", path: "later", base }]);
    await open(page, signIn, drive);
    await expect(roots(page).getByRole("listitem")).toHaveText(["old"]);
    const detail = page.locator(".needs-detail");
    await expect(detail).toContainText("Each folder path is listed once.");
    if (size === 50) {
      await expect(detail.getByRole("button", { name: "Review changes in order" })).toBeEnabled();
      await expect(detail.getByRole("region", { name: "Deleted old" })).toHaveCount(2);
    } else {
      await expect(detail.getByRole("button", { name: "Review other changes", exact: true })).toBeEnabled();
      await expect(detail).toContainText("Deletions can happen between these changes.");
    }
    await expect(detail.getByRole("region", { name: "Comes with it old/keep" })).toHaveCount(1);
    await page.getByRole("button", { name: "Allow all" }).click();
    await expect(toast(page, "Deleted.")).toBeVisible();
    expect((await drive.paths()).filter((path) => path.startsWith("old/"))).toEqual(["old/"]);
  });
}

test("a parent move reuses a deleted child folder in a 51-operation summary", async ({ page, client, signIn }) => {
  const files = Object.fromEntries(Array.from({ length: 5 }, (_, i) => [`old/sub/${i}.pdf`, "x"]));
  const drive = await client.drive({ ...files, "old/sub/keep": "first", "next/sub/keep": "second" });
  const { seq: base } = await client.send("GET", drive.base);
  const first = await drive.stat("old/sub"), second = await drive.stat("next/sub");
  const bot = await agent(client, drive);
  const ops = [
    { kind: "delete", id: first.id, base },
    { kind: "move", path: "old", to: "archive", base },
    { kind: "move", path: "next", to: "old", base },
    { kind: "delete", id: second.id, base },
    ...Array.from({ length: 47 }, (_, i) => ({ kind: "mkdir", path: `project-${i}` })),
  ];
  await expect(bot.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), ops })).rejects.toThrow(/held/);
  await open(page, signIn, drive);
  const detail = page.locator(".needs-detail");
  await expect(roots(page).getByRole("listitem")).toHaveText(["old/sub"]);
  await expect(detail).toContainText("Each folder path is listed once.");
  await expect(detail).toContainText("Deletions can happen between these changes.");
  await expect(detail.getByRole("button", { name: "Review other changes", exact: true })).toBeEnabled();
  await expect(detail.getByRole("region", { name: "Renamed archive" })).toContainText("possible destinations");
  await expect(detail.getByRole("region", { name: "May come with it archive/sub/keep" })).toBeVisible();
  await page.getByRole("button", { name: "Allow all" }).click();
  await expect(toast(page, "Deleted.")).toBeVisible();
  const { entries } = await client.send("GET", `${drive.base}/entries?deleted=true`);
  expect(entries.map((e) => e.id).sort()).toEqual([first.id, second.id].sort());
  expect((await drive.paths()).filter((p) => p.startsWith("archive/"))).toEqual(["archive/"]);
});

test("a parent moved three times remembers deletes at intermediate names", async ({ page, client, signIn }) => {
  const drive = await client.drive({
    "project/keep": "keep",
    "project/a/1.pdf": "a1",
    "project/a/2.txt": "a2",
    "project/b/1.pdf": "b1",
    "project/b/2.txt": "b2",
    "project/c/1.pdf": "c1",
    "project/c/2.txt": "c2",
  });
  const { seq: base } = await client.send("GET", drive.base);
  const [project, a, b, c] = await Promise.all(["project", "project/a", "project/b", "project/c"].map((p) => drive.stat(p)));
  const bot = await agent(client, drive);
  const ops = [
    { kind: "move", id: project.id, base, to: "stage" },
    { kind: "delete", id: a.id, base },
    { kind: "delete", id: b.id, base },
    { kind: "delete", id: c.id, base },
    { kind: "move", path: "stage", base, to: "pending" },
    { kind: "move", path: "pending", base, to: "archive" },
  ];
  await expect(bot.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), ops })).rejects.toThrow(/held/);
  const { holds: [hold] } = await client.send("GET", drive.base + "/holds");
  const url = client.url + drive.base + "/holds/" + hold.id;
  const preview = page.waitForResponse(url);
  await open(page, signIn, drive);
  const { mark, would, deleted_folders } = await (await preview).json();
  expect(would.files).toBe(6);
  expect(deleted_folders).toEqual(["stage/a", "stage/b", "stage/c"]);
  const detail = page.locator(".needs-detail");
  await expect(roots(page).getByRole("listitem")).toHaveText(["stage/a", "stage/b", "stage/c"]);
  await expect(detail.getByRole("region", { name: "Comes with it stage/a/2.txt" })).toBeVisible();
  await expect(detail.getByRole("region", { name: "May come with it pending/a/2.txt" })).toBeVisible();
  await expect(detail.getByRole("region", { name: "Renamed archive" })).toContainText("possible destinations");
  await expect(detail.getByRole("region", { name: "May come with it archive/a/2.txt" })).toBeVisible();
  await expect(detail.getByRole("region", { name: "Comes with it archive/a/2.txt" })).toHaveCount(0);
  const decision = page.waitForRequest((r) => r.url() === url && r.method() === "POST");
  await page.getByRole("button", { name: "Allow all" }).click();
  expect((await decision).postDataJSON()).toEqual({ approve: true, mark });
  await expect(toast(page, "Deleted.")).toBeVisible();
  const { entries } = await client.send("GET", `${drive.base}/entries?deleted=true`);
  expect(entries.map((e) => e.id).sort()).toEqual([a.id, b.id, c.id].sort());
  expect(await drive.paths()).toEqual(["archive/", "archive/keep"]);
});

test("a later commit moves a child of the renamed parent after deleting its contents", async ({ page, client, signIn }) => {
  const files = Object.fromEntries(Array.from({ length: 6 }, (_, i) => [`project/pack/old/${i}.txt`, "x"]));
  const drive = await client.drive({ ...files, "project/pack/keep": "safe", later: "extra" });
  const { id, rev: base } = await drive.stat("project/pack");
  const bot = await agent(client, drive);
  for (const ops of [
    [{ kind: "move", path: "project", to: "stage", base }, { kind: "delete", path: "stage/pack/old", base }],
    [{ kind: "move", id, to: "archive", base }, { kind: "delete", path: "later", base }],
  ]) await expect(bot.send("POST", `${drive.base}/commits`, { key: crypto.randomUUID(), ops })).rejects.toThrow(/held/);
  await open(page, signIn, drive);
  const detail = page.locator(".needs-detail");
  await expect(roots(page).getByRole("listitem")).toHaveText(["stage/pack/old"]);
  await expect(detail.getByRole("region", { name: "Moved archive" })).toContainText("stage/pack");
  await expect(detail.getByRole("region", { name: "May come with it archive/old/0.txt" })).toBeVisible();
  await page.getByRole("button", { name: "Allow all" }).click();
  await expect(toast(page, "Deleted.")).toBeVisible();
  expect(await drive.paths()).toEqual(["archive/", "archive/keep", "stage/"]);
  expect((await drive.stat("archive")).id).toBe(id);
});
