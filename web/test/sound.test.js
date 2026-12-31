import { test } from "node:test";
import assert from "node:assert/strict";
import { clock } from "../static/views/sound.js";

test("a time in a sound reads like a clock", () => {
  assert.deepEqual([0, 9.9, 65, 599, 3729].map(clock), ["0:00", "0:09", "1:05", "9:59", "1:02:09"]);
});
