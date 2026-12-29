import { diffLines, diffNotes, foldSame } from "./diff.js";
import { visibleName } from "./format.js";
import { kindOf } from "./kinds.js";

/* What a change that waits would do, read before a person may allow it. What cannot be read whole here is not allowed here. */

const MOST = 512 << 10;
const OPS = 500;
const TEXTS = 60;
const INSIDE = 200;
export const ROWS = 4000;

const nameOf = (path) => path.split("/").at(-1);
const under = (path, folder) => path === folder || path.startsWith(`${folder}/`);

/** Text as an agent would read it: a stray byte, a cut character or another encoding makes it something else than what a person sees. */
function strictText(bytes) {
  try {
    const text = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(bytes);
    return text.includes("\0") ? null : text;
  } catch {
    return null;
  }
}

const QUIET = new Set(["image", "audio", "video", "pdf", "archive", "table"]);

/** Whether no agent takes instructions from a file at this place, whatever is in it. When in doubt it says no. */
export function isQuiet(path) {
  return path.normalize("NFKC") === path.normalize("NFC") && visibleName(path) === path
    && path.split("/").every((part) => !part.startsWith(".")) && QUIET.has(kindOf({ kind: "file", name: nameOf(path) }));
}

/**
 * @typedef {{word: string, path: string, was?: string, kind: "file"|"folder"|"deletion", runs?: boolean, note?: string, notes?: string[], rows?: object[], inside?: string[], whole: boolean}} HeldChange
 *   runs: it becomes something that can be run as a program. whole: everything that matters in it is here for a person to see
 * @param {object} api of the drive
 * @param {{message?: string, ops: object[], stale?: boolean, outcomes?: string[]}[]} commits
 * @param {{deletes?: boolean, ordered?: boolean, roots?: string[], goes?: string[], incomplete?: boolean, signal?: AbortSignal}} [options] deletes: whether files that go are listed too
 * @returns {Promise<{changes: HeldChange[], whole: boolean}>}
 */
export async function readHeld(api, commits, { deletes = true, ordered = false, roots = [], goes = [], incomplete = false, signal } = {}) {
  const changes = [];
  const ids = new Map();
  let texts = 0;
  let earlierDelete = false;
  // Folder listings predate the request. Check every earlier name, including
  // names inherited from a parent, against the trial's deletion paths.
  const affected = new Map();
  const lostChildren = (folder) => {
    if (!affected.has(folder)) {
      const below = (path) => path.startsWith(folder + "/");
      affected.set(folder, roots.some(below) || goes.some(below));
    }
    return affected.get(folder);
  };
  const changedContents = (path, moves) => {
    if (!earlierDelete) return false;
    if (incomplete || lostChildren(path)) return true;
    for (const move of moves) {
      if (under(path, move.from)) {
        path = move.to + path.slice(move.from.length);
        if (lostChildren(path)) return true;
      } else if (under(move.from, path)) return true; // a child already moved elsewhere
    }
    return false;
  };
  const missing = (error) => { if (error.code !== "not_found") throw error; return null; };

  const compare = async (path, before, after, change) => {
    if (++texts > TEXTS || after.truncated) return { ...change, whole: false, note: "It is too large to show here." };
    const text = strictText(after.bytes);
    if (text === null) return { ...change, whole: change.whole && isQuiet(path), note: "It is not text, so what is in it cannot be shown here." };
    const old = before && !before.truncated ? strictText(before.bytes) ?? "" : "";
    const rows = diffLines(old, text);
    return { ...change, rows, notes: diffNotes(old, text), whole: change.whole && foldSame(rows, 3).length <= ROWS };
  };
  const textOf = (entry) => api.readRevision(entry.id, entry.rev, { maxBytes: MOST, signal });
  /** What comes to a new place with a file or a folder. */
  const coming = async (entry, to, change, moves) => {
    if (entry.kind !== "folder") return isQuiet(to) ? [change] : [await compare(to, null, await textOf(entry), { ...change, runs: entry.exec })];
    const { entries, more } = await api.listAll({ folder: entry.path, recursive: true, limit: INSIDE }, { signal, max: INSIDE });
    const files = entries.filter((one) => one.kind !== "folder").map((one) => ({ entry: one, path: to + one.path.slice(entry.path.length) }));
    const uncertain = changedContents(entry.path, moves);
    if (uncertain) change.note = "These are possible destinations for current files. Earlier changes may move or delete them first.";
    const out = [{ ...change, kind: "folder", inside: files.filter((one) => isQuiet(one.path)).map((one) => one.path), whole: change.whole && !more }];
    for (const one of files) {
      if (!isQuiet(one.path)) out.push(await compare(one.path, null, await textOf(one.entry), { word: uncertain ? "May come with it" : "Comes with it", path: one.path, kind: "file", runs: one.entry.exec, whole: true }));
    }
    return out;
  };

  // Bulk reviews already list the deletions. An ID can be placed from
  // a previous move, never from a path supplied alongside it. No extra stats.
  const deleteStep = (op, outcome, moves) => {
    if (outcome !== "applied") return { word: "Delete requested", kind: "deletion", path: "", whole: true };
    let path = op.id ? "" : op.path?.normalize();
    if (op.id) for (const move of moves) {
      if (move.id === op.id) path = move.to;
      else if (path && under(path, move.from)) path = move.to + path.slice(move.from.length);
    }
    const folder = roots.includes(path), file = goes.includes(path);
    if (folder === file) return { word: "Deleted", kind: "deletion", path: "", whole: true };
    return { word: "Deleted", path, kind: folder ? "folder" : "file", whole: true };
  };

  const read = async (op, outcome, moves) => {
    // An op goes by the id. A path beside it is only what the one who asked calls it.
    if (op.kind === "move") op = { ...op, path: op.path?.normalize(), to: op.to.normalize() };
    let place = op.path ?? "";
    for (const move of moves.toReversed()) if (under(place, move.to)) place = move.from + place.slice(move.to.length);
    const fresh = op.kind === "mkdir" || (op.kind === "put" && !op.base && (outcome === "applied" || !moves.length));
    const now = op.id ? await ids.get(op.id) : place && !fresh ? await api.stat(place, signal).catch(missing) : null;
    let path = (op.id ? now?.path : op.path) ?? op.path ?? "";
    if (op.id) for (const move of moves) if (under(path, move.from)) path = move.to + path.slice(move.from.length);
    const change = { word: "Changed", path, kind: now?.kind ?? "file", whole: Boolean(path) && !(op.id && !now) };
    if (op.kind === "delete") {
      if (outcome === "unchanged") {
        if (!now || now.deleted) return [{ ...change, word: "Already gone" }];
        return [{ ...change, word: now.kind === "folder" ? "Folder stays" : "Kept" }];
      }
      return [{ ...change, word: !outcome && op.base ? "Delete requested" : "Deleted" }];
    }
    if (outcome === "unchanged") return [{ ...change, word: "Unchanged" }];
    if (op.kind === "mkdir") return [{ ...change, word: "New folder", kind: "folder" }];
    if (op.kind === "move") {
      const word = path.split("/").slice(0, -1).join("/") === op.to.split("/").slice(0, -1).join("/") ? "Renamed" : "Moved";
      const moved = { ...change, word, path: op.to, was: path };
      if (!now) return [{ ...moved, note: "It is not there now.", whole: false }];
      const result = await coming(now, op.to, moved, moves);
      moves.push({ from: path, to: op.to, id: now.id });
      return result;
    }
    if (op.kind === "restore") {
      const to = op.to || path;
      const back = { ...change, word: "Put back", path: to, kind: "file", whole: true };
      if (!op.id || now?.kind === "folder") return [{ ...back, note: "What it brings back cannot be shown here.", whole: false }];
      const after = await api.readRevision(op.id, op.restore_rev || now?.rev, { maxBytes: MOST, signal }).catch(missing);
      if (!after || !to && !after.entry?.path) return [{ ...back, note: "What it brings back cannot be shown here.", whole: false }];
      return [await compare(to || after.entry.path, now && await textOf(now), after, { ...back, path: to || after.entry.path, runs: Boolean(after.entry.exec && !now?.exec) })];
    }
    if (op.kind !== "put") return [{ ...change, whole: false, note: "This page does not know this kind of change." }];
    const file = now?.kind === "file" && !now.deleted ? now : null;
    const copy = outcome === "copied";
    const merge = outcome === "merged";
    const late = !outcome && op.base && file && file.rev !== op.base;
    const word = copy ? "Conflict copy" : merge ? (file ? "Merge" : "Put back") : late ? "Proposed" : file ? "Changed" : "New";
    const put = { ...change, word, kind: "file", runs: Boolean(op.exec && (copy || late || !file?.exec)) };
    if (!op.content) return [{ ...put, whole: false, note: "What it writes cannot be shown here." }];

    // Show what the writer edited. Comparing to a later save would show
    // someone else's work being removed even when the merge keeps it.
    let before = null;
    if (copy) {
      put.note = "The drive keeps this content in a separate file beside the original. It may reuse a matching conflict copy.";
    } else if (merge || late) {
      if (file && op.base && (merge || op.on_conflict !== "copy")) {
        before = await api.readRevision(file.id, op.base, { maxBytes: MOST, signal }).catch(missing);
      }
      put.note = before && !before.truncated && strictText(before.bytes) !== null
        ? `Showing the proposed edit against revision ${op.base}.`
        : "Showing the full content that was sent.";
    } else if (file) {
      before = await textOf(file);
    }
    return [await compare(path, before, await api.readContent(op.content, { maxBytes: MOST, signal }), put)];
  };

  let count = 0;
  // A later ID can be inside a parent moved in a previous commit.
  // Older servers do not say which commits would apply.
  const previousMoves = [];
  for (const { ops, outcomes, stale } of commits) {
    if (stale) continue;
    const moves = outcomes?.length === ops.length ? previousMoves : [];
    let end = ops.length;
    for (const [i, op] of ops.entries()) {
      if (!deletes && op.kind === "delete") continue;
      if (++count > OPS) {
        end = i;
        break;
      }
      if (op.id && !ids.has(op.id)) ids.set(op.id, api.statID(op.id, signal).catch(missing));
    }
    await Promise.all(ids.values());
    for (let i = 0; i < end; i++) {
      const op = ops[i], outcome = outcomes?.[i];
      if (op.kind === "delete") earlierDelete = true;
      if (!deletes && op.kind === "delete") {
        if (ordered) changes.push(deleteStep(op, outcome, moves));
        continue;
      }
      changes.push(...await read(op, outcome, moves));
    }
    if (count > OPS) break;
  }
  return { changes, whole: count <= OPS && changes.every((change) => change.whole) };
}
