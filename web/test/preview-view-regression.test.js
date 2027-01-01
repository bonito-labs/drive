import { test } from "node:test";
import assert from "node:assert/strict";
import { page } from "./dom.js";
import { h, render } from "../static/lib/html.js";
import { StoreProvider } from "../static/lib/store.js";
import { Body } from "../static/views/preview.js";

test("identical Markdown in another drive resolves links and images against that drive", (t) => {
  const root = page();
  t.after(() => render(null, root));
  const entry = { name: "readme.md", path: "docs/readme.md" };
  const text = "[Notes](notes.md) ![Map](map.png)";
  for (const id of ["first", "second"]) {
    const store = { info: { id }, api: { fileURL: (path) => `/raw/${id}/${path}` } };
    render(h(StoreProvider, { value: store }, h(Body, { entry, text, kind: "markdown" })), root);
    assert.deepEqual(
      [root.querySelector("a").attributes.href, root.querySelector("img").attributes.src],
      [`/files/${id}/docs/notes.md`, `/raw/${id}/docs/map.png`],
    );
  }
});
