import { test } from "node:test";
import assert from "node:assert/strict";
import { page, send, settle } from "./dom.js";
import { h, render } from "../static/lib/html.js";
import { StoreProvider } from "../static/lib/store.js";
import { FileView } from "../static/views/file.js";

const actor = { user: "u", name: "Ana" };
const entry = (rev) => ({ id: "f", path: "a.txt", name: "a.txt", kind: "file", rev, cid: `c${rev}`, size: 2, actor, mod_time: "2026-01-01T00:00:00Z" });
const change = (rev) => ({ seq: rev, kind: "put", prev_rev: rev - 1, time: "2026-01-01T00:00:00Z", entry: entry(rev) });

test("the oldest loaded version is compared with the one on the next page", async (t) => {
  const body = page();
  globalThis.history = { state: null, replaceState() {}, pushState() {} };
  globalThis.location = new URL("http://drive.test/d/d/files/a.txt");
  globalThis.window = globalThis;
  globalThis.addEventListener = () => {};
  globalThis.removeEventListener = () => {};
  globalThis.getComputedStyle = () => ({ position: "static" });
  t.mock.method(globalThis, "fetch", async (url) => new Response(`line ${/rev=(\d+)/.exec(url)?.[1] ?? 3}\n`, { status: 206 }));
  const store = {
    info: { id: "d", name: "Notes", write: false }, me: { user: "u" }, seen: new Map(), folders: new Map(), holdWatchers: new Set(),
    onChanges: () => () => {}, onHolds: () => () => {},
    api: {
      fileURL: (path, { rev }) => `/files/${path}?rev=${rev}`,
      history: async ({ before, limit }) => {
        const all = [3, 2, 1].filter((rev) => !before || rev < before).map(change);
        const changes = all.slice(0, before ? limit : 2);
        return { changes, more: all.length > changes.length, next: changes.at(-1)?.seq };
      },
      latest: async () => ({}), origin: async () => null, holds: async () => [],
    },
  };
  render(h(StoreProvider, { value: store }, h(FileView, { entry: entry(3), version: 3 })), body);
  t.after(() => render(null, body));
  await settle();
  const buttons = (name) => body.all.filter((el) => el.localName === "button" && el.attributes.class === name);
  await send(buttons("last-change")[0], "click");
  await send(buttons("version")[1], "click");
  await settle();
  assert.doesNotMatch(body.textContent, /This is the first version/);
  assert.match(body.textContent, /1 line added, 1 removed/);
});
