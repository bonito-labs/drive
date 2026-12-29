import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync, readdirSync } from "node:fs";

test("the page asks for every module at once", () => {
  const root = new URL("../static/", import.meta.url);
  const modules = readdirSync(root, { recursive: true }).filter((name) => name.endsWith(".js") && name !== "app.js").map((name) => name.replaceAll("\\", "/"));
  const asked = [...readFileSync(new URL("index.html", root), "utf8").matchAll(/rel="modulepreload" href="\/assets\/([^"]+)"/g)].map((match) => match[1]);
  // One that nothing imports would be loaded for nothing.
  const used = new Set(["app.js"]);
  for (const name of used) {
    for (const [, path] of readFileSync(new URL(name, root), "utf8").matchAll(/from\s*"(\.[^"]+)"/g)) used.add(new URL(path, `file:///${name}`).pathname.slice(1));
  }
  used.delete("app.js");
  assert.deepEqual(asked.sort(), [...used].sort());
  assert.ok(modules.length >= used.size);
});
