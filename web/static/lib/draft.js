import { diffLines } from "./diff.js";
import { useLayoutEffect, useState } from "./html.js";
import { ask } from "./ui.js";

const PREFIX = "bonito.draft:";
const CLEARED = "bonito.drafts.cleared";
const encoder = new TextEncoder();

/** @typedef {{bom: boolean, eol: string, mixed?: {lines: string[], ends: string[]}}} Shape */
/** @typedef {{base: number, cid?: string, text: string, shape: Shape, time: number}} Draft */

/**
 * A file as a textarea holds it, and what is needed to write it back as it was.
 * @param {Uint8Array} bytes
 * @returns {{text: string, shape: Shape}|null} null for what cannot be edited here
 */
export function open(bytes) {
  if ((bytes[0] === 0xff && bytes[1] === 0xfe) || (bytes[0] === 0xfe && bytes[1] === 0xff)) return null;
  let source;
  try {
    source = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(bytes);
  } catch {
    return null;
  }
  if (source.includes("\0")) return null;
  const bom = source.startsWith("﻿");
  const parts = source.slice(bom ? 1 : 0).split(/(\r\n|\r|\n)/);
  const lines = parts.filter((_, i) => i % 2 === 0);
  const ends = parts.filter((_, i) => i % 2 === 1);
  const seen = new Map();
  for (const end of ends) seen.set(end, (seen.get(end) ?? 0) + 1);
  const eol = [...seen].sort((a, b) => b[1] - a[1])[0]?.[0] ?? "\n";
  return { text: lines.join("\n"), shape: { bom, eol, ...(seen.size > 1 ? { mixed: { lines, ends } } : {}) } };
}

/** @param {string} text @param {Shape} shape @returns {Uint8Array} */
export function bytes(text, { bom, eol, mixed }) {
  const lines = text.split("\n");
  const ends = mixed ? keptEnds(lines, mixed, eol) : [];
  let out = bom ? "﻿" : "";
  for (let i = 0; i < lines.length - 1; i++) out += lines[i] + (ends[i] ?? eol);
  return encoder.encode(out + lines.at(-1));
}

/** Lines that did not change, and lines changed in place, keep their endings. */
function keptEnds(lines, { lines: old, ends }, eol) {
  const most = Math.min(lines.length, old.length);
  let start = 0;
  while (start < most && lines[start] === old[start]) start++;
  let tail = 0;
  while (tail < most - start && lines[lines.length - 1 - tail] === old[old.length - 1 - tail]) tail++;
  const out = lines.map((_, i) => {
    if (i < start) return ends[i];
    return i >= lines.length - tail ? ends[old.length - lines.length + i] : eol;
  });
  const middle = (all) => all.slice(start, all.length - tail).map((line) => `${line}\n`).join("");
  let gone = [];
  for (const row of diffLines(middle(old), middle(lines))) {
    if (row.kind === "del") gone.push(start + row.a - 1);
    else if (row.kind === "add") out[start + row.b - 1] = ends[gone.shift()] ?? eol;
    else {
      out[start + row.b - 1] = ends[start + row.a - 1] ?? eol;
      gone = [];
    }
  }
  return out;
}

export const sameBytes = (a, b) => a.length === b.length && a.every((byte, i) => byte === b[i]);

/* Drafts. Every editor writes its own slot, so one tab can never write over what was typed in another. */

/** Drafts the browser refused to store. They live as long as the page does. */
const memory = new Map();
export const tabOnly = (draft) => memory.has(draft.slot);
export const lostOnClose = "Unsaved changes will be lost if you close or reload this tab.";
const listeners = new Set();
let storage = () => globalThis.localStorage;

/** For tests. */
export function useStorage(other) {
  storage = () => other;
  memory.clear();
}

export const draftPrefix = (user, drive, entry) => `${PREFIX}${user}:${drive}:${entry}:`;

function attempt(action, otherwise) {
  try {
    return action(storage());
  } catch {
    return otherwise;
  }
}

function keys() {
  return attempt((store) => Array.from({ length: store.length }, (_, i) => store.key(i)).filter((key) => key.startsWith(PREFIX)), []);
}

const changed = () => listeners.forEach((listener) => listener());

function parse(value) {
  try {
    const draft = JSON.parse(value);
    return typeof draft?.text === "string" && draft.shape ? draft : null;
  } catch {
    return null;
  }
}

/** @returns {(Draft & {slot: string})[]} the newest first */
export function drafts(prefix) {
  const all = new Set([...keys(), ...memory.keys()].filter((key) => key.startsWith(prefix)));
  return [...all]
    .map((slot) => {
      const draft = memory.get(slot) ?? parse(attempt((store) => store.getItem(slot), null));
      return draft && { ...draft, slot };
    })
    .filter(Boolean)
    .sort((a, b) => b.time - a.time);
}

/**
 * @param {string} slot
 * @param {Draft} draft
 * @param {number} [since] when the writer opened; a sign out after that wins
 * @returns {boolean} false when only this page holds it
 */
export function writeDraft(slot, draft, since = Infinity) {
  if (Number(attempt((store) => store.getItem(CLEARED), 0)) > since) return true;
  const kept = attempt((store) => {
    store.setItem(slot, JSON.stringify(draft));
    return true;
  }, false);
  if (kept) memory.delete(slot);
  else memory.set(slot, draft);
  guard();
  changed();
  return kept;
}

export function removeDraft(slot) {
  memory.delete(slot);
  attempt((store) => store.removeItem(slot));
  guard();
  changed();
}

/** Calls `listener` when a draft changes, here or in another tab. */
export function onDrafts(listener) {
  const other = (event) => (event.key === null || event.key.startsWith(PREFIX)) && listener();
  listeners.add(listener);
  globalThis.addEventListener?.("storage", other);
  return () => {
    listeners.delete(listener);
    globalThis.removeEventListener?.("storage", other);
  };
}

/** The newest changes to this file, here or in another tab. */
export function useDraft(store, entry) {
  const prefix = draftPrefix(store.me.user.id, store.info.id, entry.id);
  const [, setTurn] = useState(0);
  useLayoutEffect(() => onDrafts(() => setTurn((n) => n + 1)), []);
  return drafts(prefix)[0];
}

function warn(event) {
  event.preventDefault();
  event.returnValue = "";
}

function guard() {
  if (memory.size) globalThis.addEventListener?.("beforeunload", warn);
  else globalThis.removeEventListener?.("beforeunload", warn);
}

/**
 * Signs out and then removes every draft, asking first when there are any.
 * @param {() => Promise<unknown>} signOut nothing is removed when this fails
 * @returns {Promise<boolean>} false when the person said no
 */
export async function clearDrafts(signOut, confirm = ask) {
  if (drafts(PREFIX).length && !(await confirm({
    title: "Sign out and discard unsaved changes?",
    text: "This browser holds changes that are not saved. Signing out removes them.",
    action: "Sign out", danger: true,
  }))) return false;
  await signOut();
  attempt((store) => store.setItem(CLEARED, String(Date.now())));
  for (const slot of [...keys(), ...memory.keys()]) removeDraft(slot);
  return true;
}
