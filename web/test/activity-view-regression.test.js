import { test } from "node:test";
import assert from "node:assert/strict";
import { groupChanges } from "../static/views/activity.js";

const save = (seq, message) => ({
  seq, message, kind: "put", time: new Date(2026, 0, 1, 12, seq).toISOString(),
  entry: { id: "report", path: "report.md", actor: { user: "ana" } },
});

test("a repeated message can become the activity title again", () => {
  const [group] = groupChanges([save(3, "Draft"), save(2, "Review"), save(1, "Draft")]);
  assert.deepEqual(group.messages, ["Review", "Draft"]);
  assert.deepEqual(group.changes.map(({ seq }) => seq), [1, 2, 3]);
});

test("a save without a message keeps the last note and earlier distinct notes", () => {
  const [group] = groupChanges([save(4), save(3, "Review"), save(2, "Review"), save(1, "Draft")]);
  assert.deepEqual(group.messages, ["Draft", "Review"]);
});
