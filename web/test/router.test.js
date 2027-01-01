import { test } from "node:test";
import assert from "node:assert/strict";

test("Settings remains available via Forward after Back and reload", async (t) => {
  const storage = new Map();
  const past = [];
  let popstate;
  const globals = {
    sessionStorage: {
      getItem: (key) => storage.get(key) ?? null,
      setItem: (key, value) => storage.set(key, value),
    },
    addEventListener(type, listener) { if (type === "popstate") popstate = listener; },
    history: {
      state: null,
      replaceState(state) { this.state = state; },
      pushState(state) { past.push(this.state); this.state = state; },
      back() { this.state = past.pop(); popstate(); },
    },
  };
  for (const [key, value] of Object.entries(globals)) {
    const original = Object.getOwnPropertyDescriptor(globalThis, key);
    Object.defineProperty(globalThis, key, { configurable: true, value });
    t.after(() => {
      if (original) Object.defineProperty(globalThis, key, original);
      else delete globalThis[key];
    });
  }

  const router = await import("../static/lib/router.js");
  router.openSettings();
  router.openSettings("profile");
  history.back();
  assert.equal(history.state.settings, undefined);
  const reloaded = await import("../static/lib/router.js?reload");
  assert.deepEqual(reloaded.place(), { at: 0, back: false, forward: true });
});
