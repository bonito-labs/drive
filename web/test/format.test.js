import { test } from "node:test";
import assert from "node:assert/strict";
import { globForSearch, plural, size, unseenParts, visibleName, when, whenClock, whenExact, whenShort } from "../static/lib/format.js";

test("sizes", () => {
  const cases = [[0, "0 bytes"], [1, "1 byte"], [812, "812 bytes"], [4200, "4.2 KB"], [4000, "4 KB"], [999_949, "1 MB"],
    [1_300_000_000, "1.3 GB"], [250_400, "250 KB"], [NaN, ""]];
  for (const [bytes, want] of cases) assert.equal(size(bytes), want, String(bytes));
});

test("times", () => {
  const now = new Date(2026, 11, 25, 15, 0);
  const at = (...parts) => when(new Date(...parts), now, "en-GB");
  assert.equal(at(2026, 11, 25, 14, 59, 30), "now");
  assert.equal(at(2027, 0, 1), "now");
  assert.equal(at(2026, 11, 25, 14, 56), "4 min ago");
  assert.equal(at(2026, 11, 25, 13, 0), "2 hours ago");
  assert.equal(at(2026, 11, 25, 14, 0), "1 hour ago");
  assert.equal(whenShort(new Date(2026, 11, 25, 13, 0), now, "en-GB"), "2 hr ago");
  assert.equal(whenShort(new Date(2026, 11, 25, 14, 0), now, "en-GB"), "1 hr ago");
  assert.equal(at(2026, 11, 24, 14, 5), "Yesterday, 14:05");
  assert.equal(at(2026, 11, 21, 14, 5), "Mon, 14:05");
  assert.equal(at(2026, 11, 3), "3 Dec");
  assert.equal(at(2025, 11, 3), "3 Dec 2025");
  assert.equal(when("nonsense", now), "");
  assert.equal(whenClock("nonsense", now), "");
  assert.match(whenExact(now, "en-GB"), /25 December 2026.*15:00:00/);
  assert.equal(whenClock(new Date(2026, 11, 25, 9, 5, 7), now, "en-GB"), "9:05:07");
  assert.equal(whenClock(new Date(2026, 11, 24, 9, 5, 7), now, "en-GB"), "24 Dec, 9:05:07");
  assert.equal(plural(1, "file"), "1 file");
  assert.equal(plural(1200, "entry", "entries"), "1,200 entries");
});

test("hidden characters are spelled out", () => {
  assert.equal(visibleName("invoice\u202Efdp.exe"), "invoice\\u202Efdp.exe");
  assert.equal(visibleName("a\u200Bb\u0000\n\u{e0041}"), "a\\u200Bb\\u0000\\u000A\\u{E0041}");
  assert.equal(visibleName("a\u200Db"), "a\\u200Db");
  for (const name of ["plain é.txt", "👨\u200D👩\u200D👧 ❤\uFE0F 1\uFE0F\u20E3 👍🏽.png", "Shot at 9.00\u202FPM.png"]) assert.equal(visibleName(name), name);
});

test("search globs", () => {
  assert.equal(globForSearch("a*"), "*[aA][*]*");
  assert.equal(globForSearch(""), "*");
  assert.equal(globForSearch("[1]"), "*[[]1]*");
  assert.equal(globForSearch("s"), "*[sSſ]*");
  assert.equal(globForSearch("ſ"), "*[ſSs]*");
  assert.equal(globForSearch("ß"), "*[ßẞ]*");
  assert.equal(globForSearch("ẞ"), "*[ẞß]*");
});

test("a text is split at what cannot be seen in it", () => {
  assert.deepEqual(unseenParts("a\u200bb\tc\r"), ["a", { unseen: ["U+200B"] }, "b\tc\r"]);
  assert.deepEqual(unseenParts("👩‍💻 ok"), ["👩‍💻 ok"]);
  assert.deepEqual(unseenParts("\u{e0041}"), [{ unseen: ["U+E0041"] }]);
  assert.deepEqual(unseenParts("a\u200b\u200cb"), ["a", { unseen: ["U+200B", "U+200C"] }, "b"]);
  assert.deepEqual(unseenParts(""), []);
});
