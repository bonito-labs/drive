import assert from "node:assert/strict";
import test from "node:test";
import { page, send, settle } from "./dom.js";
import { h, render } from "../static/lib/html.js";
import { Pinned } from "../static/lib/places.js";
import { StoreProvider } from "../static/lib/store.js";

async function retryPin(moveFocus) {
  const body = page();
  globalThis.addEventListener = globalThis.removeEventListener = () => {};
  Object.defineProperty(globalThis, "localStorage", { configurable: true, value: { getItem: () => '["p"]' } });
  let recover;
  const store = {
    info: { id: "d", name: "Drive" }, me: { user: { id: "u" } }, onChanges: () => () => {},
    api: { async statID(id) {
      if (!recover) throw new Error("offline");
      await recover.promise;
      return { id, kind: "folder", name: "Docs", path: "Docs" };
    } },
  };
  render(h(StoreProvider, { value: store }, h(Pinned, { path: "" })), body);
  try {
    await settle();
    assert.match(body.textContent, /Unavailable folder/);
    assert.ok(body.querySelector(".pin-menu"));
    recover = Promise.withResolvers();
    const retry = body.querySelector(".place");
    retry.focus();
    await send(retry, "click");
    const menu = body.querySelector(".pin-menu");
    if (moveFocus) menu.focus();
    recover.resolve();
    await settle();
    assert.match(body.textContent, /Docs/);
    assert.equal(body.querySelector(".place").localName, "a");
    assert.ok(document.activeElement === (moveFocus ? menu : body.querySelector(".place")));
  } finally {
    render(null, body);
  }
}

test("retrying an unavailable pin transfers focus to the recovered folder link", () => retryPin(false));
test("retrying a pin preserves focus moved to its menu button while loading", () => retryPin(true));
