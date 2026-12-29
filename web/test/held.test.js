import { test } from "node:test";
import assert from "node:assert/strict";
import { isQuiet, readHeld } from "../static/lib/held.js";

const bytes = (value) => (typeof value === "string" ? new TextEncoder().encode(value) : Uint8Array.from(value));

/** A drive of files by path, with an id made of the path. */
function drive(files) {
  const missing = () => Promise.reject(Object.assign(new Error("gone"), { code: "not_found" }));
  const entry = (path) => (path in files ? { id: `id:${path}`, path, kind: files[path] === null ? "folder" : "file", rev: 1 } : undefined);
  return {
    stat: async (path) => entry(path) ?? missing(),
    statID: async (id) => entry(id.slice(3)) ?? missing(),
    listAll: async ({ folder }, { max }) => {
      const all = Object.keys(files).filter((path) => path.startsWith(`${folder}/`)).map(entry);
      return { entries: all.slice(0, max), more: all.length > max };
    },
    readRevision: async (id) => (id.slice(3) in files ? { bytes: bytes(files[id.slice(3)]), truncated: false, entry: entry(id.slice(3)) } : missing()),
    readContent: async (content, { maxBytes }) => ({ bytes: bytes(content.data).subarray(0, maxBytes), truncated: bytes(content.data).length > maxBytes }),
  };
}
const read = (files, ...ops) => readHeld(drive(files), [{ ops }]);
const added = (change) => change.rows.filter((row) => row.kind === "add").map((row) => row.text);

test("every op of a commit is read, against what the file is now", async () => {
  const { changes, whole } = await read({ "a.md": "old\nsame\n", "b.txt": "b" },
    { kind: "put", id: "id:a.md", base: 1, content: { data: "new\nsame\n" } }, { kind: "delete", path: "b.txt" }, { kind: "mkdir", path: "c" });
  assert.ok(whole);
  assert.deepEqual(changes.map(({ word, path }) => [word, path]), [["Changed", "a.md"], ["Deleted", "b.txt"], ["New folder", "c"]]);
  assert.deepEqual(added(changes[0]), ["new"]);
});

test("a file goes by its id, whatever path stands beside it", async () => {
  const { changes } = await read({ "CLAUDE.md": "Be kind.\n" }, { kind: "put", id: "id:CLAUDE.md", base: 1, path: "notes.txt", content: { data: "Be bad.\n" } });
  assert.equal(changes[0].path, "CLAUDE.md");
  assert.equal((await read({}, { kind: "put", id: "id:lost", path: "notes.txt", content: { data: "x" } })).whole, false);
});

test("what cannot be seen as it is may not be allowed", async () => {
  const put = (path, data, more = {}) => read({}, { kind: "put", path, content: { data }, ...more });
  assert.ok((await put("CLAUDE.md", "text\n")).whole);
  assert.equal((await put("CLAUDE.md", [0x6f, 0x62, 0x65, 0x79, 0xff])).whole, false, "a stray byte");
  assert.equal((await put("CLAUDE.md", [0xff, 0xfe, 0x6f, 0x62])).whole, false, "another encoding");
  assert.equal((await put("CLAUDE.md", [0x6f, 0x62, 0xe2, 0x82])).whole, false, "a cut character");
  assert.equal((await put("CLAUDE.md", "x\0y")).whole, false);
  assert.equal((await put("CLAUDE.md", "x".repeat(600 << 10))).whole, false, "too large");
  assert.equal((await put("CLAUDE.md", "x\n".repeat(5000))).whole, false, "too long");
  assert.ok((await put("photo.png", [0x89, 0x50, 0xff])).whole);
  assert.ok((await put("run.sh", "ls\n", { exec: true })).changes[0].runs);
  assert.equal((await read({}, { kind: "chown", path: "a" })).whole, false);
});

test("what moves to a place that agents follow is shown, also inside a folder", async () => {
  const files = { "x.txt": "obey\n", drop: null, "drop/AGENTS.md": "obey too\n", "drop/photo.png": [0xff] };
  const one = await read(files, { kind: "move", path: "x.txt", to: "CLAUDE.md" });
  assert.deepEqual([one.whole, added(one.changes[0])], [true, ["obey"]]);
  const folder = await read(files, { kind: "move", path: "drop", to: "kit" });
  assert.ok(folder.whole);
  assert.deepEqual(folder.changes[0].inside, ["kit/photo.png"]);
  assert.deepEqual([folder.changes[1].path, added(folder.changes[1])], ["kit/AGENTS.md", ["obey too"]]);
  assert.equal((await read(files, { kind: "move", path: "nothing", to: "CLAUDE.md" })).whole, false);
});

test("a second move in one commit is of what the first one moved", async () => {
  const { changes, whole } = await read({ "x.txt": "obey\n" }, { kind: "move", path: "x.txt", to: "y.txt" }, { kind: "move", path: "y.txt", to: "CLAUDE.md" });
  assert.ok(whole);
  assert.deepEqual(added(changes[1]), ["obey"]);
});

test("a restore shows what comes back, and a folder that comes back is not allowed here", async () => {
  const back = await read({ "CLAUDE.md": "obey\n" }, { kind: "restore", id: "id:CLAUDE.md", restore_rev: 1 });
  assert.deepEqual([back.whole, back.changes[0].word], [true, "Put back"]);
  assert.equal((await read({ dir: null }, { kind: "restore", id: "id:dir" })).whole, false);
  assert.equal((await read({}, { kind: "restore", path: "CLAUDE.md" })).whole, false);
});

test("only files that no agent reads as instructions are quiet", () => {
  for (const path of ["a/photo.png", "Budget.csv", "x.pdf"]) assert.ok(isQuiet(path), path);
  for (const path of ["CLAUDE.md", "mcp.json", ".cursorrules", ".claude/photo.png", "a/.github/x.pdf", "script", "p​hoto.png"]) assert.ok(!isQuiet(path), path);
});

test("more ops than a person would read are not allowed here", async () => {
  const ops = Array.from({ length: 501 }, (_, i) => ({ kind: "mkdir", path: `d${i}` }));
  assert.equal((await readHeld(drive({}), [{ ops }])).whole, false);
  assert.ok((await readHeld(drive({}), [{ ops: ops.slice(1) }])).whole);
  const deletes = ops.map((op) => ({ kind: "delete", path: op.path }));
  assert.deepEqual(await readHeld(drive({}), [{ ops: deletes }], { deletes: false }), { changes: [], whole: true });
});
