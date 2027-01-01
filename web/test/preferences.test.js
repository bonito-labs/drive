import { test } from "node:test";
import assert from "node:assert/strict";
import { preferences } from "../static/lib/preferences.js";

function mockStorage(t) {
  const old = Object.getOwnPropertyDescriptor(globalThis, "localStorage");
  t.after(() => {
    if (old) Object.defineProperty(globalThis, "localStorage", old);
    else delete globalThis.localStorage;
  });
  const storage = new Map();
  Object.defineProperty(globalThis, "localStorage", { configurable: true, value: {
    getItem: (key) => storage.get(key) ?? null,
    setItem: (key, value) => storage.set(key, value),
  } });
  return storage;
}

test("changing spacing preserves an appearance saved by another tab", async (t) => {
  const storage = mockStorage(t);
  const { choose } = await import("../static/lib/preferences.js?tab");
  storage.set("bonito.preferences", JSON.stringify({ appearance: "Dark" }));
  assert.equal(choose("spacing", "Spacious"), true);
  const saved = JSON.parse(storage.get("bonito.preferences"));
  assert.equal(saved.spacing, "Spacious");
  assert.equal(saved.appearance, "Dark");
});

test("the next change retries unsaved preferences and preserves other tabs' edits", async (t) => {
  const storage = mockStorage(t);
  const key = "bonito.preferences";
  storage.set(key, JSON.stringify({ spacing: "Compact" }));
  const { choose } = await import("../static/lib/preferences.js?retry");
  t.mock.method(localStorage, "setItem", () => { throw new Error("Storage full"); }, { times: 1 });
  assert.equal(choose("spacing", "Spacious"), false);
  storage.set(key, JSON.stringify({ spacing: "Compact", appearance: "Dark" }));
  assert.equal(choose("preview", false), true);
  assert.deepEqual(JSON.parse(storage.get(key)), { spacing: "Spacious", appearance: "Dark", preview: false });

  storage.set(key, JSON.stringify({ spacing: "Compact", appearance: "Dark", preview: false }));
  assert.equal(choose("recent", false), true);
  assert.equal(JSON.parse(storage.get(key)).spacing, "Compact");
});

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
