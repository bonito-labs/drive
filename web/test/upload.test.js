import { beforeEach, test } from "node:test";
import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { configure, openDrive } from "../static/lib/api.js";
import { Uploader, collect, summary } from "../static/lib/upload.js";
import { reportUploads } from "../static/views/uploads.js";
import { uploadTo } from "../static/lib/drop.js";

configure({ sleep: async () => {} });

const sha = (data) => createHash("sha256").update(data).digest("hex");
const fold = (name) => name.normalize("NFD").toUpperCase().toLowerCase();
const cidOf = (size, blocks) => {
  if (blocks.length === 1) return blocks[0];
  const head = Buffer.alloc(8);
  head.writeBigUInt64BE(BigInt(size));
  return createHash("sha256").update("bonito-content-1\n").update(head).update(blocks.join("")).digest("hex");
};

// The parts of internal/apitest/mem.go an upload touches: puts and mkdirs, listing, blocks and keys.
class FakeServer {
  constructor() {
    this.entries = new Map();
    this.blocks = new Map();
    this.keys = new Map();
    this.seq = 0;
    this.nextID = 0;
    this.requests = [];
    this.commits = 0;
    this.expects = true;
    this.puts = [];
    this.fault = () => null;
    this.sending = 0;
    this.mostSending = 0;
    this.delay = 1;
  }

  fetch = async (url, init) => {
    const { pathname, searchParams } = new URL(url, "http://x");
    const route = pathname.replace("/v1/drives/d1", "");
    const request = { method: init.method, route, query: searchParams, body: init.body };
    this.requests.push(request);
    if (init.signal?.aborted) throw new DOMException("aborted", "AbortError");
    const fault = await this.fault(request);
    if (fault === "503") return this.refuse(503, { code: "unavailable", message: "Busy." });
    if (fault === "offline") throw new TypeError("fetch failed");
    const answer = await this.handle(request);
    if (fault === "drop") throw new TypeError("connection reset");
    return answer;
  };

  refuse(status, error) {
    if (!error.op) delete error.op;
    return new Response(JSON.stringify({ error }), { status });
  }

  async handle({ method, route, query, body }) {
    const json = (value) => new Response(JSON.stringify(value));
    if (route === "") return json({ id: "d1", seq: this.seq, write: true, limits: { max_file_size: 1 << 30 } });
    if (route === "/entries") return this.list(query);
    if (route === "/stat") {
      const entry = query.get("id") ? this.entries.get(query.get("id")) : this.find(query.get("path"));
      return entry ? json(entry) : this.refuse(404, { code: "not_found", message: "There is nothing there." });
    }
    if (route === "/blocks/missing") {
      const { hashes } = JSON.parse(body);
      return json({ missing: hashes.filter((hash) => !this.blocks.has(hash)) });
    }
    if (method === "PUT" && route.startsWith("/blocks/")) {
      this.mostSending = Math.max(this.mostSending, ++this.sending);
      await new Promise((resolve) => setTimeout(resolve, this.delay));
      this.sending--;
      const hash = route.slice("/blocks/".length);
      assert.equal(sha(body), hash);
      this.puts.push(hash);
      this.blocks.set(hash, Buffer.from(body));
      return new Response(null, { status: 204 });
    }
    if (route === "/commits") return this.commit(body);
    return this.refuse(404, { code: "not_found", message: "No route." });
  }

  find(path, tree = this.entries) {
    return [...tree.values()].find((entry) => entry.path === path);
  }

  list(query) {
    const folder = query.get("folder") ?? "";
    if (folder && this.find(folder)?.kind !== "folder") return this.refuse(404, { code: "not_found", message: "There is nothing there." });
    const after = query.get("cursor") ?? "";
    const all = [...this.entries.values()]
      .filter((e) => e.path.slice(0, Math.max(0, e.path.lastIndexOf("/"))) === folder && e.path > after)
      .sort((a, b) => (a.path < b.path ? -1 : 1));
    const entries = all.slice(0, 1000);
    return new Response(JSON.stringify({ entries, cursor: all.length > 1000 ? entries.at(-1).path : undefined }));
  }

  commit(body) {
    const request = JSON.parse(body);
    const done = this.keys.get(request.key);
    if (done) {
      if (done.body !== body) return this.refuse(409, { code: "key_reused", message: "Key reused." });
      return new Response(done.answer);
    }
    assert.ok(request.ops.length >= 1 && request.ops.length <= 1000);
    const tree = new Map(this.entries);
    const seq = this.seq + 1;
    let made = 0;
    let changed = false;
    const results = [];
    const child = (parent, name) => [...tree.values()].find((e) => e.parent === parent && fold(e.name) === fold(name));
    const taken = (entry) => ({ code: "exists", message: `${entry.path} is already there.`, current: entry });
    const save = (entry) => {
      changed = true;
      tree.set(entry.id, { ...entry, rev: seq });
      return tree.get(entry.id);
    };
    const folder = (path) => {
      let parent = "root";
      let at = "";
      for (const name of path ? path.split("/") : []) {
        at = at ? `${at}/${name}` : name;
        let entry = child(parent, name);
        if (!entry) entry = save({ id: `ent_${this.nextID + ++made}`, parent, name, path: at, kind: "folder", size: 0 });
        else if (entry.kind !== "folder" || entry.name !== name) throw taken(entry);
        parent = entry.id;
      }
      return parent;
    };
    const create = (path, fields) => {
      const cut = path.lastIndexOf("/");
      const name = path.slice(cut + 1);
      const parent = folder(path.slice(0, Math.max(0, cut)));
      const other = child(parent, name);
      if (other) throw taken(other);
      return save({ id: `ent_${this.nextID + ++made}`, parent, name, path, kind: "file", ...fields });
    };

    for (const [i, op] of request.ops.entries()) {
      try {
        if (op.kind === "mkdir") {
          const had = changed;
          changed = false;
          folder(op.path);
          results.push({ outcome: changed ? "applied" : "unchanged", entry: this.find(op.path, tree) });
          changed ||= had;
          continue;
        }
        if (op.kind === "expect" && this.expects) {
          const there = tree.get(op.id);
          if (!there) throw { code: "not_found", message: "There is nothing there." };
          if (there.path !== op.path) throw { code: "stale", message: "Changed since you read it.", current: there };
          results.push({ outcome: "unchanged", entry: there });
          continue;
        }
        if (op.kind !== "put") throw { code: "invalid", message: `"${op.kind}" is not a kind of change.` };
        if (op.path.split("/").some((part) => part === "bad")) throw { code: "bad_name", message: "That name cannot be stored." };
        const { size } = op.content;
        let blocks = op.content.blocks;
        if (!blocks) {
          const data = Buffer.from(op.content.inline ?? "", "base64");
          assert.equal(data.length, size);
          assert.ok(size <= 64 << 10);
          blocks = size ? [sha(data)] : [];
          if (size) this.blocks.set(blocks[0], data);
        }
        const lost = blocks.filter((hash) => !this.blocks.has(hash));
        if (lost.length) throw { code: "missing_block", message: "Send the missing blocks, then commit again.", blocks: lost };
        assert.equal(blocks.reduce((sum, hash) => sum + this.blocks.get(hash).length, 0), size);
        const fields = { size, cid: cidOf(size, blocks), exec: Boolean(op.exec) };
        const there = this.find(op.path, tree);
        if (!there) {
          results.push({ outcome: "applied", entry: create(op.path, fields) });
        } else if (there.kind !== "file") {
          throw taken(there);
        } else if (there.cid === fields.cid && Boolean(there.exec) === fields.exec) {
          results.push({ outcome: "unchanged", entry: there });
        } else if (op.base === (this.entries.get(there.id)?.rev ?? 0)) {
          results.push({ outcome: "applied", entry: save({ ...there, ...fields }) });
        } else if (op.on_conflict === "copy") {
          const copy = create(op.path.replace(/(\.[^./]*)?$/, " (conflict me today)$1"), fields);
          results.push({ outcome: "copied", entry: there, copy });
        } else if (op.base === 0) {
          throw taken(there);
        } else {
          throw { code: "stale", message: "Changed since you read it.", current: there };
        }
      } catch (error) {
        if (!error.code) throw error;
        return this.refuse(409, { ...error, op: i });
      }
    }
    if (changed) {
      this.seq = seq;
      this.nextID += made;
      this.entries = tree;
    }
    this.commits++;
    const answer = JSON.stringify({ seq: this.seq, results });
    this.keys.set(request.key, { body, answer });
    return new Response(answer);
  }

  // Someone else writes a file.
  write(path, text) {
    const content = { size: Buffer.byteLength(text), inline: Buffer.from(text).toString("base64") };
    const base = this.find(path)?.rev ?? 0;
    return this.commit(JSON.stringify({ key: `other-${this.seq}`, ops: [{ kind: "put", path, base, content }] }));
  }

  text(path) {
    const entry = this.find(path);
    return entry && [...this.blocks].find(([hash]) => cidOf(entry.size, entry.size ? [hash] : []) === entry.cid)?.[1].toString();
  }

  files() {
    return [...this.entries.values()].filter((e) => e.kind === "file").map((e) => e.path).sort();
  }
}

let server;
beforeEach(() => {
  server = new FakeServer();
  globalThis.fetch = server.fetch;
});

const file = (path, data) => ({ path, file: new File([data], path.split("/").at(-1)) });

function settled(uploader, batch) {
  return new Promise((resolve) => {
    const look = () => (["done", "failed", "cancelled"].includes(batch.status) ? resolve(batch) : setImmediate(look));
    look();
  });
}

async function upload(files, { folder = "", folders, onExists } = {}) {
  const uploader = new Uploader(openDrive("d1"), { onExists });
  const batch = uploader.add(folder, { files, folders });
  await settled(uploader, batch);
  return { uploader, batch };
}

const commitRequests = () => server.requests.filter((r) => r.route === "/commits").map((r) => JSON.parse(r.body));
const big = (fill, size = 9 << 20) => {
  const data = Buffer.alloc(size, fill);
  for (let at = 0; at < size; at += 4 << 20) data[at] = at >> 22;
  return data;
};

test("uploads preserve UTC modification times including the Unix epoch", () => {
  const uploader = new Uploader({});
  const put = (source) => uploader.op({ dest: "file.txt", base: 0, source });
  assert.equal(put({ lastModified: 0 }).mod_time, "1970-01-01T00:00:00.000Z");
  assert.equal(put({ lastModified: -1 }).mod_time, "1969-12-31T23:59:59.999Z");
  assert.equal(put({ lastModified: 1 }).mod_time, "1970-01-01T00:00:00.001Z");
  for (const source of [{}, { lastModified: null }, { lastModified: NaN }]) {
    assert.equal("mod_time" in put(source), false);
  }
});

test("small, empty and large files and empty folders arrive", async () => {
  const data = big(7);
  const { batch } = await upload([file("a.txt", "hello"), file("empty", ""), file("deep/big.bin", data)], {
    folders: ["deep", "nothing"],
  });
  assert.equal(batch.status, "done", batch.error);
  assert.deepEqual(server.files(), ["a.txt", "deep/big.bin", "empty"]);
  assert.equal(server.find("nothing").kind, "folder");
  assert.equal(server.find("deep/big.bin").size, data.length);
  assert.equal(server.puts.length, 3);
  assert.equal(batch.bytesDone, batch.bytesTotal);
});

test("5,000 small files take about ten commits", async () => {
  const files = Array.from({ length: 5000 }, (_, i) => file(`photos/${i % 7}/${i}.txt`, `n${i}`));
  const { batch } = await upload(files);
  assert.equal(batch.status, "done", batch.error);
  assert.equal(server.files().length, 5000);
  assert.equal(server.commits, 10);
  assert.ok(commitRequests().every((c) => c.ops.length <= 500));
});

test("inline bytes in one commit stay under 8 MiB", async () => {
  const files = Array.from({ length: 300 }, (_, i) => file(`${i}`, Buffer.alloc(60000, i % 251)));
  const { batch } = await upload(files);
  assert.equal(batch.status, "done", batch.error);
  assert.equal(server.commits, 3);
});

test("at most four blocks are on the way at once", async () => {
  server.delay = 100;
  const files = Array.from({ length: 6 }, (_, i) => file(`${i}.bin`, big(i + 1)));
  const { batch } = await upload(files);
  assert.equal(batch.status, "done", batch.error);
  assert.equal(server.mostSending, 4);
});

test("a lost answer to an applied commit does not apply it twice", async () => {
  let drops = 1;
  server.fault = (r) => (r.route === "/commits" && drops-- > 0 ? "drop" : null);
  const { batch } = await upload([file("a.txt", "one")]);
  assert.equal(batch.status, "done", batch.error);
  assert.deepEqual(server.files(), ["a.txt"]);
  const [first, second] = commitRequests();
  assert.equal(first.key, second.key);
  assert.equal(server.seq, 1);
});

test("retry after every answer was lost reuses the key", async () => {
  server.fault = (r) => (r.route === "/commits" ? "drop" : null);
  const { uploader, batch } = await upload([file("a.txt", "one")]);
  assert.equal(batch.status, "failed");
  assert.match(batch.error, /Cannot reach the server/);
  server.fault = () => null;
  uploader.retry(batch.id);
  await settled(uploader, batch);
  assert.equal(batch.status, "done", batch.error);
  assert.equal(server.seq, 1);
  assert.equal(new Set(commitRequests().map((c) => c.key)).size, 1);
  assert.deepEqual(batch.results.map((r) => r.outcome), ["added"]);
});

test("503s on blocks and commits are retried", async () => {
  const left = { put: 4, commit: 2 };
  server.fault = (r) => {
    if (r.method === "PUT" && left.put-- > 0) return "503";
    if (r.route === "/commits" && left.commit-- > 0) return "503";
    return null;
  };
  const { batch } = await upload([file("big.bin", big(1, 1 << 20))]);
  assert.equal(batch.status, "done", batch.error);
  assert.deepEqual(server.files(), ["big.bin"]);
});

test("existing names are asked about once, and each answer does what it says", async () => {
  for (const [answer, expected] of [
    ["replace", { "a.txt": "new a", "b.txt": "new b" }],
    ["keep", { "a.txt": "old a", "b.txt": "old b", "a 2.txt": "new a", "b 2.txt": "new b" }],
    ["skip", { "a.txt": "old a", "b.txt": "old b" }],
  ]) {
    server = new FakeServer();
    globalThis.fetch = server.fetch;
    server.write("a.txt", "old a");
    server.write("b.txt", "old b");
    server.write("same.txt", "same");
    const asked = [];
    const { batch } = await upload([file("a.txt", "new a"), file("b.txt", "new b"), file("same.txt", "same"), file("c.txt", "c")], {
      onExists: async (items) => {
        asked.push(items.map((i) => i.path));
        return answer;
      },
    });
    assert.equal(batch.status, "done", batch.error);
    assert.deepEqual(asked, [["a.txt", "b.txt"]], answer);
    for (const [path, text] of Object.entries(expected)) assert.equal(server.text(path), text, `${answer} ${path}`);
    assert.equal(server.files().length, Object.keys(expected).length + 2, answer);
    assert.equal(batch.results.find((r) => r.path === "same.txt").outcome, "unchanged");
  }
});

test("replace never overwrites a change made while the question was open", async () => {
  server.write("a.txt", "old");
  const { batch } = await upload([file("a.txt", "mine")], {
    onExists: async () => {
      server.write("a.txt", "theirs");
      return "replace";
    },
  });
  assert.equal(batch.status, "done", batch.error);
  assert.equal(server.text("a.txt"), "theirs");
  assert.equal(server.text("a (conflict me today).txt"), "mine");
  assert.equal(batch.results[0].outcome, "copied");
});

test("a name taken between listing and commit does not stop the others", async () => {
  let raced = false;
  server.fault = (r) => {
    if (r.route === "/commits" && !raced) {
      raced = true;
      server.write("b.txt", "theirs");
    }
    return null;
  };
  const { batch } = await upload([file("a.txt", "a"), file("b.txt", "mine"), file("c.txt", "c")], {
    onExists: async () => "keep",
  });
  assert.equal(batch.status, "done", batch.error);
  assert.deepEqual(server.files(), ["a.txt", "b 2.txt", "b.txt", "c.txt"]);
  assert.equal(server.text("b.txt"), "theirs");
  const mine = commitRequests().filter((c) => !c.key.startsWith("other"));
  assert.notEqual(mine[0].key, mine[1].key);
});

test("a name taken during the upload is part of the question", async () => {
  server.write("a.txt", "old");
  let commits = 0;
  server.fault = (r) => {
    if (r.route === "/commits" && ++commits === 1) server.write("b.txt", "theirs");
    return null;
  };
  const asked = [];
  const { batch } = await upload([file("a.txt", "mine a"), file("b.txt", "mine b")], {
    onExists: async (items) => {
      asked.push(items.map((item) => item.path).sort());
      return "replace";
    },
  });
  assert.equal(batch.status, "done", batch.error);
  assert.deepEqual(asked, [["a.txt", "b.txt"]]);
  assert.equal(server.text("b.txt"), "mine b");
});

test("names that differ only in case are kept apart, and folders reuse their case", async () => {
  server.write("Photos/x.txt", "x");
  const { batch } = await upload([file("photos/a.txt", "1"), file("photos/A.txt", "2")]);
  assert.equal(batch.status, "done", batch.error);
  assert.deepEqual(server.files(), ["Photos/A 2.txt", "Photos/a.txt", "Photos/x.txt"]);
  assert.deepEqual(batch.files.map((item) => item.path), ["Photos/a.txt", "Photos/A 2.txt"]);
});

test("a refused name fails alone", async () => {
  const { batch } = await upload([file("a", "1"), file("bad", "2"), file("c", "3")]);
  assert.equal(batch.status, "failed");
  assert.match(batch.error, /bad: That name cannot be stored/);
  assert.deepEqual(server.files(), ["a", "c"]);
});

test("a file that changes while being read fails alone", async () => {
  const shrunk = { size: 10, lastModified: 0, slice: () => new Blob(["ab"]) };
  const gone = {
    size: 5 << 20,
    lastModified: 0,
    slice: () => ({ arrayBuffer: () => Promise.reject(new DOMException("gone", "NotReadableError")) }),
  };
  const { batch } = await upload([{ path: "shrunk", file: shrunk }, { path: "gone", file: gone }, file("ok", "ok")]);
  assert.equal(batch.status, "failed");
  assert.deepEqual(server.files(), ["ok"]);
  assert.match(batch.files[0].error, /changed/);
  assert.match(batch.files[1].error, /could not be read/);
});

test("cancel midway, then retry sends only the missing blocks", async () => {
  const data = big(3, 40 << 20);
  const uploader = new Uploader(openDrive("d1"));
  let batch;
  server.fault = (r) => {
    if (r.method === "PUT" && server.puts.length >= 3) uploader.cancel(batch.id);
    return null;
  };
  batch = uploader.add("", { files: [file("big.bin", data)] });
  await settled(uploader, batch);
  assert.equal(batch.status, "cancelled");
  await new Promise((resolve) => setTimeout(resolve, 100));
  assert.equal(server.commits, 0);
  const before = server.puts.length;
  assert.ok(before < 10);

  server.fault = () => null;
  uploader.retry(batch.id);
  await settled(uploader, batch);
  assert.equal(batch.status, "done", batch.error);
  assert.equal(server.puts.length, 10);
  assert.equal(new Set(server.puts).size, 10);
  assert.equal(batch.bytesDone, data.length);
});

test("a batch that lost the server resumes where it stopped", async () => {
  const data = big(5, 20 << 20);
  let sent = 0;
  server.fault = (r) => (r.method === "PUT" && ++sent > 2 ? "offline" : null);
  const { uploader, batch } = await upload([file("big.bin", data)]);
  assert.equal(batch.status, "failed");
  server.fault = () => null;
  uploader.retry(batch.id);
  await settled(uploader, batch);
  assert.equal(batch.status, "done", batch.error);
  assert.equal(new Set(server.puts).size, server.puts.length);
  assert.equal(server.find("big.bin").size, data.length);
});

test("blocks the server lost are sent again", async () => {
  let dropped = false;
  server.fault = (r) => {
    if (r.route === "/commits" && !dropped) {
      dropped = true;
      server.blocks.clear();
    }
    return null;
  };
  const { batch } = await upload([file("big.bin", big(9, 1 << 20))]);
  assert.equal(batch.status, "done", batch.error);
  assert.equal(server.puts.length, 2);
});

test("cancel while waiting for an answer", async () => {
  server.write("a", "old");
  const uploader = new Uploader(openDrive("d1"), { onExists: () => new Promise(() => {}) });
  const batch = uploader.add("", { files: [file("a", "new")] });
  const next = uploader.add("", { files: [file("b", "b")] });
  await new Promise((resolve) => setTimeout(resolve, 20));
  assert.equal(next.status, "waiting");
  uploader.cancel(batch.id);
  await settled(uploader, next);
  assert.equal(next.status, "done");
  assert.equal(server.text("a"), "old");
});

/** Moves a folder and what is in it, as another client would. */
function moveFolder(from, to) {
  for (const [id, entry] of server.entries) {
    if (entry.path === from) server.entries.set(id, { ...entry, path: to, name: to.split("/").at(-1) });
    else if (entry.path.startsWith(`${from}/`)) server.entries.set(id, { ...entry, path: to + entry.path.slice(from.length) });
  }
}

for (const [path, listing] of [["late.txt", "trip"], ["sub/late.txt", "trip/sub"]]) {
  test(`matching bytes in a replacement folder do not finish an upload of ${path}`, async () => {
    server.write("trip/sub/first", "original");
    const chosen = server.find("trip");
    const parent = server.find(listing);
    let replacement;
    server.fault = ({ route, query }) => {
      if (route !== "/entries" || query.get("folder") !== listing || replacement) return;
      moveFolder("trip", "holiday");
      server.write(`trip/${path}`, "same");
      replacement = server.find(`trip/${path}`);
    };
    const uploader = new Uploader(openDrive("d1"));
    const batch = uploader.add("trip", { files: [file(path, "same")] }, chosen.id);
    await settled(uploader, batch);
    assert.ok(replacement);
    assert.equal(batch.status, "done", batch.error);
    assert.equal(batch.folder, "holiday");
    assert.equal(server.find("holiday").id, chosen.id);
    assert.equal(server.find(`holiday/${path}`).parent, parent.id);
    assert.equal(server.text(`holiday/${path}`), "same");
    assert.equal(server.find(`trip/${path}`).id, replacement.id);
    assert.equal(server.text(`trip/${path}`), "same");
    assert.deepEqual(batch.results.map((r) => [r.path, r.outcome]), [[`holiday/${path}`, "added"]]);
  });
}

test("matching bytes in a replacement do not hide a trashed destination", async () => {
  server.write("trip/first", "original");
  const chosen = server.find("trip");
  server.fault = ({ route, query }) => {
    if (route !== "/entries" || query.get("folder") !== "trip" || !server.entries.has(chosen.id)) return;
    server.entries.clear();
    server.write("trip/late.txt", "same");
  };
  const uploader = new Uploader(openDrive("d1"));
  const batch = uploader.add("trip", { files: [file("late.txt", "same")] }, chosen.id);
  await settled(uploader, batch);
  assert.equal(batch.status, "failed");
  assert.match(batch.error, /trip was moved to the trash/);
  assert.deepEqual(batch.results, []);
  assert.notEqual(server.find("trip").id, chosen.id);
  assert.equal(server.text("trip/late.txt"), "same");
  assert.deepEqual(commitRequests(), []);
});

test("a late listing of matching bytes cannot complete a transfer into the trash", async () => {
  server.write("trip/late.txt", "same");
  const chosen = server.find("trip");
  const drive = openDrive("d1");
  const list = drive.listAll;
  drive.listAll = async (...args) => {
    const old = await list(...args);
    server.entries.clear();
    server.write("trip/late.txt", "same");
    return old;
  };
  const uploader = new Uploader(drive);
  const batch = uploader.add("trip", { files: [file("late.txt", "same")] }, chosen.id);
  await settled(uploader, batch);
  assert.equal(batch.status, "failed");
  assert.match(batch.error, /trip was moved to the trash/);
  assert.deepEqual(batch.results, []);
  assert.deepEqual(commitRequests(), []);
  drive.listAll = list;
  server.entries.set(chosen.id, { ...chosen, path: "holiday", name: "holiday" });
  uploader.retry(batch.id);
  await settled(uploader, batch);
  assert.equal(batch.status, "done", batch.error);
  assert.equal(server.text("holiday/late.txt"), "same");
  assert.equal(server.find("holiday/late.txt").parent, chosen.id);
  assert.notEqual(server.find("trip/late.txt").parent, chosen.id);
});

test("retry after a failed final check leaves an earlier arrival and subsequent edits alone", async () => {
  server.write("trip/same.txt", "same");
  const folder = server.find("trip");
  let unavailable = true;
  server.fault = ({ route, query }) => {
    if (unavailable && route === "/stat" && query.get("id") === folder.id && server.find("trip/fresh.txt")) return "offline";
  };
  const uploader = new Uploader(openDrive("d1"));
  const batch = uploader.add("trip", { files: [file("same.txt", "same"), file("fresh.txt", "first")] }, folder.id);
  await settled(uploader, batch);
  assert.equal(batch.status, "failed");
  assert.deepEqual(batch.results.map((result) => result.path), ["trip/fresh.txt"]);
  assert.equal(server.text("trip/fresh.txt"), "first");
  server.write("trip/fresh.txt", "a later edit");
  moveFolder("trip", "holiday");
  unavailable = false;
  uploader.retry(batch.id);
  await settled(uploader, batch);
  assert.equal(batch.status, "done", batch.error);
  assert.equal(server.text("holiday/fresh.txt"), "a later edit");
  assert.equal(server.text("holiday/same.txt"), "same");
  assert.deepEqual(batch.results.map((result) => result.outcome), ["added", "unchanged"]);
  assert.equal(commitRequests().length, 1);
});

test("matching bytes in the chosen folder need only one final check for the batch and no commit", async () => {
  const files = ["one", "two", "three"];
  for (const path of files) server.write(`trip/${path}`, "same");
  const uploader = new Uploader(openDrive("d1"));
  const batch = uploader.add("trip", { files: files.map((path) => file(path, "same")) }, server.find("trip").id);
  await settled(uploader, batch);
  assert.equal(batch.status, "done", batch.error);
  assert.deepEqual(batch.results.map((r) => r.outcome), files.map(() => "unchanged"));
  assert.equal(server.requests.filter((r) => r.route === "/stat" && r.query.has("id")).length, 2);
  assert.deepEqual(commitRequests(), []);
});

test("files follow a folder that is renamed while they are on their way", async () => {
  server.write("trip/first", "1");
  const uploader = new Uploader(openDrive("d1"));
  server.fault = ({ method, route }) => {
    if (method === "PUT" && route.startsWith("/blocks/") && server.find("trip")) moveFolder("trip", "holiday");
  };
  const batch = uploader.add("trip", { files: [file("big", "x".repeat(100_000)), file("sub/small", "s")], folders: ["sub", "empty"] });
  await settled(uploader, batch);
  assert.equal(batch.status, "done", batch.error);
  assert.equal(batch.folder, "holiday");
  assert.equal(server.find("trip"), undefined);
  assert.equal(server.text("holiday/sub/small"), "s");
  assert.ok(server.find("holiday/big") && server.find("holiday/empty"));
});

for (const [name, arrived] of [["had arrived", true], ["had not arrived", false]]) {
  test(`a folder renamed as a commit's answer is lost is not made again, and the commit ${name}`, async () => {
    server.write("trip/first", "1");
    let lost = false;
    server.fault = async ({ route, body }) => {
      if (route !== "/commits" || lost) return;
      lost = true;
      if (arrived) server.commit(body);
      moveFolder("trip", "holiday");
      return "offline";
    };
    const { batch } = await upload([file("a", "a"), file("sub/b", "b")], { folder: "trip" });
    assert.equal(batch.status, "done", batch.error);
    assert.equal(server.find("trip"), undefined);
    assert.deepEqual(server.files(), ["holiday/a", "holiday/first", "holiday/sub/b"]);
    assert.equal(server.text("holiday/sub/b"), "b");
  });
}

test("a folder that went to the trash is not made again", async () => {
  server.write("trip/first", "1");
  const uploader = new Uploader(openDrive("d1"));
  server.fault = ({ method, route }) => {
    if (method === "PUT" && route.startsWith("/blocks/")) server.entries.clear();
  };
  const batch = uploader.add("trip", { files: [file("big", "x".repeat(100_000))] });
  await settled(uploader, batch);
  assert.equal(batch.status, "failed");
  assert.match(batch.error, /trip was moved to the trash/);
  assert.equal(server.entries.size, 0);
});

const trashTrip = () => {
  for (const [id, entry] of server.entries) if (entry.path === "trip" || entry.path.startsWith("trip/")) server.entries.delete(id);
};
const pathLookups = () => server.requests.filter((r) => r.route === "/stat" && r.query.has("path")).length;

for (const [name, change, status, left] of [
  ["renamed", () => moveFolder("trip", "holiday"), "done", ["big", "holiday/a", "holiday/first", "holiday/sub/b"]],
  ["renamed and its name taken", () => { moveFolder("trip", "holiday"); server.write("trip/other", "2"); }, "done", ["big", "holiday/a", "holiday/first", "holiday/sub/b", "trip/other"]],
  ["trashed", trashTrip, "failed", ["big"]],
  ["replaced", () => { trashTrip(); server.write("trip/other", "2"); }, "failed", ["big", "trip/other"]],
]) {
  test(`files waiting behind another upload stay with their folder when it is ${name}`, async () => {
    server.write("trip/first", "1");
    const { id } = server.find("trip");
    const sending = Promise.withResolvers();
    server.fault = async ({ method }) => {
      if (method === "PUT") await sending.promise;
    };
    const uploader = new Uploader(openDrive("d1"));
    uploader.add("", { files: [file("big", "x".repeat(100_000))] });
    const batch = uploader.add("trip", { files: [file("a", "one"), file("sub/b", "two")] }, id);
    await new Promise(setImmediate);
    assert.equal(batch.status, "waiting");
    change();
    sending.resolve();
    await settled(uploader, batch);
    assert.equal(batch.status, status, batch.error);
    assert.deepEqual(server.files(), left);
    assert.equal(pathLookups(), 0);
    if (status === "failed") assert.match(batch.error, /trip was moved to the trash/);
    else assert.equal(batch.folder, "holiday");
  });
}

test("a folder known only by its path is looked up as the files are chosen", async () => {
  server.write("trip/first", "1");
  const sending = Promise.withResolvers();
  server.fault = async ({ method }) => {
    if (method === "PUT") await sending.promise;
  };
  const uploader = new Uploader(openDrive("d1"));
  const store = { api: openDrive("d1"), uploads: uploader };
  uploader.add("", { files: [file("big", "x".repeat(100_000))] });
  await uploadTo(store, "trip", [new File(["one"], "a")]);
  assert.equal(pathLookups(), 1);
  moveFolder("trip", "holiday");
  sending.resolve();
  await settled(uploader, uploader.batches[1]);
  assert.deepEqual(server.files(), ["big", "holiday/a", "holiday/first"]);
  assert.equal(pathLookups(), 1);
});

for (const [name, fault] of [["finds nothing", null], ["fails", "offline"]]) {
  test(`nothing is queued when the lookup of a chosen folder ${name}`, async (t) => {
    // There is no page here to show the message on, so asking for one is what fails.
    globalThis.document = { getElementById: () => { throw new Error("said why"); } };
    t.after(() => delete globalThis.document);
    server.fault = () => fault;
    const uploader = new Uploader(openDrive("d1"));
    await assert.rejects(uploadTo({ api: openDrive("d1"), uploads: uploader }, "trip", [new File(["one"], "a")]), /said why/);
    assert.deepEqual(uploader.batches, []);
    assert.equal(server.commits, 0);
  });
}

for (const [name, change, status, left] of [
  ["renamed", () => moveFolder("trip", "holiday"), "done", ["holiday/a", "holiday/first", "holiday/sub/b"]],
  ["renamed and its name taken", () => { moveFolder("trip", "holiday"); server.write("trip/other", "2"); }, "done", ["holiday/a", "holiday/first", "holiday/sub/b", "trip/other"]],
  ["trashed", trashTrip, "failed", []],
  ["replaced", () => { trashTrip(); server.write("trip/other", "2"); }, "failed", ["trip/other"]],
]) {
  test(`a folder ${name} between the last look and the commit gets no files at its old place`, async () => {
    server.write("trip/first", "1");
    const { id } = server.find("trip");
    let changed = false;
    server.fault = ({ route }) => {
      if (route !== "/commits" || changed) return;
      changed = true;
      change();
    };
    const uploader = new Uploader(openDrive("d1"));
    const batch = uploader.add("trip", { files: [file("a", "one"), file("sub/b", "two")] }, id);
    await settled(uploader, batch);
    assert.equal(batch.status, status, batch.error);
    assert.deepEqual(server.files(), left);
    if (status === "failed") assert.match(batch.error, /trip was moved to the trash/);
    else assert.deepEqual(batch.results.map((result) => result.outcome), ["added", "added"]);
  });
}

test("every commit of a batch expects the folder, and the top is not expected", async () => {
  server.write("trip/first", "1");
  const many = Array.from({ length: 501 }, (_, i) => file(`${i}`, "x"));
  const { batch } = await upload(many, { folder: "trip" });
  assert.equal(batch.status, "done", batch.error);
  assert.equal(batch.results.length, 501);
  const { id } = server.find("trip");
  assert.deepEqual(commitRequests().map(({ ops }) => [ops.length, ops[0]]), [501, 2].map((n) => [n, { kind: "expect", id, path: "trip" }]));
  server.requests = [];
  await upload([file("top", "x")]);
  assert.deepEqual(commitRequests().map(({ ops }) => ops.map((op) => op.kind)), [["put"]]);
});

test("a refused name is found behind the expected folder", async () => {
  server.write("trip/first", "1");
  const { batch } = await upload([file("a", "1"), file("bad", "2"), file("c", "3")], { folder: "trip" });
  assert.equal(batch.status, "failed");
  assert.match(batch.error, /bad: That name cannot be stored/);
  assert.deepEqual(server.files(), ["trip/a", "trip/c", "trip/first"]);
});

test("a server that cannot check the folder gets no files", async () => {
  server.write("trip/first", "1");
  server.expects = false;
  const { batch } = await upload([file("a", "1")], { folder: "trip" });
  assert.equal(batch.status, "failed");
  assert.match(batch.error, /Reload the page/);
  assert.deepEqual(server.files(), ["trip/first"]);
});

test("a commit sent again is the same, also when its folder has another rev by then", async () => {
  server.write("trip/first", "1");
  let lost = false;
  server.fault = ({ route, body }) => {
    if (route !== "/commits" || lost) return;
    lost = true;
    server.commit(body);
    const trip = server.find("trip");
    server.entries.set(trip.id, { ...trip, rev: ++server.seq });
    return "offline";
  };
  const { batch } = await upload([file("a", "1")], { folder: "trip" });
  assert.equal(batch.status, "done", batch.error);
  const [one, two] = commitRequests();
  assert.deepEqual(one, two);
  assert.deepEqual(server.files(), ["trip/a", "trip/first"]);
});

test("the Mac app hears how many files are still on their way", async (t) => {
  const heard = [];
  let broken = false;
  globalThis.window = { webkit: { messageHandlers: { bonito: { postMessage: (message) => {
    heard.push(message);
    if (broken) throw new Error("gone");
  } } } } };
  t.after(() => delete globalThis.window);
  const run = async (files) => {
    const uploader = new Uploader(openDrive("d1"), { schedule: (fn) => fn() });
    reportUploads(uploader);
    reportUploads(uploader);
    const batch = uploader.add("", { files });
    await settled(uploader, batch);
    return batch;
  };
  await run([file("a", "a"), file("b", "b")]);
  assert.deepEqual(heard, [{ uploads: 2 }, { uploads: 1 }, { uploads: 0 }]);
  heard.length = 0;
  broken = true;
  assert.equal((await run([file("c", "c")])).status, "done");
  assert.deepEqual(heard, [{ uploads: 1 }, { uploads: 0 }]);
  delete globalThis.window;
  assert.equal((await run([file("d", "d")])).status, "done");
});

test("the summary does not call everything done", () => {
  const of = (...outcomes) => summary(outcomes.map((outcome) => ({ outcome })));
  assert.equal(of("added", "replaced"), "Done");
  assert.equal(of("skipped"), "Skipped");
  assert.equal(of("added", "skipped", "skipped"), "Done. 2 skipped");
  assert.match(of("copied"), /^Done\. One file changed here at the same time, so yours is beside it as a conflict copy$/);
});

test("progress is reported no more often than the schedule allows", async () => {
  const scheduled = [];
  let calls = 0;
  const uploader = new Uploader(openDrive("d1"), { onChange: () => calls++, schedule: (fn) => scheduled.push(fn) });
  const batch = uploader.add("", { files: Array.from({ length: 50 }, (_, i) => file(`${i}`, "x")) });
  await settled(uploader, batch);
  assert.equal(scheduled.length, 1);
  scheduled.shift()();
  assert.equal(calls, 1);
});

test("collect walks dropped folders past 100 entries and leaves local files", async () => {
  const fileEntry = (name) => ({ name, isFile: true, file: (ok) => ok(new File(["x"], name)) });
  const dirEntry = (name, children) => ({
    name,
    isFile: false,
    createReader() {
      let at = 0;
      return { readEntries: (ok) => setImmediate(() => ok(children.slice(at, (at += 100)))) };
    },
  });
  const many = Array.from({ length: 250 }, (_, i) => fileEntry(`${i}.txt`));
  const root = dirEntry("proj", [...many, dirEntry("node_modules", [fileEntry("x.js")]), fileEntry(".env"), dirEntry("empty", [])]);
  let live = true;
  const item = (entry) => ({ kind: "file", webkitGetAsEntry: () => (live ? entry : null) });
  const items = [item(root), item(fileEntry("loose.txt"))];
  const promise = collect(items);
  live = false;
  const got = await promise;
  assert.equal(got.files.length, 251);
  assert.deepEqual(got.folders, ["proj", "proj/empty"]);
  assert.deepEqual(got.left, ["proj/node_modules", "proj/.env"]);
});

test("collect takes a file list", async () => {
  const picked = (path) => Object.assign(new File(["x"], path.split("/").at(-1)), { path });
  const nested = new File(["x"], "b.txt");
  Object.defineProperty(nested, "webkitRelativePath", { value: "dir/sub/b.txt" });
  const skipped = new File(["x"], "HEAD");
  Object.defineProperty(skipped, "webkitRelativePath", { value: "dir/.git/HEAD" });
  const got = await collect([picked("a.txt"), nested, skipped]);
  assert.deepEqual(got.files.map((f) => f.path), ["a.txt", "dir/sub/b.txt"]);
  assert.deepEqual(got.folders, ["dir", "dir/sub"]);
  assert.deepEqual(got.left, ["dir/.git"]);
});

for (const answer of ["keep", "replace"]) {
  test(`an answer of ${answer} holds when the folder is renamed at commit time`, async () => {
    server.write("trip/a", "old");
    const { id } = server.find("trip");
    let changed = false;
    server.fault = ({ route }) => {
      if (route !== "/commits" || changed) return;
      changed = true;
      moveFolder("trip", "holiday");
    };
    let asked = 0;
    const uploader = new Uploader(openDrive("d1"), { onExists: async () => (asked++, answer) });
    const batch = uploader.add("trip", { files: [file("a", "new")] }, id);
    await settled(uploader, batch);
    assert.equal(batch.status, "done", batch.error);
    assert.equal(asked, 1);
    const [{ path, outcome }] = batch.results;
    assert.equal(outcome, answer === "keep" ? "kept" : "replaced");
    assert.equal(path === "holiday/a", answer === "replace");
    assert.deepEqual(server.files(), [...new Set(["holiday/a", path])].sort());
    assert.equal(server.text(path), "new");
    if (answer === "keep") assert.equal(server.text("holiday/a"), "old");
  });
}

for (const [code, status] of [["too_large", 413], ["held", 409]]) {
  test(`a ${code} refusal at the expected folder is not blamed on a file`, async () => {
    server.write("trip/first", "1");
    const { id } = server.find("trip");
    const commit = server.commit;
    server.commit = () => server.refuse(status, { code, message: "Not this commit.", op: 0 });
    const uploader = new Uploader(openDrive("d1"));
    const batch = uploader.add("trip", { files: [file("a", "one"), file("b", "two")] }, id);
    await settled(uploader, batch);
    assert.equal(batch.status, "failed");
    assert.equal(batch.error, "Not this commit.");
    assert.deepEqual(batch.results, []);
    assert.deepEqual(batch.files.map((f) => f.status), ["waiting", "waiting"]);
    assert.equal(commitRequests().length, 1);
    server.commit = commit;
    uploader.retry(batch.id);
    await settled(uploader, batch);
    assert.equal(batch.status, "done", batch.error);
    assert.deepEqual(server.files(), ["trip/a", "trip/b", "trip/first"]);
  });
}

test("a folder renamed at every commit ends in an error, and a later retry works", async () => {
  server.write("trip/first", "1");
  const { id } = server.find("trip");
  let renames = 0;
  server.fault = ({ route }) => {
    // The bound only keeps a client that never gives up from hanging the test.
    if (route === "/commits" && renames < 100) moveFolder(server.entries.get(id).path, `trip ${++renames}`);
  };
  const uploader = new Uploader(openDrive("d1"));
  const batch = uploader.add("trip", { files: [file("a", "one")] }, id);
  await settled(uploader, batch);
  assert.equal(batch.status, "failed");
  assert.match(batch.error, /keeps changing/);
  assert.equal(renames, 21);
  assert.deepEqual(server.files(), [`trip ${renames}/first`]);
  server.fault = () => null;
  uploader.retry(batch.id);
  await settled(uploader, batch);
  assert.equal(batch.status, "done", batch.error);
  assert.deepEqual(server.files(), [`trip ${renames}/a`, `trip ${renames}/first`]);
});

test("a held upload that was approved is not sent twice by a retry", async () => {
  server.write("trip/first", "1");
  const { id } = server.find("trip");
  const commit = server.commit;
  let waiting;
  server.commit = (body) => {
    waiting = body;
    return server.refuse(409, { code: "held", message: "A person has to approve this." });
  };
  const uploader = new Uploader(openDrive("d1"));
  const batch = uploader.add("trip", { files: [file("a", "one")] }, id);
  await settled(uploader, batch);
  assert.equal(batch.status, "failed");
  server.commit = commit;
  server.commit(waiting);
  server.requests = [];
  uploader.retry(batch.id);
  await settled(uploader, batch);
  assert.equal(batch.status, "done", batch.error);
  assert.deepEqual(batch.results.map((r) => r.outcome), ["unchanged"]);
  assert.deepEqual(commitRequests(), []);
  assert.deepEqual(server.files(), ["trip/a", "trip/first"]);
});

test("a new folder is made without an expect, and expected once it is there", async () => {
  const many = Array.from({ length: 501 }, (_, i) => file(`${i}`, "x"));
  const { batch } = await upload(many, { folder: "new/place" });
  assert.equal(batch.status, "done", batch.error);
  const [one, two] = commitRequests();
  assert.deepEqual([...new Set(one.ops.map((op) => op.kind))], ["put"]);
  assert.deepEqual(two.ops[0], { kind: "expect", id: server.find("new/place").id, path: "new/place" });
  assert.equal(server.files().length, 501);
});

test("a name that is taken is still asked about before it is sent when the folder is renamed at commit time", async () => {
  server.write("trip/a", "old");
  const { id } = server.find("trip");
  let changed = false;
  server.fault = ({ route }) => {
    if (route !== "/commits" || changed) return;
    changed = true;
    moveFolder("trip", "holiday");
  };
  const asked = [];
  const uploader = new Uploader(openDrive("d1"), { onExists: async (items) => (asked.push(...items.map((item) => item.path)), "skip") });
  const batch = uploader.add("trip", { files: [file("a", "new"), file("b", "two")] }, id);
  await settled(uploader, batch);
  assert.equal(batch.status, "done", batch.error);
  assert.deepEqual(asked, ["holiday/a"]);
  assert.deepEqual(commitRequests().map(({ ops }) => ops.slice(1).map((op) => op.path)), [["trip/b"], ["holiday/b"]]);
  assert.equal(server.text("holiday/a"), "old");
});
