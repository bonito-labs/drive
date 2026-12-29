import assert from "node:assert/strict";
import test from "node:test";
import { placeHints } from "../static/lib/places-apart.js";

function describe(...paths) {
  const entries = paths.map((path) => ({ path, name: path.split("/").at(-1) }));
  return entries.map(placeHints(entries, "Studio"));
}

test("matching drive and folder names still distinguish pins at the root", () => {
  const hints = describe("Notes", "Studio/Notes", "Archive/Notes", "Studio/Invoice");
  assert.deepEqual(hints.map((item) => item.text), ["Studio/", "Studio", "Archive", undefined]);
});

test("preserve the useful end of clipped parent names without reversing their content", () => {
  const hints = describe("Projects/Issue Alpha/Art", "Projects/Issue Beta/Art", "Projects/Delta/Art");
  assert.deepEqual(hints.map(({ text }) => text), ["Issue Alpha", "Issue Beta", "Delta"]);
  assert.equal(hints[0].dir, "rtl");
  assert.equal(hints[2].dir, undefined);
});
