import { page, send, settle } from "./dom.js";
import { test } from "node:test";
import assert from "node:assert/strict";
import { MAX_OPS } from "../static/lib/api.js";
import { h, render } from "../static/lib/html.js";
import { StoreProvider } from "../static/lib/store.js";
import { putBack, restoreFolder, TrashView } from "../static/views/trash.js";

function setupOverlays() {
  const body = page();
  const overlays = globalThis.document.createElement("div");
  body.appendChild(overlays);
  globalThis.document.getElementById = (id) => (id === "overlays" ? overlays : null);
  return overlays;
}

test("restoreFolder finds an already-restored parent by ID even when a file took the old path", async () => {
  const api = {
    async statID(id) {
      assert.equal(id, "parent-1");
      return { id: "parent-1", kind: "folder", path: "plans 2", deleted: false };
    },
    async stat(path) {
      throw new Error(`unexpected stat(${path}) when parent ID is already live`);
    },
  };
  assert.deepEqual(
    await restoreFolder(api, { id: "child-1", parent: "parent-1", path: "plans/sub/notes.txt" }, true),
    { folder: "plans 2" },
  );
});

test("a fresh restore stops at a blocking file even if the original folder moved", async () => {
  const api = {
    async statID(id) { return { id, kind: "folder", path: "archive/sub" }; },
    async stat(path) { return { path, kind: path === "plans" ? "file" : "folder" }; },
  };
  const entry = { parent: "parent-1", path: "plans/sub/notes.txt" };
  assert.deepEqual(await restoreFolder(api, entry), { blocked: "plans" });
});

test("restoreFolder reports a blocking file when the deleted parent is not live yet", async () => {
  const api = {
    async statID() {
      throw Object.assign(new Error("missing"), { code: "not_found" });
    },
    async stat(path) {
      if (path === "plans") return { id: "colleague-file", kind: "file", path: "plans" };
      throw Object.assign(new Error("missing"), { code: "not_found" });
    },
  };
  assert.deepEqual(
    await restoreFolder(api, { id: "child-1", parent: "parent-1", path: "plans/notes.txt" }),
    { blocked: "plans" },
  );
});

test("putBack accounts for every entry across batch interruption, collision refresh, and skipped descendants", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const overlays = setupOverlays();
  const bulk = Array.from({ length: MAX_OPS }, (_, i) => ({
    id: `bulk-${i}`, name: `bulk-${i}.txt`, path: `bulk-${i}.txt`, kind: "file", parent: "root", rev: 2000 - i, deleted: true,
  }));
  const skippedFolder = { id: "f-sub", name: "sub", path: "missing/sub", kind: "folder", parent: "f-missing", rev: 10, deleted: true };
  const skippedGrandchild = { id: "f-leaf", name: "leaf.txt", path: "missing/sub/leaf.txt", kind: "file", parent: "f-sub", rev: 9, deleted: true };
  const collide1 = { id: "c-1", name: "plan.txt", path: "plan.txt", kind: "file", parent: "root", rev: 8, deleted: true };
  const collide2 = { id: "c-2", name: "plan.txt", path: "plan.txt", kind: "file", parent: "root", rev: 7, deleted: true };
  const interrupted = { id: "after", name: "after.txt", path: "after.txt", kind: "file", parent: "root", rev: 6, deleted: true };

  let commitCalls = 0;
  let liveNames = ["plan.txt", "plan 2.txt"];
  let listCalls = 0;
  const store = {
    api: {
      async statID() {
        throw Object.assign(new Error("missing"), { code: "not_found" });
      },
      async stat() {
        throw Object.assign(new Error("missing"), { code: "not_found" });
      },
      async listAll({ folder }) {
        assert.equal(folder, "");
        listCalls++;
        if (listCalls > 1) liveNames = ["plan.txt", "plan 2.txt", "plan 3.txt"];
        return { entries: liveNames.map((name) => ({ name })) };
      },
      async commit(ops) {
        commitCalls++;
        if (commitCalls === 1) {
          assert.equal(ops.length, MAX_OPS);
          return {
            seq: 5000,
            results: ops.map((op) => ({ outcome: "applied", entry: { id: op.id, name: op.id + ".txt", path: op.id + ".txt", kind: "file", parent: "root", rev: 5000, deleted: false } })),
          };
        }
        if (commitCalls === 2) {
          throw Object.assign(new Error("parent missing"), { code: "stale", op: 0 });
        }
        if (commitCalls === 3) {
          // c-1 tries plan.txt -> exists
          throw Object.assign(new Error("exists"), { code: "exists", op: 0 });
        }
        if (commitCalls === 4) {
          // Fake stale cache on first listAll returned plan 3.txt, which also collides if colleague added it -> second try refreshes!
          if (ops[0].to === "plan 3.txt") throw Object.assign(new Error("exists"), { code: "exists", op: 0 });
          throw new Error("unexpected path " + ops[0].to);
        }
        if (commitCalls === 5) {
          assert.equal(ops[0].to, "plan 4.txt");
          // Now c-2 tries plan.txt -> exists
          if (ops[1].to === undefined || ops[1].to === "plan.txt") {
            throw Object.assign(new Error("exists"), { code: "exists", op: 1 });
          }
        }
        if (commitCalls === 6) {
          assert.equal(ops[0].to, "plan 4.txt");
          assert.equal(ops[1].to, "plan 5.txt");
          throw Object.assign(new Error("Connection dropped"), { code: "offline" });
        }
        throw new Error(`unexpected commit #${commitCalls}`);
      },
    },
  };

  const all = [...bulk, skippedFolder, skippedGrandchild, collide1, collide2, interrupted];
  const result = await putBack(store, all);

  assert.equal(result.done.length, MAX_OPS);
  assert.equal(result.remaining.length, 5);
  assert.deepEqual(
    result.remaining.map((e) => e.id).sort(),
    ["after", "c-1", "c-2", "f-leaf", "f-sub"],
  );
  assert.match(result.issues.get("f-sub"), /original folder first/);
  assert.match(result.issues.get("f-leaf"), /original folder first/);
  assert.equal(result.issues.get("after"), "Connection dropped");
  assert.equal(result.done.length + result.already.length + result.remaining.length, all.length);
  assert.match(overlays.textContent, /Connection dropped/);
});

test("a collision with no room for a number leaves the folder and children for review", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  setupOverlays();
  const name = "x." + "z".repeat(253);
  const folder = { id: "folder", name, path: name, kind: "folder", parent: "root", rev: 3, deleted: true };
  const child = { id: "child", name: "a", path: name + "/a", kind: "file", parent: folder.id, rev: 2, deleted: true };
  const solo = { id: "solo", name: "b", path: "b", kind: "file", parent: "root", rev: 1, deleted: true };
  const requests = [];
  const api = {
    async listAll() { return { entries: [{ name }] }; },
    async commit(ops) {
      requests.push(ops);
      if (requests.length === 1) throw Object.assign(new Error("exists"), { code: "exists", op: 0 });
      return { seq: 4, results: [{ outcome: "applied", entry: { ...solo, rev: 4, deleted: false } }] };
    },
  };
  const result = await putBack({ api }, [folder, child, solo]);
  assert.deepEqual(requests[1], [{ kind: "restore", id: solo.id, base: solo.rev }]);
  assert.equal(requests.length, 2);
  assert.deepEqual(result.remaining, [folder, child]);
  assert.match(result.issues.get(folder.id), /too long/);
  assert.equal(result.issues.get(child.id), result.issues.get(folder.id));
  assert.deepEqual(result.done.map((entry) => entry.id), [solo.id]);
  assert.equal(result.renamed, 0);
});

test("Trash can retry the original deletions when the first request fails", async (t) => {
  const body = setupOverlays().parentNode;
  const root = document.createElement("main");
  body.appendChild(root);
  globalThis.location = { pathname: "/trash/team", search: "", hash: "" };
  t.after(() => { render(null, root); delete globalThis.location; });
  const entries = ["a", "b"].map((name, i) => ({
    id: name, name, path: name, kind: "file", parent: "root", rev: 2 - i, deleted: true, actor: { name: "Ada" },
  }));
  const requests = [];
  const api = {
    async history() { return { changes: [] }; },
    async listAll() { return { entries }; },
    async commit(ops) {
      requests.push(ops);
      if (requests.length === 1) throw new Error("Connection dropped");
      return { seq: 4, results: entries.map((entry) => ({ outcome: "applied", entry: { ...entry, rev: 4, deleted: false } })) };
    },
  };
  const watchers = new Set();
  const store = {
    api, info: { id: "team", name: "Team", write: true },
    onChanges(watch) { watchers.add(watch); return () => watchers.delete(watch); },
  };
  const route = { url: location.pathname, query: new URLSearchParams() };
  render(h(StoreProvider, { value: store }, h(TrashView, { route })), root);
  for (let i = 0; i < 50 && !root.querySelector(".list"); i++) await settle();
  const button = (label) => root.all.find((node) => node.localName === "button" && node.textContent === label);
  await send(root.querySelector(".list"), "keydown", { key: "a", ctrlKey: true });
  // Advance the click delay without waiting for the ten-second toast.
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const click = async (label) => {
    const sent = send(button(label), "click");
    t.mock.timers.tick(60);
    await sent;
  };
  await click("Put back");
  assert.match(root.textContent, /Put back 0 of 2 items/);
  assert.equal(requests.length, 1);
  const later = { ...entries[0], id: "later", name: "later", path: "later", rev: 3 };
  for (const watch of watchers) watch([{ kind: "delete", entry: later }]);
  await Promise.resolve();
  await click("Put back remaining");
  assert.deepEqual(requests[1], entries.map(({ id, rev }) => ({ kind: "restore", id, base: rev })));
  assert.equal(requests.length, 2);
  assert.equal(button("Put back remaining"), undefined);
  assert.match(root.textContent, /later/);
});
