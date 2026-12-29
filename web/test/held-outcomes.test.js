import { test } from "node:test";
import assert from "node:assert/strict";
import { readHeld } from "../static/lib/held.js";

const encoded = (text) => ({ bytes: new TextEncoder().encode(text), truncated: false });
const put = { kind: "put", path: "plan.md", base: 3, on_conflict: "merge", content: { text: "sent\n" } };
const remove = { kind: "delete", path: "old", base: 3 };

function drive(original = "first\n", latest = "theirs\n") {
  return {
    async stat(path) { return { id: path, path, kind: path === "old" ? "folder" : "file", rev: 5 }; },
    async readRevision(id, rev) {
      if (rev === 3 && original === null) throw Object.assign(new Error("gone"), { code: "not_found" });
      return encoded(rev === 3 ? original : latest);
    },
    async readContent({ text }) { return encoded(text); },
  };
}

test("a late merge shows the proposed edit even in a long file, and a copy shows all the content", async () => {
  const lines = (first, last) => [first, ...Array.from({ length: 5000 }, (_, i) => `line ${i}`), last, ""].join("\n");
  const api = drive(lines("first", "last"), lines("first", "theirs"));
  const save = { ...put, on_conflict: "copy", content: { text: lines("sent", "last") } };
  const show = (outcome) => readHeld(api, [{ ops: [save], outcomes: [outcome] }]);
  const { changes: [edit], whole } = await show("merged");
  assert.equal(whole, true);
  assert.equal(edit.word, "Merge");
  assert.deepEqual(edit.rows.filter((row) => row.kind !== "same").map((row) => row.text), ["first", "sent"]);
  const copy = await show("copied");
  assert.equal(copy.changes[0].word, "Conflict copy");
  assert.equal(copy.changes[0].rows.filter((row) => row.kind === "add").length, 5002);
  assert.equal(copy.whole, false);
});

test("hidden deletes and skipped commits leave the preview aligned with the original operations", async () => {
  const commits = [
    { ops: [put], stale: true },
    { ops: [remove, put, put], outcomes: ["applied", "unchanged", "copied"] },
  ];
  const { changes, whole } = await readHeld(drive(), commits, { deletes: false });
  assert.ok(whole);
  assert.deepEqual(changes.map((c) => c.word), ["Unchanged", "Conflict copy"]);
  assert.equal(changes[0].rows, undefined);
  assert.deepEqual(changes[1].rows.map((row) => row.text), ["sent"]);
});

test("older replies distinguish the request from the result and never compare against a replacement", async () => {
  const { changes } = await readHeld(drive(null), [{ ops: [put, remove] }]);
  assert.deepEqual(changes.map((c) => c.word), ["Proposed", "Delete requested"]);
  assert.deepEqual(changes[0].rows.map((row) => row.text), ["sent"]);
  const copy = await readHeld(drive(), [{ ops: [{ ...put, on_conflict: "copy" }] }]);
  assert.deepEqual(copy.changes[0].rows.map((row) => row.text), ["sent"]);
});

test("a change to a new file at a name freed in this commit is an addition", async () => {
  const { changes } = await readHeld(drive(), [{
    ops: [{ kind: "move", path: "plan.md", to: "elsewhere.md" }, { ...put, base: 0 }], outcomes: ["applied", "applied"],
  }]);
  assert.equal(changes[1].word, "New");
  assert.deepEqual(changes[1].rows.map((r) => r.kind), ["add"]);
});
