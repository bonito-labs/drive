import assert from "node:assert/strict";
import { test } from "node:test";
import { acceptBody, chosenIds, mergeChoice, signature, tally, toggleOne, wordOf } from "../static/views/drafts.js";

const change = (id, more = {}) => ({ kind: "put", entry: { id, path: id, rev: 1 }, ...more });
const stuck = (id) => change(id, { conflict: { id: `${id}-copy`, rev: 2 }, reason: "Both changed it." });
const review = (...changed) => ({ seq: 9, base: 4, changed });

test("everything that can be accepted is chosen at first", () => {
  assert.deepEqual([...chosenIds([change("a"), stuck("b"), change("c")], null)], ["a", "c"]);
});

test("toggling leaves out and takes back, and a full choice is everything again", () => {
  const all = [change("a"), change("b"), change("c")];
  const two = toggleOne(all, null, "b");
  assert.deepEqual([...two], ["a", "c"]);
  assert.equal(toggleOne(all, two, "b"), null);
});

test("counts and words of the bar", () => {
  const all = [change("a"), change("b"), change("c"), change("d")];
  assert.deepEqual(tally(all, null), { count: 4, total: 4, every: true, some: false, label: "4 changes", button: "Accept all" });
  assert.deepEqual(tally(all, new Set(["a", "b", "c"])), { count: 3, total: 4, every: false, some: true, label: "3 of 4 chosen", button: "Accept 3" });
  assert.equal(tally(all, new Set()).button, "Accept 0");
  assert.equal(tally([change("a")], null).label, "1 change");
});

test("a change that cannot be accepted keeps the count short of all", () => {
  const sum = tally([change("a"), stuck("b")], null);
  assert.equal(sum.label, "1 of 2 chosen");
  assert.equal(sum.button, "Accept 1");
  assert.equal(sum.every, true);
});

test("all chosen sends no list, a part sends its ids", () => {
  assert.deepEqual(acceptBody(review(change("a"), change("b")), null), { seq: 9, base: 4 });
  assert.deepEqual(acceptBody(review(change("a"), change("b")), new Set(["b"])), { seq: 9, base: 4, only: ["b"] });
  assert.deepEqual(acceptBody(review(change("a"), stuck("b")), null), { seq: 9, base: 4, only: ["a"] });
});

test("a choice of 2,000 changes is still everything", () => {
  const many = Array.from({ length: 2000 }, (_, i) => change(`f${i}`));
  assert.deepEqual(acceptBody(review(...many), null), { seq: 9, base: 4 });
  assert.equal(tally(many, null).label, "2,000 changes");
});

test("a new review keeps only chosen versions, even when all were chosen", () => {
  const before = [change("a"), change("b"), change("c")];
  const chosen = new Set(["a", "b"]);
  assert.deepEqual([...mergeChoice(chosen, before, [change("a"), change("c"), change("new")])], ["a"]);
  assert.deepEqual([...mergeChoice(chosen, before, [change("a"), stuck("b")])], ["a"]);
  assert.deepEqual([...mergeChoice(null, before, [change("a"), change("new")])], ["a"]);
  assert.equal(mergeChoice(null, before, [change("a"), change("b")]), null);
});

test("reviews that show the same page are equal", () => {
  const one = review(change("a"));
  assert.equal(signature(one), signature({ ...one, seq: 12, base: 7 }));
  for (const other of [change("a", { entry: { id: "a", path: "a", rev: 2 } }), change("a", { was: { path: "a", rev: 3 } }), stuck("a")]) {
    assert.notEqual(signature(one), signature(review(other)));
  }
});

test("one word for each kind of change", () => {
  const was = { path: "a" };
  assert.deepEqual(
    [["put"], ["mkdir"], ["put", was], ["move", was], ["delete", was], ["restore"]].map(([kind, before]) => wordOf({ kind, was: before })),
    ["New", "New", "Changed", "Moved", "Deleted", "Put back"],
  );
});
