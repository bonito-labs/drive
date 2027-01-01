import assert from "node:assert/strict";
import { test } from "node:test";
import { mergeChoice, signature } from "../static/views/drafts.js";

const deletion = (files) => ({
  kind: "delete",
  entry: { id: "folder", kind: "folder", path: "notes", rev: 1 },
  files,
});

test("a changed file count makes a folder deletion a new review", () => {
  const shown = (files) => signature({ changed: [deletion(files)] });
  assert.notEqual(shown(1), shown(2));
  assert.equal(shown(undefined), shown(0));
});

test("refreshing keeps unchanged choices but clears a deletion that now covers more files", () => {
  const edit = { kind: "put", entry: { id: "file", path: "readme", rev: 3 } };
  const before = [edit, deletion(1)];
  const after = [edit, deletion(2)];
  for (const chosen of [null, new Set(["file", "folder"])]) {
    assert.deepEqual(mergeChoice(chosen, before, after), new Set(["file"]));
  }
});
