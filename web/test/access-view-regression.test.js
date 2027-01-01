import { page, send, settle } from "./dom.js";
import { test } from "node:test";
import assert from "node:assert/strict";
import { h, render } from "../static/lib/html.js";
import { StoreProvider } from "../static/lib/store.js";
import { account } from "../static/lib/api.js";
import { AccessView } from "../static/views/access.js";

test("Show all makes newly visible rosters reachable by Tab immediately", async (t) => {
  const root = page();
  t.after(() => render(null, root));
  // Add the roster selectors missing from the test DOM.
  const create = document.createElementNS;
  document.createElementNS = (...args) => {
    const el = create(...args);
    el.querySelectorAll = (selector) => el.all.filter((node) => node.matches(selector));
    const matches = el.matches.bind(el);
    el.matches = (selector) => {
      if (selector === ".row-action button") return el.localName === "button" && !!el.closest(".row-action");
      if (selector === 'button[tabindex="0"]') return el.localName === "button" && el.tabIndex === 0;
      return matches(selector);
    };
    return el;
  };
  t.mock.method(account, "tokens", async () => [
    { id: "agent", label: "Agent", kind: "agent", grants: [{ drive: "other" }] },
  ]);
  t.mock.method(account, "drives", async () => []);
  t.mock.method(globalThis, "fetch", async () => Response.json({ rules: [] }));
  const store = { info: { id: "team", name: "Team" }, me: { token: { id: "mine" } } };
  render(h(StoreProvider, { value: store }, h(AccessView, { scoped: true })), root);
  for (let i = 0; i < 50 && !root.querySelector(".connection-scope"); i++) await settle();
  assert.equal(root.querySelector(".tokens"), null);
  const toggle = () => send(root.querySelector(".connection-scope").querySelector("button"), "click");
  await toggle();
  assert.equal(root.querySelector(".tokens").querySelector(".row-action button").tabIndex, 0);
  await toggle();
  assert.equal(root.querySelector(".tokens"), null);
  await toggle();
  assert.equal(root.querySelector(".tokens").querySelector(".row-action button").tabIndex, 0);
});
