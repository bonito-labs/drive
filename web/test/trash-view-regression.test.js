import { page, send, settle } from "./dom.js";
import { test } from "node:test";
import assert from "node:assert/strict";
import { h, render } from "../static/lib/html.js";
import { StoreProvider } from "../static/lib/store.js";
import { TrashView } from "../static/views/trash.js";

async function searchDuringRestore(t, restoreRev) {
  const root = page();
  t.after(() => render(null, root));
  const entries = ["plan.txt", "plans.md"].map((name) => ({
    id: name, name, path: name, kind: "file", parent: "root", rev: 2, deleted: true, actor: { name: "Ada" },
  }));
  const search = Promise.withResolvers();
  const watchers = new Set();
  let searching = false;
  const store = {
    info: { id: "team", name: "Team", write: true },
    onChanges(watch) { watchers.add(watch); return () => watchers.delete(watch); },
    api: {
      async history() { return { changes: [] }; },
      async listAll({ glob }) {
        if (!glob) return { entries };
        searching = true;
        return search.promise;
      },
    },
  };
  const route = { url: "/trash/team", query: new URLSearchParams() };
  render(h(StoreProvider, { value: store }, h(TrashView, { route })), root);
  for (let i = 0; i < 50 && !root.querySelector(".list"); i++) await settle();
  const field = root.querySelector("input");
  field.value = "plan";
  await send(field, "input");
  for (let i = 0; i < 50 && !searching; i++) await settle();
  assert.ok(searching);
  for (const watch of watchers) watch([{ kind: "restore", entry: { ...entries[0], deleted: false, rev: restoreRev } }]);
  search.resolve({ entries });
  await settle();
  return root.textContent;
}

test("a pending trash search respects restores received after its snapshot", async (t) => {
  const text = await searchDuringRestore(t, 3);
  assert.match(text, /plans\.md/);
  assert.doesNotMatch(text, /plan\.txt/);
});

test("a delayed restore cannot hide a newer deletion in pending search results", async (t) => {
  assert.match(await searchDuringRestore(t, 1), /plan\.txt/);
});
