import { beforeEach, test } from "node:test";
import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { ApiError, account, configure, localOnly, mcpSignInURL, onForbidden, onSignedOut, openDrive, request, serverNow, serverReach } from "../static/lib/api.js";

let waits;
configure({ sleep: async (ms) => void waits.push(ms) });

let calls;
let replies;
const json = (body, status = 200) => () => new Response(JSON.stringify(body), { status });
const text = (body, status) => () => new Response(body, { status });
const down = () => {
  throw new TypeError("fetch failed");
};

beforeEach(() => {
  calls = [];
  replies = [];
  waits = [];
  onSignedOut(null);
  globalThis.fetch = async (url, init) => {
    calls.push({ url, ...init });
    const reply = replies.shift() ?? json({});
    return reply();
  };
});

test("non-GET requests carry the console header and same-origin credentials", async () => {
  await account.me();
  await account.createDrive("Work");
  assert.equal(calls[0].headers["Bonito-Console"], undefined);
  assert.equal(calls[1].headers["Bonito-Console"], "1");
  assert.equal(calls[1].body, '{"name":"Work"}');
  assert.ok(calls.every((c) => c.credentials === "same-origin"));
});

test("a refusal becomes an ApiError with its fields", async () => {
  replies = [json({ error: { code: "exists", message: "a is already there.", current: { id: "e" } } }, 409)];
  await assert.rejects(openDrive("d").commit([{}]), (error) => {
    assert.ok(error instanceof ApiError);
    assert.deepEqual([error.code, error.status, error.op, error.current.id], ["exists", 409, 0, "e"]);
    return true;
  });
  assert.equal(calls.length, 1);
});

test("an answer that is not JSON gets a sensible message", async () => {
  replies = [text("<html>too big</html>", 413)];
  await assert.rejects(account.me(), { code: "too_large", message: "That is too large for the server." });
});

test("GETs retry twice, then say the server cannot be reached", async () => {
  replies = [down, down, down, down];
  await assert.rejects(account.me(), {
    code: "offline",
    message: "Cannot reach the server. Check that it is running, then try again.",
  });
  assert.equal(calls.length, 3);
  assert.equal(waits.length, 2);
  calls = [];
  replies = [text("", 502), text("", 504), json({ user: 1 })];
  assert.deepEqual(await account.me(), { user: 1 });
});

test("other writes are sent once", async () => {
  replies = [down];
  await assert.rejects(account.createDrive("x"), { code: "offline" });
  assert.equal(calls.length, 1);
});

test("a commit retries with the same key and body", async () => {
  replies = [down, text("", 503), json({ seq: 2, results: [] })];
  assert.equal((await openDrive("d").commit([{ kind: "mkdir", path: "a", base: 0 }])).seq, 2);
  assert.equal(calls.length, 3);
  assert.equal(new Set(calls.map((c) => c.body)).size, 1);
  assert.ok(JSON.parse(calls[0].body).key.length >= 16);
});

test("large content is sent as blocks before the commit", async () => {
  const data = new Uint8Array(70000).fill(1);
  const hash = createHash("sha256").update(data).digest("hex");
  replies = [json({ missing: [hash] }), () => new Response(null, { status: 204 }), json({ seq: 1, results: [] })];
  await openDrive("d").commit([{ kind: "put", path: "a", base: 0, content: { size: data.length, data } }]);
  assert.equal(calls[1].url, `/v1/drives/d/blocks/${hash}`);
  assert.equal(calls[1].method, "PUT");
  assert.deepEqual(JSON.parse(calls[2].body).ops[0].content, { size: 70000, blocks: [hash] });
});

test("401 tells the app, except on sign-in itself", async () => {
  let signedOut = 0;
  onSignedOut(() => signedOut++);
  const refused = json({ error: { code: "unauthorized", message: "No." } }, 401);
  replies = [refused, refused];
  await assert.rejects(account.signIn({ code: "bad" }), { code: "unauthorized" });
  assert.equal(signedOut, 0);
  await assert.rejects(account.me());
  assert.equal(signedOut, 1);
});

test("a signed-out page hears it in plain words", async () => {
  replies = [json({ error: { code: "unauthorized", message: "This request has no token. Send Authorization: Bearer." } }, 401)];
  await assert.rejects(account.me(), { message: "You are signed out. Sign in again." });
});

test("a refused change tells the app, a refused read does not", async () => {
  let forbidden = 0;
  onForbidden(() => forbidden++);
  const refused = json({ error: { code: "forbidden", message: "No." } }, 403);
  replies = [refused, refused];
  await assert.rejects(request("GET", "/v1/x"));
  assert.equal(forbidden, 0);
  await assert.rejects(request("POST", "/v1/x"));
  assert.equal(forbidden, 1);
  onForbidden(null);
});

test("the server's clock counts when this computer's is wrong", async () => {
  const dated = (ms) => () => new Response("{}", { headers: { Date: new Date(Date.now() + ms).toUTCString() } });
  replies = [dated(3_600_000), dated(0)];
  await account.me();
  assert.ok(Math.abs(serverNow() - Date.now() - 3_600_000) < 5000);
  await account.me();
  assert.equal(Math.round((serverNow() - Date.now()) / 1000), 0);
});

test("an abort is not reported as offline", async () => {
  const controller = new AbortController();
  globalThis.fetch = async () => {
    controller.abort();
    throw new DOMException("aborted", "AbortError");
  };
  await assert.rejects(request("GET", "/v1/me", { signal: controller.signal }), { name: "AbortError" });
});

test("durations go as nanoseconds and lists are unwrapped", async () => {
  replies = [json({}), json({}), json({ drives: [{ id: "a" }] })];
  await account.createInvite("d", "viewer", 7 * 86400);
  await account.createToken({ label: "x", kind: "agent" });
  assert.equal(calls[0].body, '{"role":"viewer","ttl":604800000000000}');
  assert.equal(calls[1].body, '{"label":"x","kind":"agent"}');
  assert.deepEqual(await account.drives(), [{ id: "a" }]);
});

test("file URLs encode every segment", () => {
  const url = openDrive("d").fileURL("a b/#1?/100%.txt", { rev: 4, download: true });
  assert.equal(url, "/v1/drives/d/files/a%20b/%231%3F/100%25.txt?rev=4&download=1");
});

test("listAll follows cursors and stops at max", async () => {
  const pages = () => [json({ entries: [1, 2], cursor: "c" }), json({ entries: [3, 4], cursor: "d" }), json({ entries: [5] })];
  replies = pages();
  const seen = [];
  const all = await openDrive("d").listAll({ folder: "f", recursive: true }, { onPage: (p) => seen.push(p.length) });
  assert.deepEqual(all, { entries: [1, 2, 3, 4, 5], more: false });
  assert.deepEqual(seen, [2, 2, 1]);
  assert.equal(calls[1].url, "/v1/drives/d/entries?folder=f&recursive=true&cursor=c");
  replies = pages();
  assert.deepEqual(await openDrive("d").listAll({}, { max: 3 }), { entries: [1, 2, 3], more: true });
});

const bytes = new TextEncoder().encode("hello");
const hash = createHash("sha256").update(bytes).digest("hex");
const manifest = json({ entry: { id: "e", rev: 2, size: 5 }, blocks: [hash] });
const block = () => new Response(bytes);

test("readRevision reads blocks and can stop early", async () => {
  replies = [manifest, block];
  const read = await openDrive("d").readRevision("e", 2, { maxBytes: 3 });
  assert.equal(new TextDecoder().decode(read.bytes), "hel");
  assert.equal(read.truncated, true);
  replies = [manifest, () => new Response("HELLO")];
  await assert.rejects(openDrive("d").readRevision("e", 2), /damaged/);
});

test("readRevision finds the content of a deleted file", async () => {
  const gone = json({ error: { code: "not_found", message: "There is nothing there." } }, 404);
  const history = json({ changes: [{ entry: { rev: 3, deleted: true } }, { entry: { rev: 2 } }] });
  replies = [gone, history, manifest, block];
  const read = await openDrive("d").readRevision("e", 3);
  assert.equal(new TextDecoder().decode(read.bytes), "hello");
  assert.equal(calls[2].url, "/v1/drives/d/manifest?id=e&rev=2");
  replies = [gone, history];
  await assert.rejects(openDrive("d").readRevision("e", 1), { code: "not_found" });
});

test("MCP discovery offers the exact HTTPS URL only for this server's OAuth resource", async (t) => {
  const previous = globalThis.location;
  t.after(() => {
    if (previous) globalThis.location = previous;
    else delete globalThis.location;
  });
  globalThis.location = new URL("http://127.0.0.1:7420");
  assert.equal(await mcpSignInURL(), "");
  assert.equal(calls.length, 0);

  globalThis.location = new URL("https://drive.example.com:7443/access/team");
  const origin = location.origin;
  const valid = {
    resource: `${origin}/mcp`, authorization_servers: [origin],
    scopes_supported: ["drive:write", "drive:read"],
  };
  const { signal } = new AbortController();
  replies = [json(valid)];
  assert.equal(await mcpSignInURL(signal), `${origin}/mcp`);
  assert.deepEqual(calls, [{
    url: "/.well-known/oauth-protected-resource/mcp", method: "GET",
    mode: "same-origin", credentials: "omit", redirect: "error", signal,
  }]);
  let signedOut = false;
  onSignedOut(() => { signedOut = true; });
  for (const reply of [
    json({ ...valid, resource: `${origin}/mcp?drive=other` }),
    json({ ...valid, resource: "https://elsewhere.example.com/mcp" }),
    json({ ...valid, authorization_servers: ["https://elsewhere.example.com"] }),
    json({ ...valid, authorization_servers: [origin, "https://elsewhere.example.com"] }),
    json({ ...valid, scopes_supported: ["drive:read"] }),
    json({ ...valid, scopes_supported: "drive:read drive:write" }),
    json(null), json(valid, 401), json(valid, 404), text("<html>Old server</html>", 200), down,
  ]) {
    calls = [];
    replies = [reply];
    assert.equal(await mcpSignInURL(), "");
    assert.equal(calls.length, 1);
  }
  assert.equal(signedOut, false);
});

test("serverReach distinguishes local-only, private network, public-looking, and forbidden", async () => {
  replies = [json({ share: false, url: "http://127.0.0.1:7420" })];
  assert.equal(await serverReach(), "local");
  replies = [json({ share: false, url: "http://127.0.0.1:7420" })];
  assert.equal(await localOnly(), true);

  replies = [json({ share: true, url: "https://192.168.1.5:7421" })];
  assert.equal(await serverReach(), "private");
  replies = [json({ share: true, url: "https://192.168.1.5:7421" })];
  assert.equal(await localOnly(), false);

  const relay = { relay: true, share: true, url: "http://127.0.0.1:7420", relay_connected: false };
  replies = [json(relay), json({ ...relay, share: false }), json({ ...relay, share: false })];
  assert.equal(await serverReach(), "relay-pending");
  assert.equal(await serverReach(), "relay-off");
  assert.equal(await localOnly(), true);

  replies = [json({ share: false, url: "https://100.64.0.5:7421" })];
  assert.equal(await serverReach(), "private");

  replies = [json({ share: true, url: "https://drive.example.com" })];
  assert.equal(await serverReach(), "");

  replies = [json({ error: { code: "forbidden", message: "No." } }, 403)];
  assert.equal(await serverReach(), "");
});

test("setupStatus checks GET /v1/setup with same-origin credentials and handles older 404 without retrying", async () => {
  replies = [
    json({ available: true }),
    json({ available: false }),
    json({ available: "true" }),
    text("not found", 404),
    text("", 503),
  ];
  assert.deepEqual(await account.setupStatus(), { available: true });
  assert.equal(calls[0].url, "/v1/setup");
  assert.equal(calls[0].method, "GET");
  assert.equal(calls[0].credentials, "same-origin");
  assert.equal(calls[0].headers["Bonito-Console"], undefined);

  assert.deepEqual(await account.setupStatus(), { available: false });
  assert.deepEqual(await account.setupStatus(), { available: false });
  assert.deepEqual(await account.setupStatus(), { available: false });

  await assert.rejects(account.setupStatus(), { status: 503 });
  assert.equal(calls.length, 5);
});

test("setupStatus retries transient errors when requested and stays silent on 404", async () => {
  replies = [text("", 502), text("", 503), json({ available: true })];
  assert.deepEqual(await account.setupStatus(undefined, { retries: 2 }), { available: true });
  assert.equal(calls.length, 3);
  assert.equal(waits.length, 2);

  calls = [];
  waits = [];
  replies = [text("missing", 404)];
  assert.deepEqual(await account.setupStatus(undefined, { retries: 2 }), { available: false });
  assert.equal(calls.length, 1);
  assert.equal(waits.length, 0);
});

test("quiet account.me suppresses global signedOut and forbidden handlers", async () => {
  let signedOut = 0;
  let forbidden = 0;
  onSignedOut(() => signedOut++);
  onForbidden(() => forbidden++);
  replies = [
    json({ error: { code: "unauthorized", message: "No session." } }, 401),
    json({ error: { code: "forbidden", message: "No." } }, 403),
  ];

  await assert.rejects(account.me(undefined, { quiet: true, retries: 0 }), { code: "unauthorized", status: 401, message: "No session." });
  await assert.rejects(request("POST", "/v1/x", { quiet: true }), { code: "forbidden", status: 403 });
  assert.equal(signedOut, 0);
  assert.equal(forbidden, 0);
  onForbidden(null);
});

test("setup posts the code in the JSON body and preserves 401/403 Bonito errors without signing out", async () => {
  let signedOut = 0;
  let forbidden = 0;
  onSignedOut(() => signedOut++);
  onForbidden(() => forbidden++);
  replies = [
    json({ ok: true }),
    json({ error: { code: "unauthorized", message: "That setup code is invalid." } }, 401),
    json({ error: { code: "forbidden", message: "Setup is disabled." } }, 403),
  ];

  assert.deepEqual(await account.setup("secret-setup-code"), { ok: true });
  assert.equal(calls[0].url, "/v1/setup");
  assert.equal(calls[0].method, "POST");
  assert.equal(calls[0].credentials, "same-origin");
  assert.equal(calls[0].headers["Bonito-Console"], "1");
  assert.equal(calls[0].headers["Content-Type"], "application/json");
  assert.equal(calls[0].body, '{"code":"secret-setup-code"}');
  assert.ok(!calls[0].url.includes("secret-setup-code"));

  await assert.rejects(account.setup("wrong-code"), {
    code: "unauthorized",
    status: 401,
    message: "That setup code is invalid.",
  });
  await assert.rejects(account.setup("late-code"), {
    code: "forbidden",
    status: 403,
    message: "Setup is disabled.",
  });
  assert.equal(signedOut, 0);
  assert.equal(forbidden, 0);
  onForbidden(null);
});
