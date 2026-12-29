import { test } from "node:test";
import assert from "node:assert/strict";
import { groupChanges } from "../static/views/activity.js";
import { createFolders, createMarks, doing, lastChange, rowsOf } from "../static/views/working.js";

const me = { user: { id: "u1" } };
const codex = { user: "u1", name: "Ana", label: "Codex", kind: "agent" };
const tom = { user: "u2", name: "Tom" };
const at = (seconds) => new Date(Date.UTC(2026, 0, 1, 12, 0, seconds)).toISOString();
const change = (kind, path, { actor = codex, seconds = 0, id = path, type = "file", seq = 1, ...rest } = {}) =>
  ({ kind, seq, time: at(seconds), ...rest, entry: { id, path, kind: type, actor } });

test("says what an agent did last", () => {
  for (const [did, words] of [["read", "reading"], ["changed", "working on"], ["deleted", "deleting"]]) {
    const file = { did, path: "a.md" };
    assert.deepEqual(doing({ files: [file, { did: "read", path: "b" }] }), { words, file });
  }
  assert.deepEqual(doing({ files: [] }), { words: "looking around" });
});

test("rows keep their order, leave after five minutes, and tell twins apart", () => {
  const one = (token, started, last, label = "Codex") => ({ token, started: at(started), last: at(last), actor: { ...codex, label }, files: [] });
  const now = Date.parse(at(400));
  const rows = rowsOf([one("b", 90, 399), one("a", 50, 100), one("c", 10, 99), one("d", 60, 200, "Claude")], now, me);
  assert.deepEqual(rows.map((row) => [row.token, row.twin]), [["a", true], ["d", false], ["b", true]]);
  assert.equal(new Set(rows.map((row) => row.key)).size, 3);
});

test("a mark lasts 15 seconds, on the file and the folders above it", () => {
  let now = Date.parse(at(0));
  const marks = createMarks(() => now);
  marks.apply([change("put", "docs/deep/a.md", { id: "a" })], me);
  now += 14_999;
  assert.deepEqual([...marks.look().files], [["a", "Codex"]]);
  assert.deepEqual([...marks.look().folders.keys()].sort(), ["docs", "docs/deep"]);
  assert.equal(marks.look().next, Date.parse(at(15)));
  now += 1;
  assert.equal(marks.look().files.size, 0);
  assert.equal(marks.look().folders.size, 0);
});

test("only an agent's own work is marked, and the mark follows moves and deletes", () => {
  const marks = createMarks(() => Date.parse(at(1)));
  marks.apply([change("put", "mine", { actor: tom }), change("put", "accepted", { draft: "rewrite" }), change("put", "old", { seconds: -20 })], me);
  assert.equal(marks.look().files.size, 0);
  marks.apply([change("put", "docs/a", { id: "a" }), change("put", "docs/b", { id: "b" })], me);
  marks.apply([change("move", "papers", { type: "folder", from: "docs", actor: tom })], me);
  assert.deepEqual([...marks.look().folders.keys()], ["papers"]);
  marks.apply([change("delete", "papers/a", { id: "a" })], me);
  assert.deepEqual([...marks.look().files.keys()], ["b"]);
  marks.apply([change("delete", "papers", { type: "folder" })], me);
  assert.equal(marks.look().files.size, 0);
});

test("a folder shows the newest change below it, without asking again", () => {
  const folders = createFolders();
  const docs = { id: "d", path: "docs", rev: 3, mod_time: at(0), actor: tom };
  assert.deepEqual(folders.want([docs]), ["d"]);
  assert.deepEqual(folders.want([docs]), []);
  assert.equal(lastChange(docs, folders.get("d")).actor, tom);
  // A change that arrives before the answer is newer than the answer.
  folders.apply([change("put", "docs/x/y/z.md", { seq: 9, seconds: 9 })]);
  folders.answer({ d: { seq: 5, time: at(5), actor: tom } });
  assert.deepEqual(lastChange(docs, folders.get("d")), { time: at(9), actor: codex });
  folders.apply([change("put", "docsx/a", { seq: 10 }), change("put", "docs", { id: "d", type: "folder", seq: 11 })]);
  assert.equal(folders.get("d").seq, 9);
  folders.apply([change("move", "elsewhere/z", { from: "docs/z", seq: 12, actor: tom })]);
  assert.equal(folders.get("d").seq, 12);
  folders.apply([change("move", "papers", { id: "d", type: "folder", from: "docs", seq: 13 }), change("put", "papers/n", { seq: 14 })]);
  assert.equal(folders.get("d").seq, 14);
  folders.forget(["d"]);
  assert.deepEqual(folders.want([docs]), ["d"]);
});

test("a folder's own change wins when it is newer", () => {
  const entry = { rev: 8, mod_time: at(8), actor: tom };
  assert.equal(lastChange(entry, { seq: 5, time: at(5), actor: codex }).actor, tom);
});

test("work from a draft is its own entry in the activity list", () => {
  const groups = groupChanges([change("put", "b", { seq: 2, draft: "rewrite" }), change("put", "a", { seq: 1 })]);
  assert.deepEqual(groups.map((group) => [group.seqs, group.draft]), [[[2], "rewrite"], [[1], ""]]);
});
