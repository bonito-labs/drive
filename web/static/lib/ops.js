import { MAX_INLINE, MAX_OPS, toBase64 } from "./api.js";

const encoder = new TextEncoder();
const MAX_NAME = 255;
const MAX_RENEWED = 50;

/** Names that are equal under this cannot sit in one folder. */
export const foldName = (name) => name.normalize("NFD").toUpperCase().toLowerCase().normalize("NFD");

const folderOf = (path) => path.slice(0, Math.max(0, path.lastIndexOf("/")));
const join = (folder, name) => (folder ? `${folder}/${name}` : name);

/** @returns {string|null} what is wrong with a file or folder name, or null */
export function checkName(name) {
  if (name === "") return "Enter a name.";
  if (name === "." || name === "..") return `A name cannot be “${name}”.`;
  if (name.includes("/")) return "A name cannot contain a slash.";
  if (/\p{Cc}/u.test(name)) return "A name cannot contain tabs, line breaks or other control characters.";
  if (/[\u2028-\u202e\u2066-\u2069]/.test(name)) return "That name has hidden characters that change how it reads. Type it again.";
  if (/\p{Cs}/u.test(name)) return "That name has a broken character. Type it again.";
  if (encoder.encode(name.normalize("NFC")).length > MAX_NAME) return "That name is too long. Use a shorter one.";
  return null;
}

/** Like freeName, for callers that keep their own index of what is taken. */
export function freeNameBy(name, isTaken) {
  if (!isTaken(name)) return name;
  const dot = name.lastIndexOf(".");
  const ext = dot > 0 ? name.slice(dot) : "";
  const stem = [...name.slice(0, name.length - ext.length)];
  for (let n = 2; ; n++) {
    const suffix = ` ${n}${ext}`;
    while (stem.length > 1 && encoder.encode(stem.join("") + suffix).length > MAX_NAME) stem.pop();
    const candidate = stem.join("") + suffix;
    if (!isTaken(candidate)) return candidate;
  }
}

/**
 * @param {string} name
 * @param {Set<string>} taken
 * @returns {string} name, or "name 2", "name 3" with the extension kept
 */
export function freeName(name, taken) {
  const folded = new Set(Array.from(taken, foldName));
  return freeNameBy(name, (candidate) => folded.has(foldName(candidate)));
}

const moveOp = (entry, to) => ({ kind: "move", id: entry.id, path: entry.path, base: entry.rev, to });

export function rename(entry, newName) {
  return moveOp(entry, join(folderOf(entry.path), newName));
}

export function move(entry, folderPath) {
  return moveOp(entry, join(folderPath, entry.name));
}

/** @param {number} driveSeq the drive seq the page has seen, so a folder with newer changes is kept */
export function trash(entry, driveSeq) {
  return { kind: "delete", id: entry.id, path: entry.path, base: entry.kind === "folder" ? driveSeq : entry.rev };
}

export function restoreDeleted(entry, to) {
  return { kind: "restore", id: entry.id, base: entry.rev, ...(to ? { to } : {}) };
}

export function restoreRevision(entry, rev) {
  return { kind: "restore", id: entry.id, base: entry.rev, restore_rev: rev };
}

export function mkdir(path) {
  return { kind: "mkdir", path, base: 0 };
}

/** Text over the inline limit is carried as `data`, which drive.commit sends as blocks. */
export function putText(path, base, text, onConflict) {
  const bytes = encoder.encode(text);
  const content = bytes.length <= MAX_INLINE ? { size: bytes.length, inline: toBase64(bytes) } : { size: bytes.length, data: bytes };
  return { kind: "put", path, base, content, ...(onConflict ? { on_conflict: onConflict } : {}) };
}

/**
 * Sends any number of ops, MAX_OPS to a commit, and never throws: what was saved before an error is in `results`.
 * @param {object} api from openDrive
 * @param {object[]} ops
 * @param {{meant?: boolean, renew?: (op: object, current?: object) => object|null}} [options]
 *   renew answers the op to try in place of one that was stale, or null to stop there
 * @returns {Promise<{results: object[], error?: Error}>}
 */
export async function commitBatches(api, ops, { renew, ...options } = {}) {
  const all = ops.slice();
  const results = [];
  for (let renewed = 0; results.length < all.length;) {
    try {
      results.push(...(await api.commit(all.slice(results.length, results.length + MAX_OPS), options)).results);
    } catch (error) {
      const at = results.length + (error.op ?? 0);
      const next = error.code === "stale" && renewed++ < MAX_RENEWED ? renew?.(all[at], error.current) : null;
      if (!next) return { results, error };
      all[at] = next;
    }
  }
  return { results };
}

const within = (path, prefix) => path === prefix || path.startsWith(`${prefix}/`);

/**
 * Brings the entries shown for one folder up to date from a page of the change feed.
 * @param {Map<string, object>} entries by entry id; not modified
 * @param {string} folder path of the shown folder, "" for the top
 * @param {object[]} changes
 * @returns {{entries: Map<string, object>, reload: boolean, gone?: boolean, movedTo?: string}}
 *   reload means list the folder again. movedTo is where the shown folder is now.
 */
export function applyChanges(entries, folder, changes) {
  let shown = new Map(entries);
  let at = folder;
  let gone = false;
  let reload = false;
  const above = (path) => at !== "" && within(at, path);

  for (const { kind, entry, from } of changes) {
    if (gone) {
      // Something is at or above the old place again, and the feed does not say what is in it.
      if (kind !== "delete" && (above(entry.path) || within(entry.path, at))) reload = true;
      continue;
    }
    if (kind === "delete") {
      if (above(entry.path)) {
        gone = true;
        shown = new Map();
      } else {
        shown.delete(entry.id);
      }
      continue;
    }
    if (kind === "move" && from && above(from)) {
      at = entry.path + at.slice(from.length);
      for (const [id, child] of shown) shown.set(id, { ...child, path: join(at, child.name) });
      continue;
    }
    if (kind === "restore" && entry.kind === "folder" && above(entry.path)) {
      reload = true;
      continue;
    }
    if (folderOf(entry.path) === at) shown.set(entry.id, entry);
    else shown.delete(entry.id);
  }

  const result = { entries: shown, reload };
  if (gone) result.gone = true;
  else if (at !== folder) result.movedTo = at;
  return result;
}
