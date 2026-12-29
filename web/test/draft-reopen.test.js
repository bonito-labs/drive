import assert from "node:assert/strict";
import { test } from "node:test";
import { acceptBody, signature } from "../static/views/drafts.js";

const changed = ["a", "b"].map((id) => ({ kind: "put", entry: { id, path: id, rev: 1 } }));
const review = { seq: 9, base: 4, changed, round: 7 };

test("accept echoes only an opening supplied by the server", () => {
  assert.deepEqual(acceptBody(review, null), { seq: 9, base: 4 });
  const open = { ...review, opening: "first" };
  assert.deepEqual(acceptBody(open, null), { seq: 9, base: 4, opening: "first" });
  assert.deepEqual(acceptBody(open, new Set(["b"])), { seq: 9, base: 4, opening: "first", only: ["b"] });
});

test("a reopen alone needs a fresh look, an unrelated update does not", () => {
  const open = { ...review, opening: "first" };
  assert.notEqual(signature(open), signature({ ...open, opening: "second" }));
  assert.notEqual(signature(open), signature(review));
  assert.equal(signature(open), signature({ ...open, seq: 10, base: 5, round: 8 }));
});
