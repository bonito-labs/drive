import assert from "node:assert/strict";
import { test } from "node:test";
import { pairChanges } from "../static/views/comparison.js";

const change = (id, path) => ({ entry: { id, path } });

test("a move takes priority over another file using its original path", () => {
  const moved = change("plan", "later.md"), original = change("plan", "plan.md");
  const replacement = change("replacement", "plan.md");
  assert.deepEqual(pairChanges([replacement, moved], [original]), [[moved, original], [replacement, undefined]]);
});

test("competing additions share a row and one-sided changes stay visible", () => {
  const a = change("a", "prices"), b = change("b", "prices");
  const left = change("one", "a"), right = change("two", "b");
  assert.deepEqual(pairChanges([left, a], [right, b]), [[a, b], [left, undefined], [undefined, right]]);
  assert.deepEqual(pairChanges([], []), []);
});
