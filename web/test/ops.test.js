import { test } from "node:test";
import assert from "node:assert/strict";
import * as ops from "../static/lib/ops.js";

const entry = (id, path, extra = {}) => ({ id, path, name: path.split("/").at(-1), kind: "file", rev: 3, ...extra });
const folder = (id, path, extra) => entry(id, path, { kind: "folder", ...extra });

test("builders name the rev each change was based on", () => {
  const file = entry("f", "a/b.txt");
  assert.deepEqual(ops.rename(file, "c.txt"), { kind: "move", id: "f", path: "a/b.txt", base: 3, to: "a/c.txt" });
  assert.equal(ops.rename(entry("f", "b"), "c").to, "c");
  assert.equal(ops.move(file, "").to, "b.txt");
  assert.equal(ops.move(file, "x/y").to, "x/y/b.txt");
  assert.equal(ops.trash(file, 9).base, 3);
  assert.equal(ops.trash(folder("d", "a"), 9).base, 9);
  assert.deepEqual(ops.restoreDeleted(file), { kind: "restore", id: "f", base: 3 });
  assert.equal(ops.restoreDeleted(file, "z").to, "z");
  assert.deepEqual(ops.restoreRevision(file, 1), { kind: "restore", id: "f", base: 3, restore_rev: 1 });
  assert.deepEqual(ops.mkdir("n"), { kind: "mkdir", path: "n", base: 0 });
  assert.deepEqual(ops.putText("t", 2, "hi", "merge"), {
    kind: "put", path: "t", base: 2, content: { size: 2, inline: "aGk=" }, on_conflict: "merge",
  });
  assert.equal(ops.putText("t", 0, "é".repeat(40000)).content.data.length, 80000);
});

test("checkName says what is wrong", () => {
  for (const bad of ["", ".", "..", "a/b", "a\nb", "a\u0085", "a\u202eb", "a\u2028b", "a\u2069", "é".repeat(128)]) {
    assert.equal(typeof ops.checkName(bad), "string", JSON.stringify(bad));
  }
  for (const good of ["a", "...", ".env", "é".repeat(127), "a\u200db", "a\u202fb", "a b (1).txt"]) assert.equal(ops.checkName(good), null, good);
});

test("freeName numbers before the extension, without regard to case", () => {
  assert.equal(ops.freeName("report.pdf", new Set()), "report.pdf");
  assert.equal(ops.freeName("report.pdf", new Set(["Report.PDF"])), "report 2.pdf");
  assert.equal(ops.freeName("report.pdf", new Set(["report.pdf", "REPORT 2.pdf"])), "report 3.pdf");
  assert.equal(ops.freeName(".profile", new Set([".profile"])), ".profile 2");
  const long = `${"a".repeat(251)}.txt`;
  assert.equal(new TextEncoder().encode(ops.freeName(long, new Set([long]))).length, 255);
});

const shown = (...entries) => new Map(entries.map((e) => [e.id, e]));
const change = (kind, e, from) => ({ kind, entry: e, ...(from ? { from } : {}) });
const paths = (result) => [...result.entries.values()].map((e) => e.path).sort();

test("puts, moves, deletes and restores change the shown folder", () => {
  const start = shown(entry("1", "d/a"), entry("2", "d/b"), folder("3", "d/sub"));
  const result = ops.applyChanges(start, "d", [
    change("put", entry("4", "d/new")),
    change("put", entry("5", "d/sub/deeper")),
    change("put", entry("6", "other")),
    change("move", entry("1", "elsewhere/a"), "d/a"),
    change("move", entry("7", "d/in"), "in"),
    change("move", entry("2", "d/b2"), "d/b"),
    change("delete", folder("3", "d/sub", { deleted: true })),
    change("restore", folder("8", "d/back")),
  ]);
  assert.deepEqual(paths(result), ["d/b2", "d/back", "d/in", "d/new"]);
  assert.deepEqual([result.reload, result.gone, result.movedTo], [false, undefined, undefined]);
  assert.equal(start.size, 3);
});

test("moving the shown folder or one above it is followed", () => {
  const result = ops.applyChanges(shown(entry("1", "a/d/x")), "a/d", [
    change("move", folder("9", "z"), "a"),
    change("put", entry("2", "z/d/y")),
  ]);
  assert.equal(result.movedTo, "z/d");
  assert.deepEqual(paths(result), ["z/d/x", "z/d/y"]);
});

test("deleting the shown folder or one above it is reported", () => {
  const result = ops.applyChanges(shown(entry("1", "a/d/x")), "a/d", [change("delete", folder("9", "a"))]);
  assert.equal(result.gone, true);
  assert.equal(result.entries.size, 0);
  assert.equal(result.reload, false);
  assert.equal(ops.applyChanges(shown(), "ab", [change("delete", folder("9", "a"))]).gone, undefined);
});

test("a restored folder that holds the shown one needs a new listing", () => {
  assert.equal(ops.applyChanges(shown(), "a/d", [change("restore", folder("9", "a"))]).reload, true);
  const back = ops.applyChanges(shown(), "a", [change("delete", folder("9", "a")), change("restore", folder("9", "a"))]);
  assert.equal(back.reload, true);
});

function api(refuse = () => null) {
  const sent = [];
  return {
    sent,
    async commit(batch, options) {
      sent.push(batch.length);
      const error = refuse(batch, sent.length);
      if (error) throw error;
      assert.equal(options.renew, undefined);
      return { results: batch.map((op) => ({ entry: { id: op.id, rev: op.base + 1 } })) };
    },
  };
}
const many = (n) => Array.from({ length: n }, (_, i) => ({ id: `${i}`, base: 1 }));

test("a large change goes in several commits and keeps what was saved before an error", async () => {
  const whole = api();
  assert.equal((await ops.commitBatches(whole, many(2500))).results.length, 2500);
  assert.deepEqual(whole.sent, [1000, 1000, 500]);

  const problem = Object.assign(new Error("no"), { code: "forbidden" });
  const halfway = await ops.commitBatches(api((_, n) => (n === 3 ? problem : null)), many(2500));
  assert.equal(halfway.results.length, 2000);
  assert.equal(halfway.error, problem);
});

test("a stale op is renewed only where the caller says it may be", async () => {
  const stale = (batch) => {
    const op = batch.findIndex((one) => one.id === "1001" && one.base === 1);
    return op < 0 ? null : Object.assign(new Error("old"), { code: "stale", op, current: { rev: 7 } });
  };
  const renew = (op, current) => ({ ...op, base: current.rev });
  const done = await ops.commitBatches(api(stale), many(1500), { renew });
  assert.equal(done.error, undefined);
  assert.equal(done.results[1001].entry.rev, 8);
  assert.equal((await ops.commitBatches(api(stale), many(1500))).results.length, 1000);
  const never = api((batch) => Object.assign(new Error("old"), { code: "stale", op: 0, current: { rev: 7 } }));
  assert.equal((await ops.commitBatches(never, many(1), { renew })).error.code, "stale");
});
