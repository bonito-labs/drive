import { test } from "node:test";
import assert from "node:assert/strict";
import { openDrive } from "../static/lib/api.js";
import { startDrag } from "../static/lib/drop.js";

test("dragging a file out of the browser downloads the version on screen", (t) => {
  const store = { api: openDrive("d"), info: { write: false } };
  const entry = { kind: "file", id: "ent_1", path: "plan.txt", name: "plan.txt", rev: 7 };
  const data = new Map();
  const dataTransfer = { setData: (key, value) => data.set(key, value) };
  globalThis.location = new URL("https://drive.example/");
  t.after(() => { delete globalThis.location; });
  startDrag(store, { dataTransfer }, [entry]);
  const url = new URL(data.get("DownloadURL").split(":").slice(2).join(":"));
  assert.equal(url.pathname, "/v1/drives/d/files/plan.txt");
  assert.equal(url.searchParams.get("id"), entry.id);
  assert.equal(url.searchParams.get("rev"), String(entry.rev));
  assert.equal(url.searchParams.get("download"), "1");
});
