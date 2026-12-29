import { test } from "node:test";
import assert from "node:assert/strict";
import { page, send, settle } from "./dom.js";
import { h, render } from "../static/lib/html.js";
import { RenameField } from "../static/lib/entry.js";

test("Enter and Escape that belong to an input method leave the name being typed", async () => {
  const body = page();
  const renamed = [];
  let done = 0;
  render(h(RenameField, { entry: { name: "a.txt", kind: "file" }, onRename: async (_, name) => { renamed.push(name); }, onDone: () => done++ }), body);
  await settle();
  const field = body.querySelector("input");
  field.value = "にほn.txt";
  await send(field, "keydown", { key: "Enter", isComposing: true });
  await send(field, "keydown", { key: "Escape", isComposing: true });
  assert.deepEqual([renamed, done], [[], 0]);
  field.value = "日本.txt";
  await send(field, "keydown", { key: "Enter" });
  assert.deepEqual([renamed, done], [["日本.txt"], 1]);
  render(null, body);
});
