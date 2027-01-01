import { test } from "node:test";
import assert from "node:assert/strict";
import { looksNumeric, parseCSV } from "../static/lib/csv.js";

test("quotes, line endings and a byte order mark", () => {
  const got = parseCSV('\uFEFFa,b\r\n"1,5","say ""hi""\r\nbye"\r\n,\n""\n');
  assert.deepEqual(got.rows, [["a", "b"], ["1,5", 'say "hi"\r\nbye'], ["", ""], [""]]);
  assert.equal(got.delimiter, ",");
  assert.equal(got.truncated, false);
  assert.deepEqual(parseCSV("a,").rows, [["a", ""]]);
});

test("finds the delimiter", () => {
  assert.equal(parseCSV("a;b;c\n1,5;2;3\n").delimiter, ";");
  assert.equal(parseCSV("a\tb\nx, y, z\t2\n").delimiter, "\t");
  assert.equal(parseCSV("a|b\n1|2\n").delimiter, "|");
  assert.equal(parseCSV("one column\nstill one\n").delimiter, ",");
});

test("consistent punctuation inside quoted fields does not win delimiter detection", () => {
  const got = parseCSV('"a,b,c";1\n"d,e,f";2\n');
  assert.equal(got.delimiter, ";");
  assert.deepEqual(got.rows, [["a,b,c", "1"], ["d,e,f", "2"]]);
  assert.deepEqual(parseCSV('a;"x,y,z"\nb;"r,s,t"\n').rows, [["a", "x,y,z"], ["b", "r,s,t"]]);
  const long = "d".repeat(65536);
  assert.deepEqual(parseCSV('a;b,c,"' + long + '"\n').rows, [["a;b", "c", long]]);
});

test("incidental quotes do not outweigh a wider or more consistent table", () => {
  const got = parseCSV('id,name,note;tag\n1,Ada,ok;"new"\n2,Bo,ok;old\n');
  assert.equal(got.delimiter, ",");
  assert.deepEqual(got.rows[1], ["1", "Ada", 'ok;"new"']);

  const rows = Array.from({ length: 19 }, (_, i) => i + ',ok;"x,y"');
  assert.equal(parseCSV(["id,note,tag", ...rows].join("\n")).delimiter, ",");
});

test("a stray quote does not take the rest of the file", () => {
  assert.deepEqual(parseCSV('a,"b\nc,d\ne,"f",g\n').rows, [["a", '"b'], ["c", "d"], ["e", "f", "g"]]);
  assert.deepEqual(parseCSV('"a\nb,c').rows, [['"a'], ["b", "c"]]);
  assert.deepEqual(parseCSV('"a"b,c\n', { delimiter: "," }).rows, [['"a"b', "c"]]);
});

test("stops at maxRows", () => {
  assert.deepEqual(parseCSV("1\n2\n3\n", { maxRows: 2 }), { rows: [["1"], ["2"]], delimiter: ",", truncated: true });
  assert.equal(parseCSV("1\n2\n", { maxRows: 2 }).truncated, false);
});

test("hostile quoting finishes quickly", () => {
  const start = performance.now();
  for (const text of ['"'.repeat(200000), '"a\n'.repeat(100000), '"a\n' + '""x\n'.repeat(100000) + 'z"y']) {
    parseCSV(text, { delimiter: "," });
  }
  assert.ok(performance.now() - start < 15000);
});

test("random fields survive a round trip", () => {
  let seed = 3;
  const random = (n) => (seed = (seed * 48271) % 2147483647) % n;
  const alphabet = ["a", "b", " ", ",", ";", '"', "\n", "\r\n", "é"];
  const quote = (f) => `"${f.replaceAll('"', '""')}"`;
  for (let round = 0; round < 1000; round++) {
    const rows = Array.from({ length: 1 + random(5) }, () =>
      Array.from({ length: 1 + random(4) }, () => Array.from({ length: random(6) }, () => alphabet[random(alphabet.length)]).join("")));
    const text = rows.map((r) => r.map(quote).join(",")).join("\r\n") + "\r\n";
    assert.deepEqual(parseCSV(text, { delimiter: "," }).rows, rows, JSON.stringify(text));
    const noise = Array.from({ length: random(40) }, () => alphabet[random(alphabet.length)]).join("");
    for (const row of parseCSV(noise).rows) for (const field of row) assert.ok(noise.includes(field.replaceAll('"', "")) || field.includes('"'));
  }
});

test("knows numeric columns", () => {
  assert.ok(looksNumeric(["1", "-2.5", "", "1,234,567", "$4.00", "12%", "1e9", "(3)"]));
  for (const column of [["1", "x"], ["", " "], ["2026-12-25"], ["1.2.3.4"], ["+"]]) assert.ok(!looksNumeric(column), String(column));
});
