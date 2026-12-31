import { test } from "node:test";
import assert from "node:assert/strict";
import { page, send } from "./dom.js";
import { h, options, render } from "../static/lib/html.js";
import { StorageSettings } from "../static/views/storage.js";

test("shared storage waits while hidden and ignores replies from before hiding or saving a limit", async (t) => {
  const body = page();
  const overlays = document.createElement("div");
  document.getElementById = () => overlays;
  const events = new EventTarget();
  document.addEventListener = events.addEventListener.bind(events);
  document.removeEventListener = events.removeEventListener.bind(events);
  const show = (state) => {
    document.visibilityState = state;
    events.dispatchEvent(new Event("visibilitychange"));
  };
  const frame = options.requestAnimationFrame;
  options.requestAnimationFrame = queueMicrotask;
  t.after(() => { options.requestAnimationFrame = frame; });
  t.mock.timers.enable({ apis: ["setTimeout", "setInterval"] });
  const advance = async (ms) => {
    t.mock.timers.tick(ms);
    await new Promise(setImmediate);
  };
  const shared = (most, problem) => Response.json({ shared: { name: "Studio", space: { most, kept: 0 }, problem } });
  const beforeHide = Promise.withResolvers(), beforeSave = Promise.withResolvers();
  const replies = [shared(10e9), beforeHide.promise, new Response(null, { status: 500 }), shared(10e9, "offline"), beforeSave.promise];
  let reads = 0;
  t.mock.method(globalThis, "fetch", async (url, init) => {
    if (url === "/v1/storage/limit") return shared(JSON.parse(init.body).bytes);
    return replies[reads++];
  });

  show("visible");
  render(h(StorageSettings), body);
  t.after(() => render(null, body));
  await advance(0);
  assert.equal(reads, 1);
  await advance(6000);
  show("hidden");
  await advance(60_000);
  assert.equal(reads, 2);
  show("visible");
  assert.equal(reads, 3);
  await advance(4999);
  assert.equal(reads, 3);
  await advance(1);
  assert.match(body.textContent, /Offline/);
  beforeHide.resolve(shared(10e9));
  await advance(0);
  assert.match(body.textContent, /Offline/);

  await advance(5000);
  const select = body.querySelector("select");
  select.value = "25000000000";
  const saving = send(select, "change");
  await advance(60);
  await saving;
  assert.match(overlays.textContent, /Limit saved/);
  beforeSave.resolve(shared(10e9, "offline"));
  await advance(0);
  assert.equal(Number(select.value), 25e9);
  assert.match(body.textContent, /Up to date/);

  render(null, body);
  show("hidden");
  show("visible");
  await advance(5000);
  assert.equal(reads, 5);
});
