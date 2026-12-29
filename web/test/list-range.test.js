import { test } from "node:test";
import assert from "node:assert/strict";
import { page, send, settle } from "./dom.js";
import { h, render, useState } from "../static/lib/html.js";
import { List, placeOf } from "../static/lib/list.js";

const rows = ["a", "b", "c", "d", "e"].map((id) => ({ id }));
const columns = [{ id: "name", cell: (row) => row.id }];

async function list(t, place) {
  const body = page();
  const out = { picked: new Set() };
  const View = () => {
    const [picked, setPicked] = useState(() => placeOf(place)?.picked ?? new Set());
    out.picked = picked;
    return h(List, { label: "Files", rows, columns, picked, onPick: setPicked, nameOf: (row) => row.id, place });
  };
  render(h(View), body);
  await settle();
  const grid = body.querySelector(".list");
  out.key = (key, shiftKey = false) => send(grid, "keydown", { key, shiftKey });
  out.clear = () => send(grid, "pointerdown", { button: 0 });
  out.close = () => render(null, body);
  t.after(out.close);
  return out;
}
const names = (picked) => [...picked].join("");

test("Shift with the arrows extends one range from where it began", async (t) => {
  const view = await list(t, "");
  await view.key("ArrowDown", true);
  await view.key("ArrowDown", true);
  await view.key("ArrowDown", true);
  assert.equal(names(view.picked), "abc");
});

test("after the selection is cleared, a range starts at the active row and not at an old one", async (t) => {
  const view = await list(t, "");
  await view.key("ArrowDown");
  await view.key("ArrowDown");
  await view.key("ArrowDown", true);
  await view.clear();
  assert.equal(view.picked.size, 0);
  await view.key("ArrowDown", true);
  assert.equal(names(view.picked), "c");
});

test("a range keeps its start when the list is left and opened again", async (t) => {
  let view = await list(t, "folder");
  await view.key("ArrowDown");
  await view.key("ArrowDown", true);
  await view.key("ArrowDown", true);
  view.close();
  view = await list(t, "folder");
  await view.key("ArrowDown", true);
  assert.equal(names(view.picked), "abcd");
});
