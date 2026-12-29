import assert from "node:assert/strict";
import { test } from "node:test";
import { madeFromText, staleText, touches } from "../static/views/origin.js";

test("only the incomplete restore gets a warning when there are no inputs", () => {
  const plain = { inputs: [], changed: false };
  const restored = { ...plain, incomplete: true };
  assert.equal(staleText(plain), "");
  assert.equal(madeFromText(plain), "");
  assert.equal(staleText(restored), "The original writer and source files for this restored version are unknown.");
  assert.equal(madeFromText(restored), "");
});

test("a hidden source is anonymous and is not assumed to be deleted", () => {
  const input = { id: "source", path: "", state: "current" };
  assert.equal(madeFromText({ inputs: [input] }), "Made from a file you cannot see");
  const gone = { inputs: [{ ...input, state: "gone" }] };
  assert.equal(staleText(gone), "A source file is unavailable.");
  assert.equal(madeFromText(gone), "");
  assert.equal(touches([{ entry: { id: "folder", kind: "folder", path: "data" } }], gone.inputs), false);
  assert.equal(touches([{ entry: { id: input.id } }], gone.inputs), true);
});
