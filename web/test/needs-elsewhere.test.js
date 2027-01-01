import { test } from "node:test";
import assert from "node:assert/strict";
import { page, settle, waitForView } from "./dom.js";
import { h, render } from "../static/lib/html.js";
import { account } from "../static/lib/api.js";
import { useNeedsElsewhere } from "../static/views/needs.js";

test("sign-out stops other-drive reads before revocation and a refusal resumes them", async (t) => {
  const body = page();
  document.visibilityState = "visible";
  const events = new EventTarget();
  let subscriptions = 0;
  globalThis.addEventListener = (type, fn) => {
    events.addEventListener(type, fn);
    if (type === "focus") subscriptions++;
  };
  globalThis.removeEventListener = events.removeEventListener.bind(events);
  const drives = [{ id: "here", write: true }, { id: "other", write: true }];
  const pending = [];
  const revoked = [];
  globalThis.fetch = async (path, { method, signal }) => {
    if (method === "DELETE") {
      revoked.push([path, pending.every((read) => read.signal.aborted)]);
      return new Response("{}", { status: path === "/v1/session" ? 503 : 200 });
    }
    if (path === "/v1/drives") return Response.json({ drives });
    pending.push({ path, signal });
    return new Promise((_, reject) => signal.addEventListener("abort", () => reject(signal.reason), { once: true }));
  };
  function Sidebar() {
    useNeedsElsewhere(drives, "here", "owner");
    return null;
  }
  const focus = async () => {
    events.dispatchEvent(new Event("focus"));
    await settle();
  };

  render(h(Sidebar), body);
  t.after(() => render(null, body));
  await waitForView(() => subscriptions === 1);
  await focus();
  const paths = ["/v1/drives/other/holds", "/v1/drives/other/drafts"];
  assert.deepEqual(pending.map((read) => read.path), paths);

  await account.revokeToken("another");
  await assert.rejects(account.signOut(), { status: 503 });
  await waitForView(() => subscriptions === 2);
  await focus();
  assert.deepEqual(pending.map((read) => read.path), [...paths, ...paths]);
  await account.revokeToken("this-browser", true);
  await focus();
  assert.equal(pending.length, 4);
  assert.deepEqual(revoked, [["/v1/tokens/another", false], ["/v1/session", true], ["/v1/tokens/this-browser", true]]);
});
