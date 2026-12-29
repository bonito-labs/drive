import { test } from "node:test";
import assert from "node:assert/strict";
import { createHash, randomBytes } from "node:crypto";
import { contentID, sha256Hex, sha256HexSync } from "../static/lib/sha256.js";

const reference = (bytes) => createHash("sha256").update(bytes).digest("hex");

test("matches node:crypto around block borders", async () => {
  const lengths = [...Array(260).keys(), 511, 512, 513, 4095, 4096, 65535, 65536, 1 << 20];
  for (const length of lengths) {
    const bytes = new Uint8Array(randomBytes(length));
    assert.equal(sha256HexSync(bytes), reference(bytes), `length ${length}`);
    assert.equal(await sha256Hex(bytes), reference(bytes), `length ${length}`);
  }
});

test("hashes a view into a larger buffer", () => {
  const all = new Uint8Array(randomBytes(500));
  for (const at of [1, 3, 7]) assert.equal(sha256HexSync(all.subarray(at, at + 200)), reference(all.subarray(at, at + 200)));
});

test("works without crypto.subtle", async () => {
  const own = Object.getOwnPropertyDescriptor(globalThis, "crypto");
  Object.defineProperty(globalThis, "crypto", { value: {}, configurable: true });
  try {
    assert.equal(await sha256Hex(new TextEncoder().encode("abc")),
      "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad");
  } finally {
    Object.defineProperty(globalThis, "crypto", own);
  }
});

test("content ids match the server", async () => {
  const a = "ca978112ca1bbdcafac231b39a23dc4da786eff8147c4e72b9807785afee48bb";
  const b = "3e23e8160039594a33894f6564e1b1348bbd7a0088d42c4acb73eeaed59c009d";
  const vectors = [
    [0, [], "ea26a064f695d7e5f9ec4e22d0b82181af9fbb5a608672b02680fafafe62ca1e"],
    [1, [a], a],
    [4194305, [a, b], "4b8b370e3ac23fb4a9c8e2cf43fea638c66058c7be206f0fa1e9c0be44dc46f6"],
    [4294967301, [a, b], "47944d4ebae61f8448ba9f1fd2fd3200e22a4f4068f71c5fedadc8bc916d6aad"],
    [2 ** 53, [a, b], "e2470ab188de14cf705139f834f63ca2df1e2ef5c19ac8803a3f2041d4ba94b9"],
  ];
  for (const [size, blocks, id] of vectors) assert.equal(await contentID(size, blocks), id, `size ${size}`);
});

test("pure JavaScript is fast enough", () => {
  const block = new Uint8Array(4 << 20);
  sha256HexSync(block);
  let best = Infinity;
  for (let i = 0; i < 3; i++) {
    const start = performance.now();
    sha256HexSync(block);
    best = Math.min(best, performance.now() - start);
  }
  const speed = 4194.304 / best;
  assert.ok(speed >= 4, `${speed.toFixed(0)} MB/s`);
});
