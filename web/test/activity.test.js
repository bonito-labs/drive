import { test } from "node:test";
import assert from "node:assert/strict";
import { describeGroup, groupChanges, itemsOf, textOf } from "../static/views/activity.js";

const ana = { user: "u1", name: "Ana" };
const agent = { user: "u1", name: "Ana", label: "Claude Code on studio", kind: "agent", session: "s1" };
const at = (minutes) => new Date(Date.UTC(2026, 0, 1, 12, minutes)).toISOString();
const change = (seq, kind, path, { actor = ana, minutes = seq, id = path, type = "file", ...rest } = {}) => ({
  seq, kind, time: at(minutes), ...rest,
  entry: { id, path, name: path.split("/").at(-1), kind: type, rev: seq, actor },
});
/** Changes are written oldest first here and handed over newest first, as history does. */
const newest = (...changes) => changes.reverse();
const words = (...changes) => textOf(describeGroup({ changes, undo: false }));

test("commits of one person within half an hour are one entry", () => {
  const groups = groupChanges(newest(
    change(1, "put", "a", { minutes: 0 }),
    change(2, "put", "b", { minutes: 31 }),
    change(3, "put", "c", { minutes: 61 }),
    change(4, "put", "d", { minutes: 62, actor: { user: "u2", name: "Tom" } }),
  ));
  assert.deepEqual(groups.map((group) => group.seqs), [[4], [3, 2], [1]]);
  assert.deepEqual(groups[1].changes.map((c) => c.seq), [2, 3]);
  assert.equal(groups[1].key, 2);
});

test("a session stays together over hours, and apart from other sessions and from undo", () => {
  const groups = groupChanges(newest(
    change(1, "put", "a", { actor: agent, minutes: 0, message: "one" }),
    change(2, "put", "b", { actor: agent, minutes: 500, message: "one" }),
    change(3, "put", "c", { actor: { ...agent, session: "s2" }, minutes: 501 }),
    change(4, "put", "d", { actor: { ...agent, session: "s2" }, minutes: 502, undo: true, message: "Undo commit 3" }),
  ));
  assert.deepEqual(groups.map((group) => group.seqs), [[4], [3], [2, 1]]);
  assert.deepEqual(groups[2].messages, ["one"]);
  assert.deepEqual(groups[0].messages, []);
});

test("two agents at work at once keep one entry each", () => {
  const codex = { ...agent, label: "Codex", session: "s2" };
  const seqs = (...changes) => groupChanges(newest(...changes)).map((group) => group.seqs);
  assert.deepEqual(seqs(
    change(1, "put", "a", { actor: agent }), change(2, "put", "b", { actor: codex }),
    change(3, "put", "c", { actor: agent }), change(4, "put", "b", { actor: codex }), change(5, "put", "a", { actor: agent }),
  ), [[5, 3, 1], [4, 2]]);
  // What Codex wrote to the file in between would show as Claude's.
  assert.deepEqual(seqs(
    change(1, "put", "a", { actor: agent }), change(2, "put", "a", { actor: codex }), change(3, "put", "a", { actor: agent }),
  ), [[3], [2], [1]]);
  assert.deepEqual(seqs(
    change(1, "put", "a", { actor: codex }), change(2, "put", "a", { actor: agent }), change(3, "put", "b", { actor: codex }), change(4, "put", "a", { actor: agent }), change(5, "put", "a", { actor: codex }),
  ), [[5, 3], [4, 2], [1]]);
  assert.deepEqual(seqs(
    change(1, "put", "a", { actor: agent, minutes: 0 }), change(2, "put", "b", { actor: codex, minutes: 20 }), change(3, "put", "c", { actor: agent, minutes: 31 }),
  ), [[3], [2], [1]]);
});

test("a resumed group cannot cross another writer's edit even on the next adjacent commit", () => {
  const group = (middle) => groupChanges(newest(
    change(1, "put", "z", { minutes: 0 }),
    change(1, "put", "x", { minutes: 0 }),
    change(2, "put", "y", { minutes: 0 }),
    change(3, "put", middle, { actor: { user: "u2" }, minutes: 0 }),
    change(4, "put", "x", { minutes: 0 }),
  ));
  const shared = group("x");
  assert.deepEqual(shared.map((g) => g.seqs), [[4, 2], [3], [1]]);
  assert.deepEqual(shared[2].changes.map((c) => c.entry.path), ["z", "x"]);
  assert.deepEqual(group("w").map((g) => g.seqs), [[4, 2, 1], [3]]);
});

test("adjacent edits in one session still group across hours", () => {
  const groups = groupChanges(newest(
    change(1, "put", "x", { actor: agent, minutes: 0 }),
    change(2, "put", "x", { actor: agent, minutes: 180 }),
  ));
  assert.deepEqual(groups.map((g) => g.seqs), [[2, 1]]);
});

test("the changes of one commit keep their order", () => {
  const [group] = groupChanges(newest(change(1, "mkdir", "R", { type: "folder" }), change(1, "put", "R/a")));
  assert.deepEqual(group.changes.map((c) => c.entry.path), ["R", "R/a"]);
});

test("says what happened in words", () => {
  const put = (path, prev = 1) => change(5, "put", path, { prev_rev: prev });
  assert.equal(words(put("Plan/Roadmap.md"), put("b"), put("c"), put("d")), "Changed Roadmap.md and 3 other files");
  assert.equal(words(put("Plan/Roadmap.md"), put("b")), "Changed Roadmap.md and 1 other file");
  const added = Array.from({ length: 12 }, (_, i) => put(`Report/${i}.md`, 0));
  assert.equal(words(change(4, "mkdir", "Report", { type: "folder" }), ...added), "Added 12 files to Report");
  assert.equal(words(change(4, "mkdir", "Empty", { type: "folder" })), "Added the folder Empty");
  assert.equal(words(change(4, "move", "x/b.txt", { from: "x/a.txt" })), "Renamed a.txt to b.txt");
  assert.equal(words(change(4, "move", "y/a.txt", { from: "x/a.txt" })), "Moved a.txt to y");
  assert.equal(words(change(4, "move", "a.txt", { from: "x/a.txt" })), "Moved a.txt to the top folder");
  assert.equal(words(change(4, "delete", "a"), change(4, "delete", "b"), change(4, "delete", "c")), "Moved 3 files to the trash");
  assert.equal(words(change(4, "delete", "d", { type: "folder" }), change(4, "delete", "b")), "Moved 2 items to the trash");
  assert.equal(words(change(4, "restore", "a.txt")), "Restored a.txt");
});

test("deletions are never hidden inside 'Changed'", () => {
  assert.equal(
    words(change(1, "put", "a", { prev_rev: 1 }), change(2, "delete", "b"), change(2, "delete", "c")),
    "Changed a, and moved 2 files to the trash",
  );
  assert.equal(words(change(1, "put", "a", { prev_rev: 0 }), change(2, "put", "b", { prev_rev: 1 })), "Changed b and 1 other file");
});

test("one entry counts once however often it changed", () => {
  const made = [change(1, "put", "a", { prev_rev: 0 }), change(2, "put", "a", { prev_rev: 1 })];
  assert.equal(words(...made), "Added a");
  assert.equal(words(...made, change(3, "delete", "a")), "Moved a to the trash");
  assert.equal(itemsOf(made)[0].rev, 2);
});

test("an undo says so, and hidden characters are spelled out", () => {
  assert.equal(textOf(describeGroup({ changes: [change(9, "restore", "a")], undo: true })), "Undid changes to a");
  assert.equal(words(change(1, "delete", "a‮gpj.exe")), "Moved a\\u202Egpj.exe to the trash");
});
