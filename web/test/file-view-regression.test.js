import { test } from "node:test";
import assert from "node:assert/strict";
import { page, waitForView } from "./dom.js";
import { h, render } from "../static/lib/html.js";
import { StoreProvider } from "../static/lib/store.js";
import { FileView } from "../static/views/file.js";

const time = "2026-01-01T00:00:00Z";
function change(rev) {
  const entry = {
    id: "f", path: "a.txt", name: "a.txt", kind: "file", rev, cid: "c" + rev,
    size: 2, actor: { user: "u", name: "Ana" }, mod_time: time,
  };
  return { seq: rev, kind: "put", prev_rev: rev - 1, message: "Revision " + rev, time, entry };
}

async function pendingHistory(t) {
  const body = page();
  globalThis.window = globalThis;
  globalThis.location = new URL("http://drive.test/d/d/files/a.txt");
  globalThis.addEventListener = globalThis.removeEventListener = () => {};
  globalThis.getComputedStyle = () => ({ position: "static" });
  t.mock.method(globalThis, "fetch", async () => new Response("a\n", { status: 206 }));
  const watchers = new Set();
  let requested = false;
  const { promise, resolve, reject } = Promise.withResolvers();
  const store = {
    info: { id: "d", name: "Notes", write: false }, me: { user: "u" }, seen: new Map(), folders: new Map(), holdWatchers: new Set(),
    onChanges(fn) { watchers.add(fn); return () => watchers.delete(fn); },
    onHolds: () => () => {},
    api: {
      fileURL: () => "/files/a.txt",
      history: () => { requested = true; return promise; },
      latest: async () => ({}), origin: async () => null, holds: async () => [],
    },
  };
  render(h(StoreProvider, { value: store }, h(FileView, { entry: change(1).entry, version: 1 })), body);
  t.after(() => render(null, body));
  await waitForView(() => requested && watchers.size > 0);
  for (const fn of watchers) fn([change(2), change(3)], 3);
  const revisions = () => body.textContent.match(/Revision \d/g);
  await waitForView(() => revisions()?.length >= 2);
  assert.deepEqual(revisions(), ["Revision 3", "Revision 2"]);
  return { body, revisions, resolve, reject };
}

test("a late first history page keeps newer live changes and shows overlapping changes once", async (t) => {
  const { revisions, resolve } = await pendingHistory(t);
  resolve({ changes: [change(2), change(1)], more: false });
  await waitForView(() => revisions()?.includes("Revision 1"));
  assert.deepEqual(revisions(), ["Revision 3", "Revision 2", "Revision 1"]);
});

test("a failed first history page shows the error alongside live changes", async (t) => {
  const { body, revisions, reject } = await pendingHistory(t);
  reject(new Error("History unavailable"));
  await waitForView(() => body.textContent.includes("History unavailable"));
  assert.match(body.textContent, /History unavailable/);
  assert.deepEqual(revisions(), ["Revision 3", "Revision 2"]);
});
