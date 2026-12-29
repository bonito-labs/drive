import { test } from "node:test";
import assert from "node:assert/strict";
import { bytes, clearDrafts, draftPrefix, drafts, open, removeDraft, useStorage, writeDraft } from "../static/lib/draft.js";

const encoder = new TextEncoder();
const BOM = [0xef, 0xbb, 0xbf];

/** A small seeded generator, so that a failure can be run again. */
function random(seed) {
  return (n) => {
    seed = (seed * 48271) % 2147483647;
    return seed % n;
  };
}

const WORDS = ["", "a", "a", "b", "# title", "  indented", "\ttab", "é   😀", "trailing  "];
const ENDS = ["\n", "\r\n", "\r"];

function file(pick) {
  const mixed = pick(2) === 0;
  const only = ENDS[pick(3)];
  const lines = Array.from({ length: pick(9) }, () => WORDS[pick(WORDS.length)]);
  const ends = lines.map(() => (mixed ? ENDS[pick(3)] : only));
  // Sometimes no newline at the end.
  if (lines.length && pick(3) === 0) ends[ends.length - 1] = "";
  return { lines, ends, bom: pick(4) === 0 };
}

const encode = ({ lines, ends, bom }) => new Uint8Array([...(bom ? BOM : []), ...encoder.encode(lines.map((line, i) => line + ends[i]).join(""))]);

test("open then bytes gives the same bytes", () => {
  const pick = random(7);
  for (let n = 0; n < 5000; n++) {
    const source = encode(file(pick));
    const { text, shape } = open(source);
    assert.ok(!text.includes("\r"));
    assert.deepEqual(bytes(text, shape), source, JSON.stringify(new TextDecoder().decode(source)));
  }
});

test("an edit of one line changes only that line", () => {
  const pick = random(11);
  for (let n = 0; n < 5000; n++) {
    const source = encode(file(pick));
    const { text, shape } = open(source);
    const lines = text.split("\n");
    const at = pick(lines.length);
    const edited = lines.with(at, `${lines[at]}!`);
    // The same bytes, with "!" put before the ending of that line.
    const parts = new TextDecoder("utf-8", { ignoreBOM: true }).decode(source).split(/(\r\n|\r|\n)/);
    parts[at * 2] += "!";
    assert.deepEqual(bytes(edited.join("\n"), shape), encoder.encode(parts.join("")), JSON.stringify([parts, at]));
  }
});

test("new lines get the ending most lines have, and unchanged ones keep theirs", () => {
  const { text, shape } = open(encoder.encode("one\r\ntwo\nthree\r\nfour\r\n"));
  assert.equal(text, "one\ntwo\nthree\nfour\n");
  const out = new TextDecoder().decode(bytes("zero\none\ntwo\nthree\nfour\nfive\n", shape));
  assert.equal(out, "zero\r\none\r\ntwo\nthree\r\nfour\r\nfive\r\n");
  assert.equal(new TextDecoder().decode(bytes("one\nthree\nfour\n", shape)), "one\r\nthree\r\nfour\r\n");
});

test("a last line without a newline stays without one", () => {
  const { text, shape } = open(encoder.encode("a\r\nb"));
  assert.deepEqual(bytes(`${text}\nc`, shape), encoder.encode("a\r\nb\r\nc"));
});

test("what is not UTF-8 text is not editable", () => {
  for (const source of [[0xff, 0xfe, 97, 0], [0xfe, 0xff, 0, 97], [97, 0, 98], [0xc3, 0x28]]) {
    assert.equal(open(new Uint8Array(source)), null);
  }
  assert.equal(open(new Uint8Array()).text, "");
});

function memoryStorage() {
  const held = new Map();
  return {
    full: false,
    get length() { return held.size; },
    key: (i) => [...held.keys()][i] ?? null,
    getItem: (key) => held.get(key) ?? null,
    setItem(key, value) {
      if (this.full) throw new Error("QuotaExceededError");
      held.set(key, String(value));
    },
    removeItem: (key) => held.delete(key),
  };
}

const draft = (text, time) => ({ base: 1, text, shape: { bom: false, eol: "\n" }, time });
const prefix = draftPrefix("usr_1", "drv_1", "ent_1");
const texts = () => drafts(prefix).map((one) => one.text);

test("every editor writes its own slot and the newest comes first", () => {
  useStorage(memoryStorage());
  writeDraft(`${prefix}b`, draft("newer", 2));
  writeDraft(`${prefix}a`, draft("older", 1));
  writeDraft(draftPrefix("usr_2", "drv_1", "ent_1") + "c", draft("someone else", 3));
  assert.deepEqual(texts(), ["newer", "older"]);
  removeDraft(`${prefix}b`);
  assert.deepEqual(texts(), ["older"]);
});

test("a full store keeps the newest typing in the page", () => {
  const storage = memoryStorage();
  useStorage(storage);
  assert.equal(writeDraft(`${prefix}a`, draft("stored", 1)), true);
  storage.full = true;
  assert.equal(writeDraft(`${prefix}a`, draft("typed on", 2)), false);
  assert.deepEqual(texts(), ["typed on"]);
  storage.full = false;
  assert.equal(writeDraft(`${prefix}a`, draft("stored again", 3)), true);
  assert.deepEqual(texts(), ["stored again"]);
});

test("a storage that cannot be reached loses nothing", () => {
  useStorage(undefined);
  assert.equal(writeDraft(`${prefix}a`, draft("here", 1)), false);
  assert.deepEqual(texts(), ["here"]);
  removeDraft(`${prefix}a`);
  assert.deepEqual(texts(), []);
});

test("signing out asks, and removes nothing when refused or when it fails", async () => {
  useStorage(memoryStorage());
  writeDraft(`${prefix}a`, draft("mine", 1));
  let signedOut = 0;
  assert.equal(await clearDrafts(async () => signedOut++, async () => null), false);
  assert.equal(signedOut, 0);
  await assert.rejects(clearDrafts(async () => { throw new Error("offline"); }, async () => true));
  assert.deepEqual(texts(), ["mine"]);
  const openedBefore = Date.now() - 1000;
  assert.equal(await clearDrafts(async () => signedOut++, async () => true), true);
  assert.deepEqual(texts(), []);
  // An editor left open in another tab does not bring them back.
  writeDraft(`${prefix}a`, draft("mine", 1), openedBefore);
  assert.deepEqual(texts(), []);
});
