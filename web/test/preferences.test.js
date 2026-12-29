import { test } from "node:test";
import assert from "node:assert/strict";
import { preferences } from "../static/lib/preferences.js";

test("existing appearance, spacing and file order carry over independently", () => {
  const sort = { by: "changed", reversed: true };
  assert.deepEqual(preferences({ appearance: "Dark", spacing: "Spacious" }, sort), {
    appearance: "Dark", spacing: "Spacious", sort, start: "files", search: "drive",
    columns: ["who", "changed", "size"], recent: true, foldersFirst: true, preview: true,
  });
});

test("keep explicit opt-outs and an empty column selection, ignoring unknown columns", () => {
  const saved = { start: "activity", search: "folder", recent: false, foldersFirst: false, preview: false, columns: [] };
  assert.deepEqual(preferences(saved), { ...saved, appearance: "System", spacing: "Compact", sort: { by: "name", reversed: false } });
  assert.deepEqual(preferences({ columns: ["size", "name", "who", "size", "old"] }).columns, ["who", "size"]);
});

test("a malformed saved value never changes defaults or adds a sort option", () => {
  const defaults = preferences();
  for (const value of [null, true, 1, "default", {}, []]) assert.deepEqual(preferences(value, value), defaults);
  const invalid = { start: "trash", search: "all", preview: 0, appearance: "auto", spacing: "Huge", recent: "false", columns: "size" };
  assert.deepEqual(preferences(invalid, { by: "constructor", reversed: true }), defaults);
  assert.deepEqual(preferences(null, { by: "size", reversed: "false" }).sort, { by: "size", reversed: false });
});
