import { test } from "node:test";
import assert from "node:assert/strict";
import { markdown } from "../static/lib/markdown.js";

const all = (node, match, found = []) => {
  if (Array.isArray(node)) node.forEach((n) => all(n, match, found));
  else if (node && typeof node === "object") {
    if (match(node)) found.push(node);
    all(node.props.children, match, found);
  }
  return found;
};

test("a table's scrolling wrapper can be reached by keyboard and has a name", () => {
  const [wrapper] = all(markdown("| a |\n| - |\n| b |\n"), (n) => n.props.class === "md-table");
  assert.deepEqual([wrapper.props.tabindex, wrapper.props.role, wrapper.props["aria-label"]], ["0", "group", "Table"]);
});
