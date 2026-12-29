import { test } from "node:test";
import assert from "node:assert/strict";
import { configure } from "../static/lib/api.js";
import { DriveSession, Store } from "../static/lib/store.js";

configure({ sleep: async () => {} });
const tick = () => new Promise(setImmediate);
const add = (queue, text) => queue.add("", { files: [{ path: "report.txt", file: new File([text], "report.txt") }] });

async function fixture(t) {
  const server = {
    user: "one", session: "first", drives: [{ id: "A", name: "Original" }, { id: "B" }], writes: [],
    missing: Promise.withResolvers(), send: Promise.withResolvers(),
  };
  t.mock.method(globalThis, "fetch", async (url, init) => {
    init.signal?.throwIfAborted();
    if (url === "/v1/me") {
      await server.identity?.promise;
      return Response.json({ user: { id: server.user }, token: { id: server.session } });
    }
    if (url === "/v1/drives") {
      await server.listing?.promise;
      return server.offline ? new Response(null, { status: 503 }) : Response.json({ drives: server.drives });
    }
    if (url === "/v1/drives/A") return Response.json({ limits: { max_file_size: 1 << 20 } });
    if (url === "/v1/drives/A/entries") {
      await server.entries?.promise;
      return Response.json({ entries: [] });
    }
    if (url === "/v1/drives/A/blocks/missing") {
      server.missing.resolve();
      await server.send.promise;
      return Response.json({ missing: JSON.parse(init.body).hashes });
    }
    if (server.full) return new Response(null, { status: 507 });
    server.writes.push({ url, user: server.user, body: init.body });
    if (init.method === "PUT") return new Response(null, { status: 204 });
    return Response.json({ results: [{ outcome: "applied" }] });
  });
  let state;
  const session = new DriveSession((next) => { state = typeof next === "function" ? next(state) : next; }, () => {});
  t.after(() => session.close());
  await session.load();
  const open = (id) => new Store(state.drives.find((drive) => drive.id === id), state.me, session.uploads).uploads;
  return { server, session, open, state: () => state };
}

test("Try again after a failed drive refresh retains the original file in its own drive", async (t) => {
  const { server, session, open, state } = await fixture(t);
  server.full = true;
  const batch = add(open("A"), "field notes");
  await tick();
  assert.equal(batch.status, "failed");
  server.offline = true;
  await session.load();
  assert.equal(state().error.status, 503);

  server.offline = server.full = false;
  await session.load();
  assert.equal(open("B").batches.length, 0);
  const original = open("A");
  assert.equal(original.batches[0], batch);
  original.retry(batch.id);
  await tick();
  assert.equal(batch.status, "done");
  assert.equal(server.writes.length, 1);
  assert.equal(server.writes[0].url, "/v1/drives/A/commits");
  assert.equal(atob(JSON.parse(server.writes[0].body).ops[0].content.inline), "field notes");
});

for (const failed of [false, true]) {
  test(`changing accounts while the drive list is ${failed ? "unavailable" : "delayed"} stops even a shared drive`, async (t) => {
    const { server, session, open } = await fixture(t);
    const old = open("A");
    const active = add(old, "x".repeat(100_000));
    const waiting = add(old, "second");
    await server.missing.promise;
    server.user = "two";
    server.identity = Promise.withResolvers();
    if (failed) server.offline = true;
    else server.listing = Promise.withResolvers();
    const check = session.load({ background: true, notified: true });
    server.send.resolve();
    await tick();
    assert.deepEqual(server.writes, []);

    server.identity.resolve();
    await tick();
    assert.equal(active.status, "cancelled");
    assert.equal(waiting.status, "cancelled");
    assert.equal(old.runs.size, 0);
    assert.equal(add(old, "picked too late"), undefined);
    server.listing?.resolve();
    await check;
    server.offline = false;
    if (failed) await session.load();
    assert.equal(open("A").batches.length, 0);
    assert.deepEqual(server.writes, []);
  });
}

test("Stop during an account check still needs Continue after the same sign-in is confirmed", async (t) => {
  const { server, session, open } = await fixture(t);
  const queue = open("A");
  server.identity = Promise.withResolvers();
  const check = session.load({ background: true, notified: true });
  const batch = add(queue, "field notes");
  queue.cancel(batch.id);
  await tick();
  assert.equal(queue.running, false);
  server.identity.resolve();
  await check;
  assert.equal(batch.status, "cancelled");
  assert.deepEqual(server.writes, []);
  queue.retry(batch.id);
  await tick();
  assert.equal(batch.status, "done");
  assert.equal(server.writes.length, 1);
});

test("a second sign-in supersedes a changed account whose drive list has not arrived", async (t) => {
  const { server, session, open, state } = await fixture(t);
  const old = open("A");
  server.session = "second";
  const pending = server.listing = Promise.withResolvers();
  const first = session.load({ background: true, notified: true });
  await tick();
  assert.equal(old.closed, true);
  server.listing = null;
  server.user = "three";
  await session.load({ background: true, notified: true });
  pending.resolve();
  await first;
  assert.equal(state().me.user.id, "three");
});

test("a replacement drive with the same name cannot receive a queue", async (t) => {
  const { server, session, open } = await fixture(t);
  const old = open("A");
  const pending = server.listing = Promise.withResolvers();
  const refresh = session.load();
  const batch = add(old, "field notes");
  server.drives = [{ id: "other", name: "Original" }];
  pending.resolve();
  await refresh;
  await tick();
  assert.equal(batch.status, "cancelled");
  assert.equal(open("other").batches.length, 0);
  assert.deepEqual(server.writes, []);
});

test("an inline file ready to commit waits until the original account and drive are both confirmed", async (t) => {
  const { server, session, open } = await fixture(t);
  server.entries = Promise.withResolvers();
  const batch = add(open("A"), "field notes");
  await tick();
  server.identity = Promise.withResolvers();
  server.listing = Promise.withResolvers();
  const check = session.load({ background: true });
  server.entries.resolve();
  await tick();
  assert.deepEqual(server.writes, []);
  server.identity.resolve();
  await tick();
  assert.deepEqual(server.writes, []);
  server.listing.resolve();
  await check;
  await tick();
  assert.equal(batch.status, "done");
  assert.equal(server.writes.length, 1);
  assert.equal(server.writes[0].url, "/v1/drives/A/commits");
});
