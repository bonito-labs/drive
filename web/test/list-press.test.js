import { test } from "node:test";
import assert from "node:assert/strict";
import { mouseSelection } from "../static/lib/list.js";

const press = { pointerType: "mouse", button: 0, shiftKey: false, ctrlKey: false, metaKey: false };

test("Mac Control-click leaves the selection for the context menu, like a right-click", () => {
  assert.equal(mouseSelection({ ...press, ctrlKey: true }, "MacIntel"), null);
  assert.equal(mouseSelection({ ...press, button: 2 }, "MacIntel"), null);
});

test("Command-click on Mac and Control-click elsewhere still toggle a row", () => {
  const toggle = { extend: false, toggle: true };
  assert.deepEqual(mouseSelection({ ...press, metaKey: true }, "MacIntel"), toggle);
  for (const platform of ["Win32", "Linux x86_64"]) {
    assert.deepEqual(mouseSelection({ ...press, ctrlKey: true }, platform), toggle);
  }
});
