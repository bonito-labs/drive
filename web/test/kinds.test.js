import { test } from "node:test";
import assert from "node:assert/strict";
import { decodeText, isConflictCopy, isLocal, isText, kindOf, langOf } from "../static/lib/kinds.js";

test("kinds by name", () => {
  const cases = {
    "a.MD": "markdown", "a.csv": "table", "a.ts": "code", "Makefile": "code", "README": "text", ".gitignore": "text",
    "a.PNG": "image", "a.svg": "svg", "a.html": "html", "a.pdf": "pdf", "a.m4a": "audio", "a.mov": "video",
    "a.OGV": "video", "a.ogg": "audio", "a.tar.gz": "archive", "a.bin": "other", "noext": "other", "a.constructor": "other",
  };
  for (const [name, want] of Object.entries(cases)) assert.equal(kindOf({ name, kind: "file" }), want, name);
  assert.equal(kindOf({ name: "a.md", kind: "folder" }), "folder");
  assert.equal(langOf("x.PY"), "python");
  assert.equal(langOf("constructor"), "");
});

test("tells text from binary", () => {
  const utf8 = new TextEncoder().encode("héllo 😀");
  assert.ok(isText(utf8));
  assert.ok(isText(utf8.subarray(0, utf8.length - 2)), "cut off tail");
  assert.ok(isText(new Uint8Array()));
  assert.ok(!isText(Uint8Array.of(65, 0, 66)));
  assert.ok(!isText(Uint8Array.of(65, 0xff, 66)));
  assert.equal(decodeText(Uint8Array.of(0xff, 0xfe, 104, 0, 105, 0)), "hi");
  assert.equal(decodeText(Uint8Array.of(0xfe, 0xff, 0, 104, 0, 105, 0)), "hi");
});

test("only a preview prefix can end inside a character", () => {
  for (const bytes of [Uint8Array.of(65, 0xe2), Uint8Array.of(0xff, 0xfe, 65, 0, 66), Uint8Array.of(0xfe, 0xff, 0, 65, 0)]) {
    assert.equal(decodeText(bytes, { cut: false }), null);
    assert.equal(decodeText(bytes, { cut: true }), "A");
  }
  assert.equal(decodeText(new Uint8Array(), { cut: false }), "");
  assert.equal(decodeText(Uint8Array.of(0xe2, 0x82, 0xac), { cut: false }), "\u20ac");
});

test("local paths", () => {
  for (const path of [".git/config", "a/Node_Modules/b", ".env", "a/.env.local", "._x"]) assert.ok(isLocal(path), path);
  for (const path of [".env.example", "a/environment", ".github/x"]) assert.ok(!isLocal(path), path);
});

test("conflict copies", () => {
  assert.deepEqual(isConflictCopy("plan (conflict Ada laptop 2026-12-25).md"), { original: "plan.md", who: "Ada laptop", day: "2026-12-25" });
  assert.deepEqual(isConflictCopy(".zshrc (conflict Ada 2026-12-25 2)"), { original: ".zshrc", who: "Ada", day: "2026-12-25" });
  assert.equal(isConflictCopy("a (conflict x 2026-01-01) (conflict y 2026-01-02).txt").original, "a (conflict x 2026-01-01).txt");
  assert.equal(isConflictCopy("notes (conflict resolution).md"), null);
  assert.equal(isConflictCopy("plan.md"), null);
});
