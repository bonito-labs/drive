import assert from "node:assert/strict";
import test from "node:test";
import { readSeparate, reminders, reviewed, sameFiles, separateIDs } from "../static/lib/separate.js";

const path = "separate/f_original/f_new";
test("only explicit pairs of distinct IDs identify a review", () => {
  assert.deepEqual(separateIDs(path), ["f_original", "f_new"]);
  for (const invalid of ["", "order.txt", "separate/a", "separate/a/a", "separate/a/b/c", "separate/../b"]) {
    assert.equal(separateIDs(invalid), null);
  }
});

test("reminders are bounded, deduplicated and isolated by drive and user", (t) => {
  const saved = new Map();
  const old = Object.getOwnPropertyDescriptor(globalThis, "localStorage");
  t.after(() => {
    if (old) Object.defineProperty(globalThis, "localStorage", old);
    else delete globalThis.localStorage;
  });
  Object.defineProperty(globalThis, "localStorage", { configurable: true, value: {
    getItem: (key) => saved.get(key), setItem: (key, value) => saved.set(key, value),
  } });
  const local = reminders("u", "d");
  for (let i = 0; i < 20; i++) local.update(path + i, true);
  local.update(path, true);
  local.update(path, true);
  const reopened = reminders("u", "d");
  assert.equal(reopened.paths.length, 12);
  assert.deepEqual(reopened.paths.filter((id) => id === path), [path]);
  assert.deepEqual(reminders("u", "other").paths, []);
  assert.deepEqual(reminders("other", "d").paths, []);
  reopened.update(path, false);
  assert.equal(reminders("u", "d").paths.includes(path), false);
  Object.defineProperty(globalThis, "localStorage", { get() { throw new Error("blocked"); } });
  const blocked = reminders("u", "d");
  assert.deepEqual(blocked.update(path, true), [path]);
  assert.deepEqual(blocked.update(path, false), []);
});

test("a page with an older list keeps what another tab wrote", (t) => {
  const saved = new Map();
  let full = false;
  const old = Object.getOwnPropertyDescriptor(globalThis, "localStorage");
  t.after(() => {
    if (old) Object.defineProperty(globalThis, "localStorage", old);
    else delete globalThis.localStorage;
  });
  Object.defineProperty(globalThis, "localStorage", { configurable: true, value: {
    getItem: (key) => saved.get(key) ?? null,
    setItem: (key, value) => { if (full) throw new Error("full"); saved.set(key, value); },
  } });
  const other = "separate/f_original/f_third";
  const a = reminders("u", "d");
  a.update(path, true);
  const b = reminders("u", "d");
  b.update(other, true);
  assert.deepEqual(a.update(path, false), [other]);
  assert.deepEqual(b.update(other, false), []);
  assert.deepEqual(reminders("u", "d").paths, []);
  full = true;
  assert.deepEqual(a.update(path, true), [path]);
  assert.deepEqual(a.update(other, true), [other, path]);
});

test("look up by ID, distinguish a move or new revision from an unchanged pair", async () => {
  const api = { statID: async (id) => ({ id, kind: "file", path: id === "f_original" ? "print-order.txt" : "order.txt", rev: id === "f_original" ? 8 : 9 }) };
  const files = await readSeparate(api, path);
  assert.deepEqual(files.map((file) => file.rev), [8, 9]);
  assert.ok(sameFiles(files, await readSeparate(api, path)));
  assert.ok(!sameFiles(files, [{ ...files[0], rev: 10 }, files[1]]));
  assert.ok(!sameFiles(files, [files[0], { ...files[1], path: "again.txt" }]));
  assert.ok(!sameFiles(files, [null, files[1]]));
});

test("the app hears which revisions were reviewed, and the drive's for a file that is gone", () => {
  const ids = { drive: "d", moved_id: "f_original", id: "f_new" };
  assert.deepEqual(reviewed("d", path, [{ rev: 8 }, { rev: 9 }]), { ...ids, moved_rev: 8, rev: 9 });
  assert.deepEqual(reviewed("d", path, [null, { rev: 9 }], 10), { ...ids, moved_rev: 10, rev: 9 });
  assert.deepEqual(reviewed("d", path, [{ rev: 8 }, null], 10), { ...ids, moved_rev: 8, rev: 10 });
  assert.deepEqual(reviewed("d", path, [null, null], 10), { ...ids, moved_rev: 10, rev: 10 });
});

test("a dismissal needs two exact revisions, including a bound for a missing file", () => {
  for (const rev of [undefined, null, -1, 1.5, "9", Number.MAX_SAFE_INTEGER + 1]) {
    assert.throws(() => reviewed("d", path, [null, { rev: 9 }], rev), /both revisions/);
    assert.throws(() => reviewed("d", path, [{ rev: 8 }, { rev }]), /both revisions/);
  }
});

test("missing and deleted files are unavailable, transient errors can be retried", async () => {
  const api = { statID: async (id) => {
    if (id === "f_new") throw Object.assign(new Error("gone"), { code: "not_found" });
    return { id, kind: "file", deleted: true };
  } };
  assert.deepEqual(await readSeparate(api, path), [null, null]);
  await assert.rejects(readSeparate({ statID: async (id) => ({ id, kind: "folder" }) }, path), /two files/);
  await assert.rejects(readSeparate({ statID: async () => ({ id: "wrong", kind: "file" }) }, path), /two files/);
  await assert.rejects(readSeparate({ statID: async () => { throw new Error("offline"); } }, path), /offline/);
});
