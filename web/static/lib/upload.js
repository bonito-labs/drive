import { BLOCK_SIZE, MAX_INLINE, MAX_OPS as MAX_COMMIT_OPS, backoff, isTransient, newKey, request, toBase64 } from "./api.js";
import { isLocal } from "./kinds.js";
import { checkName, foldName, freeNameBy } from "./ops.js";
import { contentID, sha256Hex } from "./sha256.js";

const MAX_SENDING = 4;
const MAX_COMPLETED = 20;
const MAX_OPS = 500;
const MAX_INLINE_BYTES = 8 << 20;
const COMMIT_BLOCK_BYTES = 16 << 20;
const BLOCK_RETRIES = 4;
const COMMIT_RETRIES = 4;
const MAX_REPLANS = 20;
const FILE_CODES = new Set(["exists", "stale", "bad_name", "invalid", "too_large", "not_found"]);

const folderOf = (path) => path.slice(0, Math.max(0, path.lastIndexOf("/")));
const nameOf = (path) => path.slice(path.lastIndexOf("/") + 1);
const join = (folder, name) => (folder && name ? `${folder}/${name}` : folder || name);
const foldPath = (path) => path.split("/").map(foldName).join("/");

class FileProblem extends Error {}

function expectedFolders(items) {
  const folders = new Map();
  for (const { within } of items) {
    if (within) folders.set(`${within.id}/${within.path}`, within);
  }
  return [...folders.values()];
}

class ChangedFolder extends Error {
  constructor({ id, path }) {
    super(`The folder ${path} was moved or replaced meanwhile. Put it back to keep the files together, or try again to use the one that is there now.`);
    this.folder = { id, path };
  }
}

/** What became of the files of a finished batch, in a few words. */
export function summary(results) {
  const files = (outcome) => results.filter((result) => result.outcome === outcome).length;
  const skipped = files("skipped"), copied = files("copied");
  if (skipped && skipped === results.length) return "Skipped";
  return ["Done", skipped && `${skipped} skipped`,
    copied && `${copied === 1 ? "One file" : `${copied} files`} changed here at the same time, so yours ${copied === 1 ? "is" : "are"} beside it as a conflict copy`].filter(Boolean).join(". ");
}

function walkEntry(entry, path, out) {
  if (isLocal(path)) {
    out.left.push(path);
    return Promise.resolve();
  }
  if (entry.isFile) {
    return new Promise((resolve) => {
      entry.file(
        (file) => resolve(out.files.push({ path, file })),
        () => resolve(out.unreadable.push(path)),
      );
    });
  }
  out.folders.push(path);
  return walkFolder(entry.createReader(), path, out);
}

async function walkFolder(reader, path, out) {
  for (;;) {
    let batch;
    try {
      batch = await new Promise((resolve, reject) => reader.readEntries(resolve, reject));
    } catch {
      out.unreadable.push(path);
      return;
    }
    if (!batch.length) return;
    for (const child of batch) await walkEntry(child, `${path}/${child.name}`, out);
  }
}

/**
 * @param {DataTransferItemList|FileList|File[]} source what was dropped or picked
 * @returns {Promise<{files: {path: string, file: File}[], folders: string[], left: string[], unreadable: string[]}>}
 *   left stays on the computer by rule; unreadable could not be opened.
 */
export async function collect(source) {
  // The browser empties a drop list after the first await, so take every entry now.
  const taken = Array.from(source, (item) => {
    if (typeof item.slice === "function") return { file: item };
    if (item.kind && item.kind !== "file") return {};
    const entry = item.webkitGetAsEntry?.();
    return entry ? { entry } : { file: item.getAsFile?.() };
  });
  const out = { files: [], folders: [], left: [], unreadable: [] };
  const folders = new Set();
  for (const { entry, file } of taken) {
    if (entry) {
      await walkEntry(entry, entry.name, out);
    } else if (file) {
      const path = file.webkitRelativePath || file.name;
      const parts = path.split("/");
      const local = parts.findIndex((_, i) => isLocal(parts.slice(0, i + 1).join("/")));
      if (local >= 0) {
        const kept = parts.slice(0, local + 1).join("/");
        if (!out.left.includes(kept)) out.left.push(kept);
        continue;
      }
      for (let i = 1; i < parts.length; i++) folders.add(parts.slice(0, i).join("/"));
      out.files.push({ path, file });
    }
  }
  for (const folder of folders) out.folders.push(folder);
  return out;
}

async function readRange(file, start, end) {
  let bytes;
  try {
    bytes = new Uint8Array(await file.slice(start, end).arrayBuffer());
  } catch {
    throw new FileProblem("This file changed or could not be read. Add it again.");
  }
  if (bytes.length !== end - start) throw new FileProblem("This file changed while it was being read. Add it again.");
  return bytes;
}

class Slots {
  constructor(free) {
    this.free = free;
    this.waiting = [];
  }

  async take() {
    if (this.free > 0) this.free--;
    else await new Promise((resolve) => this.waiting.push(resolve));
  }

  give() {
    const next = this.waiting.shift();
    if (next) next();
    else this.free++;
  }
}

// Not an animation frame: a hidden window gets none, and the Mac app still has to hear that uploads ended.
const defaultSchedule = (fn) => setTimeout(fn, 100);

/**
 * Sends batches of files, one batch at a time.
 *
 * A batch is {id, folder, folderID, files, bytesTotal, bytesDone, status, error, results}, where status is
 * "waiting", "sending", "done", "failed" or "cancelled" and each of files has {path, size, status, error}.
 * choosing counts files awaiting a decision. retried marks a batch resumed after a failure.
 */
export class Uploader {
  /**
   * @param {object} drive from openDrive
   * @param {{onExists?: (items: {path: string, name: string, size: number, current: object}[], signal: AbortSignal) => Promise<"replace"|"keep"|"skip">,
   *   onChange?: (batches: object[]) => void, beforeSend?: (signal: AbortSignal) => Promise<void>, schedule?: (fn: () => void) => void}} [options]
   *   Without onExists both files are kept.
   */
  constructor(drive, { onExists, onChange, beforeSend, schedule = defaultSchedule } = {}) {
    this.drive = drive;
    this.onExists = onExists;
    this.beforeSend = beforeSend;
    this.schedule = schedule;
    this.batches = [];
    this.listeners = new Set(onChange ? [onChange] : []);
    this.slots = new Slots(MAX_SENDING);
    this.runs = new Map();
    this.pending = false;
    this.running = false;
    this.closed = false;
    this.nextID = 1;
  }

  /** @returns {() => void} unsubscribe */
  subscribe(listener) {
    this.listeners.add(listener);
    return () => this.listeners.delete(listener);
  }

  changed() {
    if (this.closed || this.pending) return;
    this.pending = true;
    this.schedule(() => {
      this.pending = false;
      for (const listener of this.listeners) listener(this.batches);
    });
  }

  dismiss(through) {
    this.batches = this.batches.filter((batch) => {
      if (batch.id > through || batch.status === "waiting" || batch.status === "sending") return true;
      this.runs.delete(batch.id);
      return false;
    });
    this.changed();
  }

  close() {
    this.closed = true;
    for (const batch of this.batches) {
      if (batch.status === "sending" || batch.status === "waiting") batch.status = "cancelled";
    }
    for (const run of this.runs.values()) run.controller?.abort();
    this.runs.clear();
    this.batches = [];
    for (const listener of this.listeners) listener(this.batches);
    this.listeners.clear();
  }

  /**
   * @param {string} folder where to put them, "" for the top
   * @param {{files: {path: string, file: File}[], folders?: string[]}} collected from collect()
   * @param {string} [folderID] the folder's entry, when it was chosen as one that exists
   * @returns {object|undefined} the batch, unless the account closed while collecting the files
   */
  add(folder, { files, folders = [] }, folderID) {
    if (this.closed) return;
    const batch = {
      id: this.nextID++,
      folder,
      folderID,
      files: files.map(({ path, file }) => ({ path: join(folder, path.normalize("NFC")), size: file.size, status: "waiting", error: "" })),
      bytesTotal: files.reduce((sum, { file }) => sum + file.size, 0),
      bytesDone: 0,
      status: "waiting",
      error: "",
      results: [],
    };
    const items = batch.files.map((shown, i) => ({ shown, source: files[i].file, dest: shown.path, done: 0, replans: 0 }));
    const parents = new Set(items.map((item) => foldPath(folderOf(item.dest))));
    const empty = folders
      .map((path) => join(folder, path.normalize("NFC")))
      .filter((path) => ![...parents].some((parent) => parent === foldPath(path) || parent.startsWith(`${foldPath(path)}/`)))
      .map((path) => ({ mkdir: true, dest: path, replans: 0 }));
    this.runs.set(batch.id, { items: [...items, ...empty], answer: null, unsent: null, scanned: false });
    this.batches.push(batch);
    this.changed();
    this.pump();
    return batch;
  }

  cancel(id) {
    const batch = this.batches.find((b) => b.id === id);
    if (!batch || (batch.status !== "sending" && batch.status !== "waiting")) return;
    batch.status = "cancelled";
    this.runs.get(id).controller?.abort();
    this.changed();
  }

  /** Goes on where a failed or cancelled batch stopped. */
  retry(id, split) {
    const batch = this.batches.find((b) => b.id === id);
    if (!batch || batch.split !== split || (batch.status !== "failed" && batch.status !== "cancelled")) return;
    const run = this.runs.get(id);
    for (const item of run.items) {
      if (split && item.within?.id === split.id && item.within.path === split.path && item.status !== "done") {
        Object.assign(item, { within: undefined, replace: undefined });
      }
      if (item.status !== "failed") continue;
      item.status = undefined;
      item.replans = 0;
      if (item.shown) Object.assign(item.shown, { status: "waiting", error: "" });
    }
    batch.results = batch.results.filter((result) => result.outcome !== "failed");
    batch.split = undefined;
    run.scanned = false;
    run.moved = 0;
    run.answer = null;
    if (batch.status === "failed") batch.retried = true;
    batch.status = "waiting";
    batch.error = "";
    this.changed();
    this.pump();
  }

  async pump() {
    if (this.running) return;
    this.running = true;
    for (let batch; (batch = this.batches.find((b) => b.status === "waiting"));) await this.send(batch);
    this.running = false;
  }

  async send(batch) {
    const run = this.runs.get(batch.id);
    const controller = new AbortController();
    run.controller = controller;
    const { signal } = controller;
    batch.status = "sending";
    this.changed();
    try {
      if (this.beforeSend) await this.beforeSend(signal);
      // A commit whose answer was lost goes again as it was, so it cannot apply twice.
      if (run.unsent) await this.sendCommit(batch, run, run.unsent);
      signal.throwIfAborted();
      await this.locate(batch, run);
      signal.throwIfAborted();
      const { limits } = await this.drive.info(signal);
      for (;;) {
        if (!run.scanned) await this.scan(batch, run, signal);
        await this.pass(batch, run, limits, signal);
        // Ask only when nothing else is left to do, so the question names every file.
        if (run.items.some((item) => !item.status)) continue;
        const held = run.items.filter((item) => item.status === "held");
        if (!held.length) break;
        await this.decide(batch, run, held, signal);
      }
      const failed = batch.results.filter((result) => result.outcome === "failed");
      batch.status = failed.length ? "failed" : "done";
      if (!failed.length) {
        this.runs.delete(batch.id);
        const done = this.batches.filter((b) => b.status === "done");
        if (done.length > MAX_COMPLETED) {
          const oldest = done.find((b) => b !== batch && !b.results.some((result) => result.outcome === "copied")) ?? done[0];
          this.batches.splice(this.batches.indexOf(oldest), 1);
        }
      }
      if (failed.length === 1) batch.error = `${nameOf(failed[0].path)}: ${failed[0].error}`;
      else if (failed.length) batch.error = `${failed.length} items could not be added.`;
    } catch (error) {
      if (!signal.aborted) {
        controller.abort();
        batch.status = "failed";
        // A retry accepts only the folder named in the warning that rendered its button.
        batch.split = error instanceof ChangedFolder ? error.folder : undefined;
        batch.error = error.message;
      }
    }
    this.changed();
  }

  setDone(batch, item, bytes) {
    batch.bytesDone += bytes - item.done;
    item.done = bytes;
    this.changed();
  }

  finish(batch, item, outcome, extra = {}) {
    item.content = undefined;
    item.status = outcome === "failed" ? "failed" : "done";
    if (!item.mkdir) {
      item.shown.status = outcome === "failed" || outcome === "skipped" ? outcome : "done";
      item.shown.error = extra.error ?? "";
      if (outcome !== "failed") {
        item.source = undefined;
        this.setDone(batch, item, item.shown.size);
      }
    }
    batch.results.push({ path: item.dest, outcome, ...extra });
    this.changed();
  }

  fail(batch, item, message) {
    this.finish(batch, item, "failed", { error: message });
  }

  // Looks at what is already there, so existing names are known before anything is sent.
  async scan(batch, run, signal, attempt = 0) {
    const open = run.items.filter((item) => item.status !== "done" && item.status !== "failed");
    const known = new Map();
    const listed = new Set();
    let changed;
    const look = async (folder) => {
      const key = foldPath(folder);
      if (listed.has(key)) return;
      listed.add(key);
      let parent = batch.folderID;
      if (folder !== batch.folder && folder.length > batch.folder.length) {
        const above = folderOf(folder);
        await look(above);
        const found = known.get(key);
        if (!found || found.kind !== "folder") return;
        folder = found.path;
        parent = found.id;
      }
      try {
        const { entries } = await this.drive.listAll({ folder }, { signal });
        // A different folder may have taken this path since we looked it up.
        if (parent && entries.some((entry) => entry.parent !== parent)) {
          changed = { id: parent, path: folder };
          return;
        }
        for (const entry of entries) known.set(foldPath(entry.path), entry);
      } catch (error) {
        if (error.code !== "not_found") throw error;
      }
    };
    const remember = (item, parts) => {
      let within, verified = !item.within;
      for (let i = 1; i < parts.length + (item.mkdir ? 1 : 0); i++) {
        const above = known.get(foldPath(parts.slice(0, i).join("/")));
        if (above?.kind !== "folder") continue;
        parts[i - 1] = above.name;
        if (above.id === item.within?.id && above.path === item.within.path) verified = true;
        within = { kind: "expect", id: above.id, path: above.path };
      }
      // A fuller listing may narrow the check only under the same folder.
      if (verified) item.within = within;
    };
    for (const item of open) {
      await look(folderOf(item.dest));
      if (!changed) continue;
      // Even an interrupted listing can have identified other destinations.
      for (const pending of open) remember(pending, pending.dest.split("/"));
      if (attempt >= MAX_REPLANS) throw new Error("The destination folder keeps changing. Try again.");
      const from = batch.folder;
      await this.locate(batch, run);
      if (changed.id !== batch.folderID) {
        changed.path = batch.folder + changed.path.slice(from.length);
        await this.checkFolder(batch, run, changed, signal);
      }
      return this.scan(batch, run, signal, attempt + 1);
    }

    const claimed = new Set();
    run.taken = new Set([...known.keys()]);
    for (const item of open) {
      const parts = item.dest.split("/");
      const problem = parts.map(checkName).find(Boolean);
      if (problem) {
        this.fail(batch, item, problem);
        continue;
      }
      remember(item, parts);
      item.dest = parts.join("/");
      if (!item.mkdir && claimed.has(foldPath(item.dest))) {
        item.dest = this.freePath(run, item.dest);
        item.renamed = true;
      }
      if (item.shown) item.shown.path = item.dest;
      claimed.add(foldPath(item.dest));
      run.taken.add(foldPath(item.dest));
      item.status = undefined;
      item.current = item.mkdir || item.replace ? undefined : known.get(foldPath(item.dest));
    }
    run.scanned = true;
  }

  freePath(run, path) {
    const folder = folderOf(path);
    const name = freeNameBy(nameOf(path), (candidate) => run.taken.has(foldPath(join(folder, candidate))));
    const free = join(folder, name);
    run.taken.add(foldPath(free));
    return free;
  }

  // Reads, sends and commits everything that is not waiting for an answer.
  async pass(batch, run, limits, signal) {
    const group = { items: [], inline: 0, blocks: 0 };
    const working = new Set();
    const folder = batch.folder;
    const matching = [];
    let commits = Promise.resolve();
    let broken = null;
    const stop = (error) => {
      broken ??= error;
    };
    const check = () => {
      signal.throwIfAborted();
      if (broken) throw broken;
    };
    const flush = () => {
      if (!group.items.length) return commits;
      const items = group.items.splice(0);
      group.inline = group.blocks = 0;
      commits = commits.then(() => {
        check();
        return this.commit(batch, run, items);
      }).catch(stop);
      return commits;
    };
    const ready = async (item) => {
      const inline = item.content?.inline === undefined ? 0 : item.source.size;
      if (group.inline + inline > MAX_INLINE_BYTES) await flush();
      group.items.push(item);
      group.inline += inline;
      group.blocks += item.content?.blocks ? item.content.size : 0;
      if (group.items.length >= MAX_OPS || group.blocks >= COMMIT_BLOCK_BYTES) await flush();
    };

    for (const item of run.items) {
      if (item.status) continue;
      if (signal.aborted || broken) break;
      try {
        if (item.mkdir || (item.content && !item.current)) {
          await ready(item);
          continue;
        }
        if (item.source.size > limits.max_file_size) throw new FileProblem("This file is larger than the server accepts.");
        if (item.current) {
          if (await this.matches(item, signal)) matching.push(item);
          else item.status = "held";
          continue;
        }
        if (item.source.size <= MAX_INLINE) {
          const bytes = await readRange(item.source, 0, item.source.size);
          item.content = { size: bytes.length, inline: toBase64(bytes) };
          await ready(item);
          continue;
        }
        const { sent } = await this.sendBlocks(batch, item, signal, check);
        const task = sent
          .then(() => ready(item))
          .catch((error) => {
            if (error instanceof FileProblem) this.fail(batch, item, error.message);
            else stop(error);
          })
          .finally(() => working.delete(task));
        working.add(task);
      } catch (error) {
        if (!(error instanceof FileProblem)) {
          stop(error);
          break;
        }
        this.fail(batch, item, error.message);
      }
    }
    await Promise.all(working);
    await flush();
    check();
    // A listing can arrive after the folder went to the trash. Keep the inputs until the batch checks again.
    if (matching.length) {
      await this.locate(batch, run);
      check();
      // Matching files have no commit in which to check their destination.
      for (const expected of expectedFolders(matching)) {
        if (folder !== batch.folder) break;
        await this.checkFolder(batch, run, expected, signal);
        check();
      }
      if (folder !== batch.folder) {
        if (matching.some((item) => ++item.replans > MAX_REPLANS)) throw new Error("The destination folder keeps changing. Try again.");
        run.scanned = false;
        return;
      }
      for (const item of matching) this.finish(batch, item, "unchanged", { entry: item.current });
    }
  }

  // Starts every block of a file, at most MAX_SENDING at a time over all files.
  // Resolves once the last one has started; `sent` settles when all have arrived.
  async sendBlocks(batch, item, signal, check) {
    const { size } = item.source;
    const hashes = new Array(Math.ceil(size / BLOCK_SIZE));
    const sending = new Set();
    // For this attempt only, count bytes waiting on each hash. Zero means it has arrived.
    const waiting = new Map();
    let problem = null;
    const send = async (i) => {
      check();
      const start = i * BLOCK_SIZE;
      const bytes = await readRange(item.source, start, Math.min(size, start + BLOCK_SIZE));
      const hash = await sha256Hex(bytes);
      hashes[i] = hash;
      check();
      if (problem) return;
      const pending = waiting.get(hash);
      if (pending > 0) {
        // Release this slot. The first copy will report progress for all of them.
        waiting.set(hash, pending + bytes.length);
        return;
      }
      let done = bytes.length;
      if (pending === undefined) {
        waiting.set(hash, done);
        await this.sendBlock(hash, bytes, signal);
        check();
        done = waiting.get(hash);
        waiting.set(hash, 0);
      }
      this.setDone(batch, item, item.done + done);
    };
    this.setDone(batch, item, 0);
    for (let i = 0; i < hashes.length && !problem; i++) {
      await this.slots.take();
      if (problem || signal.aborted) {
        this.slots.give();
        break;
      }
      const task = send(i)
        .catch((error) => {
          problem ??= error;
        })
        .finally(() => {
          sending.delete(task);
          this.slots.give();
        });
      sending.add(task);
    }
    const sent = Promise.all(sending).then(() => {
      if (problem) throw problem;
      signal.throwIfAborted();
      item.content = { size, blocks: hashes };
    });
    sent.catch(() => {});
    return { sent };
  }

  async sendBlock(hash, bytes, signal) {
    for (let n = 0; ; n++) {
      try {
        const missing = await this.drive.missing([hash], { signal, beforeSend: this.beforeSend });
        if (missing.length) await this.drive.putBlock(hash, bytes, { signal, beforeSend: this.beforeSend });
        return;
      } catch (error) {
        const again = isTransient(error) || error.code === "unavailable" || error.code === "rate_limited";
        if (n >= BLOCK_RETRIES || !again) throw error;
        await backoff(n, signal);
      }
    }
  }

  // A name is taken: the same content needs nothing, anything else needs an answer.
  async matches(item, signal) {
    const { current, source } = item;
    if (current.kind === "file" && current.size === source.size) {
      const hashes = [];
      for (let start = 0; start < source.size; start += BLOCK_SIZE) {
        signal.throwIfAborted();
        hashes.push(await sha256Hex(await readRange(source, start, Math.min(source.size, start + BLOCK_SIZE))));
      }
      return (await contentID(source.size, hashes)) === current.cid;
    }
    return false;
  }

  async decide(batch, run, held, signal) {
    if (!run.answer) {
      const items = held.map((item) => ({ path: item.dest, name: nameOf(item.dest), size: item.source.size, current: item.current }));
      const stopped = new Promise((_, reject) => signal.addEventListener("abort", () => reject(signal.reason), { once: true }));
      const asking = Promise.resolve().then(() => (this.onExists ? this.onExists(items, signal) : "keep"));
      batch.choosing = this.onExists ? held.length : 0;
      this.changed();
      try {
        const answer = await Promise.race([asking.catch(() => "skip"), stopped]);
        run.answer = answer === "replace" || answer === "keep" ? answer : "skip";
      } finally {
        batch.choosing = 0;
        this.changed();
      }
    }
    for (const item of held) {
      item.status = undefined;
      if (run.answer === "skip") {
        this.finish(batch, item, "skipped", { entry: item.current });
      } else if (run.answer === "keep") {
        item.dest = this.freePath(run, item.dest);
        item.shown.path = item.dest;
        item.renamed = true;
        item.current = undefined;
      } else if (item.current.kind !== "file") {
        this.fail(batch, item, "A folder with this name is already there.");
      } else {
        item.dest = item.current.path;
        // Files written together share a revision. Replace applies only to the one we showed.
        item.replace = item.current;
        item.current = undefined;
      }
    }
  }

  op(item) {
    if (item.mkdir) return { kind: "mkdir", path: item.dest, base: 0 };
    const modified = item.source.lastModified;
    return {
      kind: "put",
      path: item.dest,
      base: item.replace?.rev ?? 0,
      content: item.content,
      ...(item.replace?.exec ? { exec: true } : {}),
      ...(Number.isFinite(modified) ? { mod_time: new Date(modified).toISOString() } : {}),
      ...(item.replace ? { id: item.replace.id, on_conflict: "copy" } : {}),
    };
  }

  // The folder may get another name or place while files are on their way. They follow it.
  async locate(batch, run) {
    const { signal } = run.controller;
    signal.throwIfAborted();
    if (!batch.folder) return;
    const unless = (code) => (error) => {
      if (error.code !== code) throw error;
    };
    batch.folderID ??= (await this.drive.stat(batch.folder, signal).catch(unless("not_found")))?.id;
    if (!batch.folderID) return;
    const now = await this.drive.statID(batch.folderID, signal).catch(unless("not_found"));
    batch.inTrash = !now || !!now.deleted;
    if (batch.inTrash) throw new Error(`The folder ${nameOf(batch.folder)} was moved to the trash. Put it back, then try again.`);
    run.expect = now.kind === "folder" ? { kind: "expect", id: now.id, path: now.path } : null;
    if (now.path === batch.folder) return;
    const follow = (path, from, to) => (path === from || path.startsWith(`${from}/`) ? to + path.slice(from.length) : path);
    for (const item of run.items) {
      if (item.status === "done") continue;
      item.dest = follow(item.dest, batch.folder, now.path);
      if (item.shown) item.shown.path = item.dest;
      if (item.current) item.current = { ...item.current, path: follow(item.current.path, batch.folder, now.path) };
      if (item.within) item.within = { ...item.within, path: follow(item.within.path, batch.folder, now.path) };
    }
    run.taken = new Set(Array.from(run.taken ?? [], (path) => follow(path, foldPath(batch.folder), foldPath(now.path))));
    batch.folder = now.path;
  }

  async checkFolder(batch, run, { id, path }, signal) {
    const now = await this.drive.statID(id, signal).catch((error) => {
      if (error.code !== "not_found") throw error;
    });
    if (now && !now.deleted && now.path === path) return;
    // The whole destination may have moved during the check. Rescan at its new path.
    const from = batch.folder;
    await this.locate(batch, run);
    if (batch.folder === from) throw new ChangedFolder({ id, path });
  }

  async commit(batch, run, items) {
    await this.locate(batch, run);
    const first = expectedFolders(items);
    // At 500 distinct folders every item already checks a folder below the chosen one.
    if (run.expect && first.length + items.length < MAX_COMMIT_OPS) first.unshift(run.expect);
    await this.sendCommit(batch, run, { key: newKey(), folder: batch.folder, items, first: first.length, ops: [...first, ...items.map((item) => this.op(item))] });
  }

  // Replay the exact request to recover an answer even after a move. The folder check
  // prevents a first delivery at the old path. Without it we must rescan instead.
  async sendCommit(batch, run, unsent) {
    const { items, ops, key, first } = unsent;
    const { signal } = run.controller;
    run.unsent = unsent;
    let answer;
    for (let n = 0; !answer; n++) {
      signal.throwIfAborted();
      let sending = false;
      try {
        if (unsent.sent) {
          await this.locate(batch, run);
          const guarded = ops[0].kind === "expect" && ops[0].id === batch.folderID;
          if (batch.folder !== unsent.folder && !guarded) {
            run.unsent = null;
            run.scanned = false;
            return;
          }
        }
        sending = unsent.sent = true;
        answer = await request("POST", `/v1/drives/${encodeURIComponent(this.drive.id)}/commits`, { body: { key, ops }, signal, beforeSend: this.beforeSend });
      } catch (error) {
        if (isTransient(error) && n < COMMIT_RETRIES) {
          await backoff(n, signal);
          continue;
        }
        if (!sending) throw error;
        // Only a plain refusal proves nothing was applied.
        if (error.status >= 400 && error.status < 500 && error.status !== 401 && error.status !== 429) run.unsent = null;
        if (error.code === "missing_block") return this.resend(batch, items, error);
        const at = error.op ?? 0;
        if (at < first) {
          // The folder is not what it was a moment ago. Nothing was applied, so look again and follow it.
          if (error.code === "stale" || error.code === "not_found") {
            run.moved = (run.moved ?? 0) + 1;
            if (run.moved > MAX_REPLANS) throw new Error("The destination folder keeps changing. Try again.");
            run.scanned = false;
            await this.locate(batch, run);
            if (ops[at].id === batch.folderID || batch.folder !== unsent.folder) return;
            throw new ChangedFolder(ops[at]);
          }
          if (error.code === "invalid") throw new Error("The server could not check that the folder is still the same, so these files were not added. Reload the page, then add them again.");
          throw error;
        }
        const item = items[at - first];
        if (!FILE_CODES.has(error.code) || !item) throw error;
        // The others are still open, so the next pass commits them with a new key.
        return this.refused(batch, run, item, error);
      }
    }
    run.unsent = null;
    answer.results.slice(first).forEach((result, i) => {
      const item = items[i];
      const applied = item.mkdir ? "added" : item.replace ? "replaced" : item.renamed ? "kept" : "added";
      const outcome = result.outcome === "applied" ? applied : result.outcome;
      this.finish(batch, item, outcome, { entry: result.entry, ...(result.copy ? { copy: result.copy } : {}) });
    });
  }

  resend(batch, items, error) {
    const lost = new Set(error.blocks);
    const affected = items.filter((item) => item.content?.blocks?.some((hash) => lost.has(hash)));
    if (!affected.length) throw error;
    for (const item of affected) {
      item.content = undefined;
      this.setDone(batch, item, 0);
      if (++item.replans > 2) this.fail(batch, item, error.message);
    }
  }

  // One op of a shared commit was refused: change it so it can go through, or drop it.
  refused(batch, run, item, error) {
    const { current } = error;
    if (item.replace && (error.code === "stale" || error.code === "not_found" || error.code === "exists")) {
      item.replace = undefined;
      this.fail(batch, item, "The file you chose to replace is no longer here. Try again to check this name.");
      return;
    }
    if (++item.replans > MAX_REPLANS || error.code !== "exists" || !current) {
      this.fail(batch, item, error.message);
      return;
    }
    const depth = current.path.split("/").length;
    const parts = item.dest.split("/");
    const isAbove = depth < parts.length && foldPath(parts.slice(0, depth).join("/")) === foldPath(current.path);
    if (current.kind === "folder" && (isAbove || (item.mkdir && foldPath(item.dest) === foldPath(current.path)))) {
      const fixed = [current.path, ...parts.slice(depth)].join("/");
      if (fixed === item.dest) this.fail(batch, item, error.message);
      else item.dest = fixed;
    } else if (item.mkdir || isAbove) {
      this.fail(batch, item, error.message);
    } else {
      run.taken.add(foldPath(current.path));
      item.current = current;
    }
  }
}
