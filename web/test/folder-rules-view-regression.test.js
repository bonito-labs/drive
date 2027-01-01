import { page, settle, waitForView } from "./dom.js";
import { test } from "node:test";
import assert from "node:assert/strict";
import { h, render } from "../static/lib/html.js";
import { FolderRules } from "../static/views/folder-rules.js";

test("switching drives clears the previous folder rules before the next response", async (t) => {
  const root = page();
  t.after(() => render(null, root));
  const next = Promise.withResolvers();
  t.mock.method(globalThis, "fetch", async (url) => {
    if (url === "/v1/drives/first/rules") {
      return Response.json({ rules: [{ id: "read-only", where: ["private/"], effect: "refuse" }] });
    }
    return next.promise;
  });
  const show = (id) => render(h(FolderRules, { info: { id, name: id, write: true } }), root);
  show("first");
  await waitForView(() => root.textContent.includes("private/"));

  show("second");
  assert.match(root.textContent, /second/);
  assert.doesNotMatch(root.textContent, /private\//);
  next.resolve(Response.json({ rules: [{ id: "free", where: ["public/"], effect: "allow" }] }));
  await waitForView(() => root.textContent.includes("public/"));
});

test("refreshing the same drive keeps its rules visible until the update arrives", async (t) => {
  const root = page();
  t.after(() => render(null, root));
  const next = Promise.withResolvers();
  const rules = (who) => Response.json({
    rules: [], always: [{ id: "steering", effect: "hold", who }],
  });
  t.mock.method(globalThis, "fetch", async () => next.promise)
    .mock.mockImplementationOnce(async () => rules(["sandbox"]));
  const show = () => render(h(FolderRules, { info: { id: "team", name: "Team", write: true } }), root);
  show();
  await waitForView(() => root.textContent.includes("sandboxes need approval"));
  show();
  await settle();
  assert.match(root.textContent, /sandboxes need approval/);
  next.resolve(rules(["agent", "sandbox"]));
  await waitForView(() => root.textContent.includes("agents and sandboxes need approval"));
});
