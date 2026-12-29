import { test } from "node:test";
import assert from "node:assert/strict";
import { page, send, settle } from "./dom.js";
import { h, render } from "../static/lib/html.js";
import { navigate, urlFor, useRoute } from "../static/lib/router.js";
import { StoreProvider } from "../static/lib/store.js";
import { closeOverlays } from "../static/lib/ui.js";
import { ActivityView } from "../static/views/activity.js";

const agent = { user: "ana", name: "Ana", label: "Editor", kind: "agent", session: "report" };
const change = (seq, path, { id = path, actor = agent, kind = "put", ...rest } = {}) => ({
  seq, kind, time: new Date(Date.UTC(2026, 0, 1, 12, seq)).toISOString(), ...rest,
  entry: { id, path, name: path.split("/").at(-1), actor, rev: seq, kind: kind === "mkdir" ? "folder" : "file" },
});
const activity = (query, path) => urlFor("activity", "d", path, query);
const find = (root, tag, name) => root.all.find((el) => el.localName === tag && el.textContent === name);
const click = (el) => send(el, "click", { button: 0 });
const buttons = (root, name) => root.all.filter((el) => el.localName === "button" && name.test(el.textContent));

async function until(ready) {
  for (let i = 0; i < 30; i++) {
    if (ready()) return;
    await settle();
  }
  assert.ok(ready());
}

function open(t, url, historyPage, { write = false, stat } = {}) {
  const body = page();
  const overlays = document.createElement("div");
  document.getElementById = () => overlays;
  const create = document.createElementNS;
  document.createElementNS = (ns, name) => {
    const el = create(ns, name);
    if (name === "dialog") el.showModal = () => {};
    if (name === "input") el.value = "";
    return el;
  };
  globalThis.addEventListener = globalThis.removeEventListener = () => {};
  globalThis.location = new URL(url, "http://drive.test");
  const past = [];
  globalThis.history = {
    state: {},
    replaceState(state, _, path) { this.state = state; location = new URL(path, location); },
    pushState(state, _, path) { past.push(location); this.replaceState(state, _, path); },
  };
  const calls = [], undos = [], watchers = new Set();
  const store = {
    info: { id: "d", name: "Notes", write }, me: { user: { id: "ana" } },
    onChanges(fn) { watchers.add(fn); return () => watchers.delete(fn); },
    api: {
      stat,
      history(options, signal) { calls.push(options); return historyPage(options, signal); },
      async readRevision(id, rev) { return { bytes: new TextEncoder().encode(`version ${rev}\n`) }; },
      async undo(body) {
        undos.push(body);
        return { done: [{ id: "plan", path: "plan.md", text: "Will be put back." }], seqs: body.seqs ?? [2, 7], review: "review" };
      },
    },
  };
  const View = () => h(ActivityView, { route: useRoute() });
  render(h(StoreProvider, { value: store }, h(View)), body);
  t.after(() => { closeOverlays(); render(null, body); });
  return {
    body, calls, undos, past, overlays,
    feed: (...changes) => watchers.forEach((fn) => fn(changes)),
    detail: () => body.querySelector(".split-detail"),
    grid: () => body.querySelector(".list"),
  };
}

test("a reader can leave one file's filtered activity for the whole session and return to the same change", async (t) => {
  const session = "draft + #1 & / \u202e";
  const first = change(1, "Docs/plan.md", { actor: { ...agent, session }, id: "plan" });
  const other = change(7, "Archive/outside.md", { actor: first.entry.actor });
  const view = open(t, activity({ filter: "plan" }, first.entry.path), ({ id }) => ({ changes: id ? [first] : [other, first] }),
    { stat: async () => first.entry });
  const { body, calls, past, undos } = view;
  const link = () => find(body, "a", "View full session");
  await until(link);
  assert.equal(link().attributes.href, activity({ session }));
  assert.match(body.textContent, /\\u202E/);
  await click(link());
  await until(() => body.textContent.includes("2 saves"));
  assert.equal(past[0].pathname + past[0].search, activity({ item: "group/1", filter: "plan" }, first.entry.path));
  assert.deepEqual(calls.map(({ session, path, id }) => [session, path, id]), [[undefined, undefined, "plan"], [session, undefined, undefined]]);
  assert.match(view.grid().textContent, /outside.md.*plan.md/);
  assert.doesNotMatch(body.textContent, /Only Docs|Working now|Undo/);
  assert.equal(find(body, "a", "All activity").attributes.href, activity({}));
  assert.deepEqual(undos, []);
});

test("a pasted ID opens a session even when none of its saves are in the current activity list", async (t) => {
  const session = "a + b/123";
  const view = open(t, activity({}), (options) => ({
    changes: options.session === session ? [change(2, "result.md", { actor: { ...agent, session } })] : [],
  }));
  await until(() => view.body.textContent.includes("No activity yet"));
  const button = view.body.all.find((el) => el.attributes["aria-label"] === "Find session by ID");
  button.isConnected = true;
  await click(button);
  const form = view.overlays.querySelector("form");
  const field = form.querySelector("input");
  await send(form, "submit");
  assert.match(form.textContent, /Enter a session ID/);
  field.value = session;
  await send(field, "input");
  await send(form, "submit");
  await until(() => view.body.textContent.includes("result.md"));
  assert.equal(location.searchParams.get("session"), session);
  assert.equal(view.calls.at(-1).session, session);
  assert.deepEqual(view.undos, []);
});

test("a filtered session follows empty pages and retries the failed cursor without losing the visible save", async (t) => {
  let failed = false;
  const view = open(t, activity({ session: "report", filter: "plan" }), ({ before }) => {
    if (!before) return { changes: [change(12, "plan.md")], more: true, next: 11 };
    if (before === 11) return { changes: [], more: true, next: 6 };
    if (!failed) { failed = true; throw new Error("Lost connection"); }
    return { changes: [change(2, "other.md"), change(1, "plan.md")] };
  });
  await until(() => find(view.body, "button", "Try again"));
  assert.match(view.body.textContent, /Incomplete/);
  assert.match(view.detail().textContent, /Commit 12/);
  await click(find(view.body, "button", "Try again"));
  await until(() => view.body.textContent.includes("3 saves"));
  assert.deepEqual(view.calls.map(({ session, before }) => [session, before]),
    [["report", undefined], ["report", 11], ["report", 6], ["report", 6]]);
  assert.match(view.body.textContent, /3 saves · 2 files/);
  assert.match(view.grid().textContent, /Commit 12.*Commit 1/);
  assert.doesNotMatch(view.body.textContent, /Incomplete|other.md|Lost connection/);
});

test("Files follows all names of one ID, separates a replacement and opens the complete save before undo", async (t) => {
  const changes = [
    change(9, "Docs/plan.md", { id: "replacement" }),
    change(7, "Docs/notes.md"),
    change(7, "Docs/final.md", { id: "plan", prev_rev: 7 }),
    change(7, "Docs/final.md", { id: "plan", kind: "move", from: "Docs/plan.md", prev_rev: 6 }),
    change(2, "Docs/plan.md", { id: "plan", prev_rev: 1 }),
    change(2, "Docs", { kind: "mkdir" }),
  ];
  const view = open(t, activity({ session: "report", filter: "PLAN", item: "group/7" }), () => ({ changes }), { write: true });
  await until(() => view.body.textContent.includes("3 saves"));
  assert.match(view.body.textContent, /3 saves · 3 files · 1 folder/);
  await click(find(view.body, "button", "Files"));
  assert.equal(location.searchParams.get("view"), "files");
  assert.equal(location.searchParams.get("filter"), "PLAN");
  assert.match(view.grid().textContent, /plan.md.*1 save.*final.md.*Was Docs\/plan.md.*2 saves/);
  assert.doesNotMatch(view.grid().textContent, /notes.md/);
  await until(() => view.detail().textContent.includes("View commit 2"));
  assert.equal(location.searchParams.get("item"), "file/plan");
  assert.deepEqual(buttons(view.detail(), /^Undo/), []);
  assert.doesNotMatch(view.detail().textContent, /notes.md/);
  assert.match(view.detail().textContent, /Docs\/plan.md → Docs\/final.md/);
  assert.equal(find(view.detail(), "a", "See commit 6 in Activity").attributes.href, activity({ item: "group/6" }));
  // The intervening edit at 6 is the baseline for 7, never part of the agent's own diff.
  const diffs = () => view.detail().all.filter((el) => el.matches(".diff"));
  await until(() => diffs().length === 2);
  assert.deepEqual(diffs().map((el) => el.textContent.replace(/\s/g, "")), ["−version6+version7", "−version1+version2"]);
  await send(view.grid(), "keydown", { key: "ArrowUp" });
  assert.equal(location.searchParams.get("item"), "file/replacement");
  await send(view.grid(), "keydown", { key: "ArrowDown" });
  assert.equal(location.searchParams.get("item"), "file/plan");
  await click(find(view.body, "a", "View commit 7"));
  assert.equal(location.searchParams.get("session"), "report");
  assert.equal(location.searchParams.get("item"), "group/7");
  assert.match(view.detail().textContent, /notes.md/);
  assert.equal(view.calls.length, 1);
  assert.deepEqual(view.undos, []);
  await click(buttons(view.detail(), /^Undo/)[0]);
  await until(() => view.undos.length === 2);
  assert.deepEqual(view.undos, [
    { session: "report", seqs: [7], dry_run: true, review: "" },
    { session: "report", dry_run: true, review: "" },
  ]);
  await click(find(view.overlays, "button", "Cancel"));
  assert.equal(view.undos.length, 2);
});

test("only matching live saves join the session, even while history is arriving, and the selection stays put", async (t) => {
  const page = Promise.withResolvers();
  const view = open(t, activity({ session: "report" }), () => page.promise);
  const foreign = change(11, "unrelated.md", { actor: { ...agent, session: "another" } });
  const same = change(8, "shared.md");
  await until(() => view.calls.length > 0);
  view.feed(same, change(9, "agent.md"), foreign);
  page.resolve({ changes: [same, change(3, "first.md")] });
  await until(() => view.body.textContent.includes("3 saves"));
  assert.match(view.detail().textContent, /agent.md/);
  view.feed(foreign, change(12, "new.md", { actor: { ...agent, user: "bob", name: "Bob" } }));
  await settle();
  assert.match(view.body.textContent, /4 saves · 4 files/);
  assert.match(view.body.textContent, /2 people used this session ID/);
  assert.doesNotMatch(view.body.textContent, /unrelated/);
  assert.match(view.detail().textContent, /agent.md/);
});

test("new work on the same file waits above the open comparison", async (t) => {
  const view = open(t, activity({ session: "report", view: "files" }), () => ({ changes: [change(2, "report.md")] }));
  await until(() => view.detail().querySelector(".diff"));
  const original = view.detail().querySelector(".diff");
  view.feed(change(7, "report.md", { prev_rev: 2 }), change(9, "report.md", { prev_rev: 7 }));
  await settle();
  assert.equal(view.detail().querySelector(".diff"), original);
  assert.doesNotMatch(view.detail().textContent, /View commit 9/);
  await click(find(view.detail(), "button", "Show 2 new saves"));
  assert.match(view.detail().textContent, /View commit 9/);
  // Commits 3–6 and 8 touched other files.
  assert.doesNotMatch(view.detail().textContent, /between these saves/);
});

test("leaving a session aborts its scan and a missing commit never offers undo on a different one", async (t) => {
  const page = Promise.withResolvers();
  let signal;
  const view = open(t, activity({ session: "report" }), (options, current) => {
    if (options.session === "report") { signal = current; return page.promise; }
    return { changes: [change(5, "another.md", { actor: { ...agent, session: "other" } })] };
  }, { write: true });
  await until(() => signal);
  navigate(activity({ session: "other", item: "group/1" }));
  await until(() => view.body.textContent.includes("This change is unavailable"));
  assert.equal(signal.aborted, true);
  page.resolve({ changes: [change(1, "previous.md")], more: true, next: 1 });
  await settle();
  assert.match(view.grid().textContent, /another.md/);
  assert.doesNotMatch(view.body.textContent, /previous.md|Undo/);
  assert.equal(view.calls.length, 2);
});

test("a single save with more than 200 entries can be read to the last one", async (t) => {
  const changes = Array.from({ length: 201 }, (_, i) => change(7, `folder-${i}`, { kind: "mkdir" })).reverse();
  const view = open(t, activity({ session: "report" }), () => ({ changes }));
  await until(() => view.body.textContent.includes("201 folders"));
  assert.doesNotMatch(view.detail().textContent, /folder-200/);
  await click(buttons(view.detail(), /^Show more/)[0]);
  assert.match(view.detail().textContent, /folder-200/);
  assert.equal(view.calls.length, 1);
});

test("an empty page with a stuck cursor cannot loop or claim the session is empty", async (t) => {
  const view = open(t, activity({ session: "report" }), () => ({ changes: [], more: true, next: 3 }));
  await until(() => view.body.textContent.includes("Try again"));
  assert.equal(view.calls.length, 2);
  assert.match(view.body.textContent, /Incomplete/);
  assert.doesNotMatch(view.body.textContent, /0 saves|No saves/);
});
