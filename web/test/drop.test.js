import { test } from "node:test";
import assert from "node:assert/strict";
import { page } from "./dom.js";
import { h, render } from "../static/lib/html.js";
import { useDropFolder } from "../static/lib/drop.js";

test("a file drop still uploads when the browser exposes only the files list", async (t) => {
  const body = page();
  t.after(() => render(null, body));
  const queued = [];
  const store = { info: { write: true }, uploads: { add: (...args) => queued.push(args) } };
  let handlers;
  function Target() {
    [, handlers] = useDropFolder(store, "docs", "folder-1");
    return null;
  }
  render(h(Target), body);
  const file = new File(["hello"], "note.txt");
  handlers.onDrop({
    dataTransfer: { types: ["Files"], items: [], files: [file] },
    preventDefault() {},
    stopPropagation() {},
  });
  await new Promise((done) => setImmediate(done));
  assert.equal(queued.length, 1);
  const [path, found, id] = queued[0];
  assert.equal(path, "docs");
  assert.equal(id, "folder-1");
  assert.deepEqual(found.files, [{ path: file.name, file }]);
});
