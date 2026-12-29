import { test } from "node:test";
import assert from "node:assert/strict";
import { placesApart } from "../static/views/search.js";

test("a nested folder with its parent's name keeps enough context to tell files apart", () => {
  const labels = (...folders) => [...placesApart(folders.map((folder) => ({ name: "index.md", path: `${folder}/index.md` }))).values()];
  assert.deepEqual(labels("Team/docs", "Team/docs/docs"), ["docs", "docs/docs"]);
  assert.deepEqual(labels("docs", "docs/docs", "Team/docs"), ["docs", "docs/docs", "Team/docs"]);
});
