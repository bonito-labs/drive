import { test } from "node:test";
import assert from "node:assert/strict";
import { counts, diffLines, diffNotes, diffWords, foldSame } from "../static/lib/diff.js";

let seed = 7;
const random = (n) => (seed = (seed * 48271) % 2147483647) % n;

function check(a, b) {
  const rows = diffLines(a, b);
  const lines = (text) => (text === "" ? [] : text.replace(/\r\n/g, "\n").replace(/\n$/, "").split("\n"));
  const old = rows.filter((r) => r.kind !== "add"), next = rows.filter((r) => r.kind !== "del");
  assert.deepEqual(old.map((r) => r.text), lines(a));
  assert.deepEqual(next.map((r) => r.text), lines(b));
  assert.deepEqual(old.map((r) => r.a), lines(a).map((_, i) => i + 1));
  assert.deepEqual(next.map((r) => r.b), lines(b).map((_, i) => i + 1));
  return rows;
}

function lcs(a, b) {
  const row = new Array(b.length + 1).fill(0);
  for (const x of a) {
    let diagonal = 0;
    for (let j = 1; j <= b.length; j++) {
      const above = row[j];
      row[j] = x === b[j - 1] ? diagonal + 1 : Math.max(above, row[j - 1]);
      diagonal = above;
    }
  }
  return row[b.length];
}

test("random texts rebuild both sides with the fewest changes", () => {
  for (let round = 0; round < 1500; round++) {
    const make = () => Array.from({ length: random(30) }, () => "abcdefg"[random(2 + (round % 6))]);
    const a = make(), b = make();
    const rows = check(a.join("\n"), b.join("\n"));
    assert.equal(rows.filter((r) => r.kind === "same").length, lcs(a, b), `${a} / ${b}`);
  }
});

const file = (n, line) => Array.from({ length: n }, (_, i) => line(i)).join("\n") + "\n";

function timed(limit, a, b) {
  const start = performance.now();
  diffLines(a, b);
  const spent = performance.now() - start;
  check(a, b);
  assert.ok(spent < limit, `${spent.toFixed(0)} ms`);
}

test("20k lines with small edits", () => {
  const a = file(20000, (i) => `line ${i % 500}`);
  const b = a.split("\n");
  for (let i = 100; i < 20000; i += 1000) b.splice(i, 1, `changed ${i}`, "}");
  timed(2000, a, b.join("\n"));
  assert.ok(counts(diffLines(a, b.join("\n"))).removed <= 40);
});

test("20k totally different lines", () => {
  timed(8000, file(20000, (i) => `old ${i}`), file(20000, (i) => `new ${i}`));
});

test("20k shuffled or repetitive lines stay bounded", () => {
  const lines = Array.from({ length: 20000 }, (_, i) => `line ${i}`);
  const mixed = [...lines];
  for (let i = mixed.length - 1; i > 0; i--) {
    const j = random(i + 1);
    [mixed[i], mixed[j]] = [mixed[j], mixed[i]];
  }
  timed(8000, lines.join("\n"), mixed.join("\n"));
  timed(8000, file(20000, () => "ab"[random(2)]), file(20000, () => "ab"[random(2)]));
});

test("line ending and final newline changes are named", () => {
  assert.deepEqual(diffNotes("a\nb\n", "a\r\nb\r\n"), ["Line endings changed from LF to CRLF."]);
  assert.deepEqual(diffNotes("a\nb\n", "a\nb"), ["The new version has no newline at the end of the file."]);
  assert.deepEqual(diffNotes("a", "a\n"), ["A newline was added at the end of the file."]);
  assert.deepEqual(diffNotes("a\r\nb\nc\n", "a\nb\r\nc\n"), ["Only line endings differ."]);
  assert.deepEqual(diffNotes("a\n", "a\n"), []);
  assert.deepEqual(diffNotes("", "a\n"), []);
  assert.deepEqual(diffLines("a\n", "a\r\n").map((r) => r.kind), ["same"]);
});

test("folds long equal runs and keeps context", () => {
  const a = file(30, String);
  const rows = diffLines(a, a.replace("\n15\n", "\nx\n"));
  const folded = foldSame(rows);
  assert.deepEqual(folded.filter((r) => r.kind === "fold").map((r) => r.count), [12, 11]);
  assert.deepEqual(folded.flatMap((r) => (r.kind === "fold" ? r.rows : [r])), rows);
  assert.equal(folded.length, 10);
  assert.deepEqual(foldSame(diffLines(a, a)).map((r) => r.count), [30]);
});

test("marks the words that changed", () => {
  const [before, after] = diffWords("the quick fox.", "the slow fox!");
  const join = (s) => s.map((p) => p.text).join("");
  assert.equal(join(before), "the quick fox.");
  assert.equal(join(after), "the slow fox!");
  assert.deepEqual(before.filter((p) => p.changed).map((p) => p.text), ["quick", "."]);
  assert.deepEqual(after.filter((p) => p.changed).map((p) => p.text), ["slow", "!"]);
});
