import { test } from "node:test";
import assert from "node:assert/strict";
import { page } from "./dom.js";
import { h, render } from "../static/lib/html.js";
import { StoreProvider } from "../static/lib/store.js";
import { SearchView } from "../static/views/search.js";

async function search(complete) {
  const body = page();
  globalThis.history = { state: null, replaceState() {}, pushState() {} };
  globalThis.location = new URL("http://drive.test/d/d/search?q=needle");
  const store = {
    info: { id: "d", name: "Notes" }, seen: new Map(), folders: new Map(), onChanges: () => () => {}, me: {},
    api: {
      listAll: async () => ({ entries: [], more: false }),
      search: async () => ({ hits: [] }),
      grep: async () => ({ matches: [], complete, cursor: complete ? undefined : "next", total: 0, skipped: 0 }),
      drives: async () => [],
    },
  };
  render(h(StoreProvider, { value: store }, h(SearchView, { route: { path: "docs", query: new URLSearchParams("q=needle") } })), body);
  await new Promise((done) => setTimeout(done, 700));
  const text = body.textContent;
  render(null, body);
  return text;
}

test("a search that has not looked everywhere does not say that nothing matches", async () => {
  assert.match(await search(true), /matches “needle”/);
  const part = await search(false);
  assert.match(part, /Not everything was searched/);
  assert.doesNotMatch(part, /matches “needle”/);
});
