import { test } from "node:test";
import assert from "node:assert/strict";
import { page, settle } from "./dom.js";
import { h, render } from "../static/lib/html.js";
import { useFolder } from "../static/lib/store.js";

const file = (name, rev) => ({ id: name, parent: "root", name, path: name, kind: "file", rev });

test("a folder that could not be listed again still follows later changes", async () => {
  const body = page();
  let watch, out;
  let list = async () => {};
  const folders = new Map([["", new Map([["a", file("a", 1)], ["b", file("b", 1)]])]]);
  const store = {
    folders,
    remember: (path, entries) => folders.set(path, entries),
    onChanges: (listener) => { watch = listener; return () => { watch = undefined; }; },
    api: { listAll: (...args) => list(...args) },
  };
  let fail;
  list = () => new Promise((_, reject) => { fail = reject; });
  render(h(() => { out = useFolder(store, ""); return null; }), body);
  await settle();
  watch([{ seq: 2, kind: "delete", entry: { ...file("a", 2), deleted: true } }]);
  fail(new Error("offline"));
  await settle();
  assert.deepEqual([...out.entries.keys()], ["b"]);
  watch([{ seq: 3, kind: "put", entry: file("c", 3) }]);
  await settle();
  assert.deepEqual([...out.entries.keys()], ["b", "c"]);
  assert.equal(out.error.message, "offline");
  folders.clear();
  render(null, body);
  assert.equal(folders.size, 0, "a partial listing is not remembered");
});
