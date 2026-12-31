import { test } from "node:test";
import assert from "node:assert/strict";
import { excerpt, placesApart, plainly } from "../static/views/search.js";

test("marks the match whatever its case, with text that looks like a pattern", () => {
  assert.deepEqual(excerpt("Visit North (a.b) today", "north (A.B)"), ["Visit ", "North (a.b)", " today"]);
  assert.deepEqual(excerpt("axb", "a.b"), ["", "", "axb"]);
});

test("cuts a long line around the match", () => {
  const [before, match, after] = excerpt(`${"x".repeat(500)}needle${"y".repeat(500)}`, "needle");
  assert.equal(before, `…${"x".repeat(16)}`);
  assert.equal(match, "needle");
  assert.ok(after.endsWith("…") && after.length < 200);
});

test("never cuts a character in half", () => {
  const [before, , after] = excerpt(`${"🦆".repeat(40)}ab needle ${"🦆".repeat(200)}`, "needle");
  assert.ok(before.isWellFormed() && after.isWellFormed());
});

test("a line reads as text, without the signs of its table, list or heading", () => {
  assert.equal(plainly("| Strap | 4 | longer strap |", "strap"), "Strap, 4, longer strap");
  assert.equal(plainly("- [x] Strap with a screw", "strap"), "Strap with a screw");
  assert.equal(plainly("## Straps", "strap"), "Straps");
  assert.equal(plainly("**Launch:** 9 March 2027", "march", "a.md"), "Launch: 9 March 2027");
  assert.equal(plainly("The [launch plan](Launch%20plan.md) is", "launch", "a.md"), "The launch plan is");
  assert.equal(plainly("The [launch plan](Launch%20plan.md) is", "20plan", "a.md"), "The [launch plan](Launch%20plan.md) is");
  assert.equal(plainly("a | b", "b"), "a | b");
  assert.equal(plainly("# 4", "#"), "# 4");
  assert.equal(plainly('<text x="4" fill="#1d24">Strap</text>', "strap", "clamp.svg"), "Strap");
  assert.equal(plainly('<g id="strap">', "strap", "clamp.svg"), '<g id="strap">');
  assert.equal(plainly("Map<Strap> of straps", "strap", "a.ts"), "Map<Strap> of straps");
});

test("files of the same name are told apart by where their folders differ", () => {
  const files = (...paths) => paths.map((path) => ({ path, name: path.split("/").at(-1) }));
  const apart = (...paths) => [...placesApart(files(...paths)).values()];
  assert.deepEqual(apart("Parts/Aveiro/Quotes/q.csv", "Parts/Webbing Co/Quotes/q.csv", "a.md"), ["Aveiro", "Webbing Co"]);
  assert.deepEqual(apart("A/x/Q/q.csv", "A/y/Q/q.csv", "B/x/Q/q.csv"), ["A/x", "A/y", "B/x"]);
  assert.deepEqual(apart("A/q.csv", "A/B/q.csv", "q.csv"), ["A", "A/B", ""]);
  assert.deepEqual(apart("A/q.csv", "A/B/q.csv"), ["A", "B"]);
  assert.deepEqual(apart("A/q.csv", "A/q.csv"), []);
});
