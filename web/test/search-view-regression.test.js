import { test } from "node:test";
import assert from "node:assert/strict";
import { excerpt, plainly } from "../static/views/search.js";

test("snippet cleanup respects accent and sigma folding in literal matches", () => {
  for (const [text, query] of [["#Café", "#cafe"], ["#ΟΣ", "#οσ"]]) {
    assert.equal(excerpt(plainly(text, query), query)[1], text);
  }
});

test("snippet cleanup keeps punctuation that belongs to a literal match", () => {
  assert.deepEqual(excerpt(plainly("#Bug report", "#bug"), "#bug"), ["", "#Bug", " report"]);
  assert.equal(plainly("**launch** today", "**launch**", "notes.md"), "**launch** today");
});

test("snippet cleanup keeps a matching link target even when its words occur in the label", () => {
  const line = "Read [launch plan](launch-plan.md) today";
  assert.equal(excerpt(plainly(line, "launch-plan.md", "notes.md"), "launch-plan.md")[1], "launch-plan.md");
  assert.equal(plainly(line, "launch plan", "notes.md"), "Read launch plan today");
});
