import { test } from "node:test";
import assert from "node:assert/strict";
import { diffNotes, diffWords } from "../static/lib/diff.js";
import { unseenParts } from "../static/lib/format.js";

test("a change of ending is visible beside a change of text, even in a file with both kinds", () => {
  const changed = ["Some line endings changed."];
  for (const [a, b] of [
    ["a\r\nb\r\nc\nd\r\n", "a\r\nb\nc\nd!\r\n"],
    ["a\r\nfoo bar\r\nc\n", "a\r\nfoo baz\nc\n"],
    ["a\r\nb\r\nc\n", "a\r\nb\nnew\nc\n"],
    ["a\r\nb\r\n", "new\r\na\r\nb!\n"],
    ["a\r\nb\r\n", "a\r\nb!\nc\r\n"],
    ["a\r\nb\nc\r\nd\n", "a\nb\r\nc!\r\nd\n"],
  ]) {
    assert.deepEqual(diffNotes(a, b), changed);
    assert.deepEqual(diffNotes(b, a), changed);
  }
});

test("a line inserted beside its twin does not change the twin's ending", () => {
  for (const [a, b] of [
    ["a\r\nb\n", "a\r\nnew\nb\n"],
    ["x\r\ny\n", "x\nx\r\ny\n"],
    ["a\r\n\r\nb\n", "a\r\n\n\r\nb\n"],
    ["a\r\nb\n", "a!\r\nb!\n"],
  ]) {
    assert.deepEqual(diffNotes(a, b), []);
    assert.deepEqual(diffNotes(b, a), []);
  }
});

test("a cut comparison can show changed endings but cannot know how either file ends", () => {
  assert.deepEqual(diffNotes("a\r\nb\r\n", "xa\r\nb", true), []);
  assert.deepEqual(diffNotes("xa\r\nb", "a\r\nb\r\n", true), []);
  assert.deepEqual(diffNotes("a\nb\n", "a\nb", true), []);
  assert.deepEqual(diffNotes("a\r\nb\r\n", "a\nb\n", true), ["Line endings changed from CRLF to LF."]);
});

test("a digit keycap immediately after a word stays separate from the word", () => {
  const prefix = { text: "v", changed: false };
  const keycap = "1\uFE0F\u20E3";
  assert.deepEqual(diffWords("v" + keycap, "v"), [
    [prefix, { text: keycap, changed: true }],
    [prefix],
  ]);
});

test("word highlights keep emoji intact while exposing hidden characters in text", () => {
  const hidden = (a, b) => diffWords(a, b).flat().flatMap(({ text }) => unseenParts(text).filter((p) => typeof p !== "string"));
  for (const [a, b] of [
    ["👨\u200D👩\u200D👧", "👨\u200D👩\u200D👦"],
    ["👩", "👩\u200D💻"],
    ["👩🏾\u200D💻", "👩🏻\u200D💻"],
    ["❤\uFE0F", "✔\uFE0F"],
    ["#\uFE0F\u20E3", "*\uFE0F\u20E3"],
    ["1\uFE0F\u20E3", "2\uFE0F\u20E3"],
  ]) {
    assert.deepEqual(hidden(a, b), []);
    assert.deepEqual(diffWords(a, b), [a, b].map((text) => [{ text, changed: true }]));
  }
  assert.deepEqual(hidden("ab", "a\u200Db"), [{ unseen: ["U+200D"] }]);
  assert.deepEqual(hidden("👩a", "👩\u200Da"), [{ unseen: ["U+200D"] }]);
});
