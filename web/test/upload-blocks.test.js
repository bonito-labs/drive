import { test } from "node:test";
import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { BLOCK_SIZE, configure, openDrive } from "../static/lib/api.js";
import { Uploader } from "../static/lib/upload.js";

configure({ sleep: async () => {} });

function block(value) {
  const bytes = Buffer.alloc(BLOCK_SIZE, value);
  return [new Blob([bytes]), createHash("sha256").update(bytes).digest("hex")];
}
const [a, A] = block(1), [b, B] = block(2);
const file = (path, parts) => ({ path, file: new File(parts, path) });

function fixture(t) {
  const server = { checks: [], puts: [], stored: new Set(), commits: [] };
  const base = "/v1/drives/test";
  t.mock.method(globalThis, "fetch", async (url, { method, body, signal }) => {
    signal.throwIfAborted();
    if (url === base) return Response.json({ limits: { max_file_size: 1 << 30 } });
    if (url === base + "/entries") return Response.json({ entries: [] });
    if (url === base + "/blocks/missing") {
      const { hashes } = JSON.parse(body);
      server.checks.push(...hashes);
      return Response.json({ missing: hashes.filter((hash) => !server.stored.has(hash)) });
    }
    if (method === "PUT") {
      const hash = url.split("/").at(-1);
      server.puts.push(hash);
      const status = await server.onPut?.(hash, signal);
      if (status) return new Response(null, { status });
      server.stored.add(hash);
      return new Response(null, { status: 204 });
    }
    const { ops } = JSON.parse(body);
    const hashes = ops.flatMap((op) => op.content.blocks);
    server.commits.push(hashes);
    server.onCommit?.();
    const blocks = hashes.filter((hash) => !server.stored.has(hash));
    if (blocks.length) return Response.json({ error: { code: "missing_block", blocks } }, { status: 409 });
    return Response.json({ results: ops.map(() => ({ outcome: "applied" })) });
  });

  const queue = new Uploader(openDrive("test"), { schedule: queueMicrotask });
  t.after(() => queue.close());
  const until = (condition) => new Promise((resolve) => {
    const check = () => {
      if (condition()) {
        off();
        resolve();
      }
    };
    const off = queue.subscribe(check);
    check();
  });
  const settled = (batch) => until(() => !["waiting", "sending"].includes(batch.status));
  return { server, queue, until, settled };
}

test("a shared PUT credits its copies only on success and leaves room for later blocks", { timeout: 10000 }, async (t) => {
  const { server, queue, until, settled } = fixture(t);
  const held = Promise.withResolvers();
  server.onPut = (hash) => hash === A ? held.promise : undefined;
  const batch = queue.add("", { files: [file("repeat", [a, a, a, a, b, a, a])] });
  await until(() => batch.bytesDone > 0);
  held.resolve();
  assert.deepEqual([...server.stored], [B]);
  assert.equal(batch.bytesDone, BLOCK_SIZE);
  assert.equal(batch.status, "sending");
  assert.deepEqual(server.commits, []);
  await settled(batch);
  assert.equal(batch.status, "done", batch.error);
  assert.equal(batch.bytesDone, 7 * BLOCK_SIZE);
  assert.deepEqual(server.checks.sort(), [A, B].sort());
  assert.deepEqual(server.puts.sort(), [A, B].sort());
  assert.deepEqual(server.commits, [[A, A, A, A, B, A, A]]);
});

test("a failed middle block stops the commit even after the repeated tail finishes", { timeout: 10000 }, async (t) => {
  const { server, queue, until, settled } = fixture(t);
  const held = Promise.withResolvers();
  server.onPut = (hash) => {
    if (hash === B) {
      server.onPut = null;
      return held.promise;
    }
  };
  const batch = queue.add("", { files: [file("tail", [a, a, a, a, b, b, b, b, b, b, a])] });
  // The last A can finish while the first B is still in flight.
  await until(() => batch.bytesDone >= 5 * BLOCK_SIZE);
  held.resolve(507);
  await settled(batch);
  assert.equal(batch.status, "failed");
  assert.equal(batch.bytesDone, 5 * BLOCK_SIZE);
  assert.deepEqual(server.commits, []);
  assert.deepEqual(server.puts, [A, B]);

  queue.retry(batch.id);
  await settled(batch);
  assert.equal(batch.status, "done", batch.error);
  assert.equal(batch.bytesDone, batch.bytesTotal);
  assert.deepEqual(server.puts, [A, B, B]);
  assert.deepEqual(server.commits, [[A, A, A, A, B, B, B, B, B, B, A]]);
});

test("a late answer after Stop cannot advance progress or share state with another upload", async (t) => {
  const { server, queue, settled } = fixture(t);
  const started = Promise.withResolvers(), held = Promise.withResolvers();
  server.onPut = (_, signal) => {
    started.resolve(signal);
    return held.promise;
  };
  const batch = queue.add("", { files: [file("stopped", [a, a, a, a, a])] });
  const signal = await started.promise;
  queue.cancel(batch.id);
  assert.ok(signal.aborted);
  const next = queue.add("", { files: [file("next", [a, a])] });
  held.resolve();
  await settled(next);
  assert.equal(batch.status, "cancelled");
  assert.equal(batch.bytesDone, 0);
  assert.equal(next.status, "done", next.error);
  assert.deepEqual(server.commits, [[A, A]]);

  server.stored.clear();
  queue.retry(batch.id);
  await settled(batch);
  assert.equal(batch.status, "done", batch.error);
  assert.deepEqual(server.checks, [A, A, A]);
  assert.deepEqual(server.puts, [A, A]);
  assert.deepEqual(server.commits[1], [A, A, A, A, A]);
});

test("duplicates share a transient retry, then a missing_block refusal makes a fresh check", async (t) => {
  const { server, queue, settled } = fixture(t);
  server.onPut = () => server.puts.length === 1 ? 503 : undefined;
  server.onCommit = () => {
    if (server.commits.length === 1) server.stored.clear();
  };
  const batch = queue.add("", { files: [file("retry", [a, a, a, a, a])] });
  await settled(batch);
  assert.equal(batch.status, "done", batch.error);
  assert.equal(batch.bytesDone, 5 * BLOCK_SIZE);
  assert.deepEqual(server.commits, [Array(5).fill(A), Array(5).fill(A)]);
  assert.deepEqual(server.checks, [A, A, A]);
  assert.deepEqual(server.puts, [A, A, A]);
});

test("two files in one batch each check the already stored block once", async (t) => {
  const { server, queue, settled } = fixture(t);
  server.stored.add(A);
  const batch = queue.add("", { files: [file("one", [a, a]), file("two", [a, a])] });
  await settled(batch);
  assert.equal(batch.status, "done", batch.error);
  assert.equal(batch.bytesDone, 4 * BLOCK_SIZE);
  assert.deepEqual(server.checks, [A, A]);
  assert.deepEqual(server.puts, []);
});
