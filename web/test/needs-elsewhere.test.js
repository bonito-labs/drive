import { page } from "./dom.js";
import { test } from "node:test";
import assert from "node:assert/strict";
import { h, options, render } from "../static/lib/html.js";
import { useNeedsElsewhere } from "../static/views/needs.js";

test("only poll for waiting counts while the sidebar lists another drive", async (t) => {
  const body = page();
  document.visibilityState = "visible";
  const events = new EventTarget();
  globalThis.addEventListener = events.addEventListener.bind(events);
  globalThis.removeEventListener = events.removeEventListener.bind(events);
  options.requestAnimationFrame = queueMicrotask;
  t.mock.timers.enable({ apis: ["setTimeout", "setInterval"] });
  t.after(() => {
    render(null, body);
    delete options.requestAnimationFrame;
    delete globalThis.addEventListener;
    delete globalThis.removeEventListener;
  });

  const here = { id: "here" }, other = { id: "other", write: true, seq: 1 };
  let drives, polls;
  t.mock.method(globalThis, "fetch", async (url) => {
    if (url === "/v1/drives") {
      polls++;
      return Response.json({ drives });
    }
    if (url === "/v1/drives/other/holds") return Response.json({ holds: [{}] });
    if (url === "/v1/drives/other/drafts") return Response.json({ drafts: [] });
    return Response.json({ entries: [] });
  });

  const View = ({ drives }) => useNeedsElsewhere(drives, here.id, "me").get(other.id);
  const check = async (list, expected) => {
    drives = list;
    polls = 0;
    render(h(View, { drives }), body);
    await new Promise(setImmediate);
    t.mock.timers.tick(500);
    await new Promise(setImmediate);
    assert.equal(polls, expected, "initial check");
    events.dispatchEvent(new Event("focus"));
    await new Promise(setImmediate);
    assert.equal(polls, 2 * expected, "focus");
    t.mock.timers.tick(60_000);
    await new Promise(setImmediate);
    assert.equal(polls, 3 * expected, "minute timer");
  };

  await check([here], 0);
  await check([here, other], 1);
  assert.equal(body.textContent, "1");
  await check([here], 0);
  await check([here, other], 1);
  await check([here, other, ...Array.from({ length: 5 }, (_, i) => ({ id: String(i) }))], 0);
  await check([here, other], 1);
});
