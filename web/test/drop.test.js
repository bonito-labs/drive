import { test } from "node:test";
import assert from "node:assert/strict";
import { page } from "./dom.js";
import { h, render } from "../static/lib/html.js";
import { startDrag, useDropFolder } from "../static/lib/drop.js";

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
  // Even a live internal selection cannot turn an outside file into a move.
  const source = new EventTarget();
  Object.assign(source, { dataset: {}, isConnected: true });
  startDrag(store, { currentTarget: source, dataTransfer: { setData() {} } }, [{ kind: "folder", path: "move" }]);
  const file = new File(["hello"], "note.txt");
  handlers.onDrop({
    dataTransfer: { types: ["Files", "text/plain"], items: [], files: [file] },
    preventDefault() {},
    stopPropagation() {},
  });
  await new Promise((done) => setImmediate(done));
  assert.equal(queued.length, 1);
  const [path, found, id] = queued[0];
  assert.equal(path, "docs");
  assert.equal(id, "folder-1");
  assert.deepEqual(found.files, [{ path: file.name, file }]);
  source.dispatchEvent(new Event("dragend"));
});

test("a drag without a custom type needs a live source in this drive", (t) => {
  const body = page();
  t.after(() => render(null, body));
  const store = { info: { write: true } };
  let handlers;
  function Target() {
    [, handlers] = useDropFolder(store, "docs", "folder-1");
    return null;
  }
  render(h(Target), body);
  const over = () => {
    const dataTransfer = { types: ["text/plain", "text/uri-list", "text/html"] };
    handlers.onDragOver({ dataTransfer, preventDefault() {}, stopPropagation() {} });
    return dataTransfer.dropEffect;
  };
  assert.equal(over(), undefined);
  const source = new EventTarget();
  Object.assign(source, { dataset: {}, isConnected: true });
  startDrag(store, { currentTarget: source, dataTransfer: { setData() {} } }, [{ kind: "folder", path: "notes" }]);
  assert.equal(over(), "move");
  source.isConnected = false;
  assert.equal(over(), undefined);
  source.isConnected = true;
  source.dispatchEvent(new Event("dragend"));
  assert.equal(over(), undefined);
});
