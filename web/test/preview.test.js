import { test } from "node:test";
import assert from "node:assert/strict";
import { h, render } from "../static/lib/html.js";
import { StoreProvider } from "../static/lib/store.js";
import { Preview, readText } from "../static/views/preview.js";

const store = { info: { id: "d" }, api: { fileURL: (path) => `/files/${path}` } };
// preact compares the container it draws into with the document.
globalThis.document = {};

test("a whole file that ends inside a character is not shown as text", async (t) => {
  t.mock.method(globalThis, "fetch", async () => new Response(Uint8Array.of(65, 0xe2), { status: 206 }));
  const entry = { id: "e", path: "a.txt", size: 2 };
  assert.equal((await readText(store, entry, 1)).text, null);
  assert.equal((await readText(store, { ...entry, size: 9 }, 1, undefined, 2)).text, "A");
});

/** Renders a hook component that draws nothing, and answers with the last thing it returned. */
async function drawn(view, props) {
  let out;
  const root = { childNodes: [], firstChild: null };
  const Probe = () => {
    out = view(props);
    return null;
  };
  const draw = (child) => render(h(StoreProvider, { value: store }, child), root);
  draw(h(Probe));
  for (let n = 0; n < 20; n++) await new Promise((done) => setTimeout(done, 10));
  draw(null);
  return out;
}

test("an empty file says so and can still be downloaded", async () => {
  for (const name of ["a.png", "a.mp3", "a.pdf", "a.html"]) {
    const view = await drawn(Preview, { entry: { id: "e", path: name, name, size: 0, rev: 1 }, source: false });
    assert.equal(view.type.name, "NoPreview", name);
  }
  const entry = { id: "t", path: "a.txt", name: "a.txt", size: 0, rev: 1 };
  const text = await drawn(Preview, { entry, source: false });
  const view = await drawn(text.type, text.props);
  assert.equal(view.type.name, "NoPreview");
  const empty = await drawn(view.type, view.props);
  assert.equal(empty.props.title, "This file is empty");
  assert.ok(empty.props.action);
});
