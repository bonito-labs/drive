import { test } from "node:test";
import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { BLOCK_SIZE, openDrive } from "../static/lib/api.js";

const hash = (bytes) => createHash("sha256").update(bytes).digest("hex");
const a = new Uint8Array(BLOCK_SIZE).fill(1);
const b = new Uint8Array(BLOCK_SIZE).fill(2);
const tail = Uint8Array.of(3);
const [ha, hb, end] = [a, b, tail].map(hash);

function serve(t, blocks = new Map([[ha, a], [hb, b], [end, tail]])) {
  const gets = [];
  t.mock.method(globalThis, "fetch", async (url, { method }) => {
    const key = url.split("/").at(-1);
    gets.push(`${method} ${url}`);
    return new Response(blocks.get(key));
  });
  return (expected) => assert.deepEqual(gets, expected.map((key) => `GET /v1/drives/d/blocks/${key}`));
}

test("readContent reuses verified blocks only within one read and keeps a one-byte tail", async (t) => {
  const expectGets = serve(t);
  const drive = openDrive("d");
  const blocks = [ha, hb, ha, ha, hb, end];
  const size = 5 * BLOCK_SIZE + 1;
  const { bytes, truncated } = await drive.readContent({ size, blocks });
  assert.equal(truncated, false);
  assert.equal(bytes.length, size);
  assert.deepEqual(blocks.map((_, i) => hash(bytes.subarray(i * BLOCK_SIZE, (i + 1) * BLOCK_SIZE))), blocks);
  expectGets([ha, hb, end]);
  const again = await drive.readContent({ size, blocks }, { maxBytes: 1 });
  assert.deepEqual(again, { bytes: a.slice(0, 1), truncated: true });
  expectGets([ha, hb, end, ha]);
});

test("a preview ending inside a repeated full block only requests its first copy", async (t) => {
  const expectGets = serve(t);
  const drive = openDrive("d");
  const content = { size: 3 * BLOCK_SIZE, blocks: [ha, ha, hb] };
  assert.deepEqual(await drive.readContent(content, { maxBytes: 0 }), { bytes: new Uint8Array(), truncated: true });
  expectGets([]);
  const { bytes, truncated } = await drive.readContent(content, { maxBytes: BLOCK_SIZE + 3 });
  assert.equal(truncated, true);
  assert.equal(bytes.length, BLOCK_SIZE + 3);
  assert.deepEqual(bytes.subarray(BLOCK_SIZE), a.slice(0, 3));
  expectGets([ha]);
});

test("a full block cannot stand in for a shorter final block with the same hash", async (t) => {
  const expectGets = serve(t);
  await assert.rejects(openDrive("d").readContent({ size: BLOCK_SIZE + 1, blocks: [ha, ha] }), /damaged/);
  expectGets([ha]);
});

test("a preview checks both length and the entire hash of a new block after a repeat", async (t) => {
  const corrupt = b.slice();
  corrupt[BLOCK_SIZE - 1] ^= 1;
  const expectGets = serve(t, new Map([[ha, a], [hb, corrupt], [end, tail]]));
  const drive = openDrive("d");
  const options = { maxBytes: 2 * BLOCK_SIZE + 1 };
  const read = (last) => drive.readContent({ size: 3 * BLOCK_SIZE, blocks: [ha, ha, last] }, options);
  await assert.rejects(read(hb), /damaged/);
  await assert.rejects(read(end), /damaged/);
  expectGets([ha, hb, ha, end]);
});

test("an abort after receiving the first block stops a read of repeated content", async (t) => {
  const controller = new AbortController();
  let gets = 0;
  t.mock.method(globalThis, "fetch", async () => {
    gets++;
    controller.abort();
    return new Response(a);
  });
  const read = () => openDrive("d").readContent({ size: 2 * BLOCK_SIZE, blocks: [ha, ha] }, { signal: controller.signal });
  await assert.rejects(read(), { name: "AbortError" });
  await assert.rejects(read(), { name: "AbortError" });
  assert.equal(gets, 1);
});
