import { html, useEffect, useLayoutEffect, useRef, useState } from "../lib/html.js";
import { isTransient, MAX_INLINE, newKey, toBase64 } from "../lib/api.js";
import { diffLines } from "../lib/diff.js";
import { bytes, draftPrefix, drafts, lostOnClose, open, removeDraft, sameBytes, tabOnly, useDraft, writeDraft } from "../lib/draft.js";
import { kindOf } from "../lib/kinds.js";
import { when } from "../lib/format.js";
import { navigate, parse, urlFor } from "../lib/router.js";
import { appleKeys } from "../lib/shortcuts.js";
import { Bar } from "../lib/page.js";
import { useNow, useStore } from "../lib/store.js";
import { Button, Empty, IconButton, Loading, Name, Notice, cause, describeActor, openDialog, toast, toastError, useLoad } from "../lib/ui.js";
import { Body } from "./preview.js";
import { Diff, isProse } from "./file.js";
import { Find } from "./find.js";

export const EDIT_LIMIT = 1 << 20;
const READ_LIMIT = 8 << 20;
const IDLE_MS = 300;
const BUSY_MS = 2000;

/** Documents being edited, kept across the remount a rename causes and while a save is on its way. */
const docs = new Map();
/** Entries whose "not saved" notice was just answered with Continue. */
const continued = new Set();
/** One return to a draft in the open drive. No text or selection goes into browser history. */
const returning = new WeakMap();
/** One unconfirmed save in this open drive. Only its own draft can use it. */
const unconfirmed = new WeakMap();

// A cached preview can still show the draft's base after a save lost its reply.
// It cannot tell whether the next edit (even an Undo) is already on the drive.
function needsCheck(store, draft, entry) {
  return draft.base > entry.rev || (draft.base === entry.rev && unconfirmed.get(store)?.slot === draft.slot);
}

/** One file being edited. It outlives the textarea, so an answer that arrives late still counts. */
class Doc {
  constructor(store, entry) {
    this.store = store;
    this.entry = entry;
    this.id = entry.id;
    this.prefix = draftPrefix(store.me.user.id, store.info.id, entry.id);
    this.slot = this.prefix + newKey().slice(0, 12);
    this.openedAt = Date.now();
    this.ready = false;
    this.text = "";
    this.saved = "";
    this.mustCompare = false;
    this.typedAt = 0;
    this.listeners = new Set();
    /** @type {HTMLTextAreaElement|null} */
    this.area = null;
  }

  get dirty() {
    // Undo can put back the old text while a different version may still reach the drive.
    return this.saved === null || this.text !== this.saved || (this.saving && this.text !== this.sending)
      || Boolean(this.attempt && this.attempt.sent !== this.text && this.note?.kind === "failed");
  }

  get deleted() {
    return Boolean(this.entry.deleted) || this.note?.kind === "gone";
  }

  emit() {
    this.shownDirty = this.dirty;
    for (const listener of [...this.listeners]) listener();
  }

  who(entry) {
    return describeActor(entry.actor, this.store.me).name;
  }

  /** @returns {Promise<{data: Uint8Array, file: ReturnType<typeof open>}>} */
  async read(rev) {
    const got = await this.store.api.readRevision(this.id, rev, { maxBytes: READ_LIMIT });
    return { data: got.bytes, file: got.truncated ? null : open(got.bytes) };
  }

  load() {
    this.loading ??= this.start().then(
      () => { this.ready = true; },
      (error) => {
        this.error = error;
        this.loading = null;
      },
    ).then(() => this.emit());
    return this.loading;
  }

  async start() {
    this.error = null;
    let { entry } = this;
    let now = await this.read(entry.rev);
    let draft;
    for (draft of drafts(this.prefix)) {
      if (needsCheck(this.store, draft, entry)) {
        entry = await this.store.api.statID(this.id);
        now = await this.read(entry.rev);
        if (entry.rev > this.entry.rev) this.entry = entry;
      }
      if (!sameBytes(bytes(draft.text, draft.shape), now.data)) break;
      removeDraft(draft.slot);
      draft = undefined;
    }
    if (!draft) {
      if (!now.file) throw new Error("This file is not text that can be edited here.");
      this.adopt(entry, now.file);
    } else {
      const pending = unconfirmed.get(this.store);
      const own = pending?.slot === draft.slot;
      const unchanged = draft.cid === entry.cid || (own && sameBytes(pending.data, now.data));
      if (own) unconfirmed.delete(this.store);
      Object.assign(this, { text: draft.text, shape: draft.shape, typedAt: draft.time, cid: unchanged ? entry.cid : draft.cid, base: unchanged ? entry.rev : draft.base });
      this.saved = unchanged ? now.file?.text ?? null : await this.read(draft.base).then((got) => got.file?.text ?? null, () => null);
      if (!unchanged && this.saved === this.text) {
        // A reload lost the pending answer. Let the person compare before replacing another writer's work.
        this.saved = null;
        this.mustCompare = true;
        this.note = this.review(entry);
      } else if (!unchanged) this.note = { kind: "changed", who: this.who(entry), from: this.saved, to: now.file?.text ?? null };
      if (!continued.has(this.id)) this.restored = draft.time;
      // Only this tab can own a memory draft. Keep editing its single copy.
      if (tabOnly(draft)) this.slot = draft.slot;
      this.keep();
      // The old slot goes only once the words are stored in this one.
      if (!this.unkept && this.slot !== draft.slot) removeDraft(draft.slot);
    }
    continued.delete(this.id);
    this.seen = entry.rev;
  }

  review(current) {
    return { kind: "clash", who: this.who(current), current, why: "Review the saved version before replacing it." };
  }

  /** The text is now what the server has at this entry. */
  adopt(entry, file) {
    this.mustCompare = false;
    this.base = entry.rev;
    this.cid = entry.cid;
    this.shape = file.shape;
    this.saved = file.text;
    this.replace(file.text);
  }

  /** Puts other text in the textarea at once, so that no key press lands on the old text. */
  replace(text) {
    const { area } = this;
    if (area && area.value !== text) {
      const { scrollTop, scrollLeft, selectionStart, selectionEnd } = area;
      const at = follower(area.value, text);
      area.value = text;
      area.setSelectionRange(at(selectionStart), at(selectionEnd));
      Object.assign(area, { scrollTop, scrollLeft });
    }
    this.text = text;
  }

  type(text) {
    this.text = text;
    this.typedAt = Date.now();
    this.touched = true;
    const stale = this.status || this.dirty !== this.shownDirty;
    this.status = "";
    clearTimeout(this.idle);
    this.idle = setTimeout(() => this.flush(), IDLE_MS);
    this.busy ??= setTimeout(() => this.flush(), BUSY_MS);
    // Typing back to what was saved leaves nothing to merge, so the newest file may come in.
    if (!this.dirty) {
      this.seen = 0;
      this.see(this.entry);
    }
    // Drawing the page again for every key would be felt in a long file.
    if (stale) this.emit();
  }

  flush() {
    clearTimeout(this.idle);
    clearTimeout(this.busy);
    this.busy = undefined;
    if (!this.touched) return;
    this.touched = false;
    this.keep();
    this.emit();
  }

  /** Before the text leaves the screen. Another tab may have taken this draft over and then changed or dropped it. */
  part() {
    this.flush();
    if (this.ready && this.dirty && !drafts(this.prefix).some((draft) => draft.text === this.text)) this.keep();
  }

  /** Writes or removes this editor's draft, whichever is true now. */
  keep() {
    if (!this.dirty) {
      this.unkept = false;
      return removeDraft(this.slot);
    }
    const { base, cid, text, shape, typedAt: time } = this;
    this.unkept = !writeDraft(this.slot, { base, cid, text, shape, time }, this.openedAt);
  }

  /** Takes in what the change feed says about the file. */
  async see(entry) {
    if (entry.rev < this.entry.rev) return;
    this.entry = entry;
    if (!this.ready || this.saving || entry.deleted || entry.rev <= this.base) return this.emit();
    if (this.note?.kind === "gone") this.note = null;
    if (entry.cid === this.cid && !this.mustCompare) {
      this.base = entry.rev;
      this.flushNow();
      return this.emit();
    }
    if (entry.rev === this.seen) return this.emit();
    this.seen = entry.rev;
    const outdated = () => this.saving || entry.rev !== this.entry.rev || entry.rev <= this.base || (!this.area && docs.get(this.prefix) !== this);
    let now;
    try {
      now = await this.read(entry.rev);
    } catch {
      this.seen = 0;
      if (outdated()) return;
      this.note = this.mustCompare ? this.review(entry) : { kind: "changed", who: this.who(entry), from: this.saved, to: null };
      return this.emit();
    }
    if (outdated()) {
      this.seen = 0;
      return;
    }
    const { attempt } = this;
    if (attempt && sameBytes(now.data, attempt.data)) {
      // The save arrived and only its answer was lost.
      Object.assign(this, { base: entry.rev, cid: entry.cid, saved: attempt.sent, attempt: null, note: null, mustCompare: false });
      this.flushNow();
    } else if (now.file && (!this.dirty || sameBytes(now.data, bytes(this.text, this.shape)))) {
      this.adopt(entry, now.file);
      this.note = null;
      this.flushNow();
    } else if (this.mustCompare) {
      this.note = this.review(entry);
    } else if (this.note?.kind === "clash") {
      if (entry.rev > this.note.current.rev) this.note = { kind: "clash", who: this.who(entry), current: entry };
    } else {
      this.note = { kind: "changed", who: this.who(entry), from: this.saved, to: now.file?.text ?? null };
    }
    this.emit();
  }

  flushNow() {
    this.touched = true;
    this.flush();
  }

  /** @param {"merge"|"mine"|"copy"} [how] */
  async save(how = "merge", compare) {
    if (!this.ready || this.saving || (how === "merge" && !this.dirty && !this.deleted)) return;
    // A later read can fail or replace the notice. Only a choice in Compare can send this draft.
    if (how === "merge" && this.mustCompare) {
      const current = this.note?.current;
      this.note = this.review(current && current.rev > this.entry.rev ? current : this.entry);
      this.emit();
      return compare?.(this.note);
    }
    this.restored = 0;
    this.flush();
    const sent = this.text;
    const data = bytes(sent, this.shape);
    const shown = this.note?.current?.rev;
    // Use mine replaces exactly the saved version shown in Compare.
    const onConflict = how === "mine" ? "refuse" : how;
    Object.assign(this, { saving: true, sending: sent, status: "" });
    this.emit();
    try {
      if (this.attempt && this.attempt.sent !== sent) await this.settle(this.attempt);
      const base = how === "mine" ? shown : this.base;
      let { attempt } = this;
      if (!attempt || attempt.sent !== sent || attempt.op.base !== base || attempt.op.on_conflict !== onConflict) {
        const content = data.length <= MAX_INLINE ? { size: data.length, inline: toBase64(data) } : { size: data.length, data };
        const op = { kind: "put", id: this.id, base, content, on_conflict: onConflict, ...(this.entry.exec ? { exec: true } : {}) };
        attempt = { key: newKey(), sent, data, op };
      }
      this.attempt = attempt;
      const [result] = (await this.store.api.commit([attempt.op], { key: attempt.key })).results;
      await this.took(result, attempt);
      this.mustCompare = false;
      this.attempt = null;
      this.restored = 0;
    } catch (error) {
      this.failed(error);
    }
    this.saving = false;
    this.flushNow();
    this.see(this.entry);
    if (!this.area) this.finishedAway();
  }

  /** An earlier save may have arrived without its answer. Newer text then builds on it, not on what was there before. */
  async settle({ sent, data }) {
    const entry = await this.store.api.statID(this.id);
    if (entry.deleted || entry.rev <= this.base) return;
    const now = await this.read(entry.rev);
    if (!sameBytes(now.data, data)) return;
    if (entry.rev > this.entry.rev) this.entry = entry;
    Object.assign(this, { base: entry.rev, cid: entry.cid, saved: sent, attempt: null, note: null });
  }

  async took({ outcome, entry, copy }, { sent, data }) {
    if (outcome === "copied") return this.tookCopy(entry, copy, sent);
    let theirs = null;
    if (outcome !== "applied") {
      const now = await this.read(entry.rev);
      // Merged text too large or strange to show is treated like typing that has not seen it.
      if (!sameBytes(now.data, data)) theirs = now.file ?? { text: null };
    }
    if (entry.rev > this.entry.rev) this.entry = entry;
    const who = this.who(entry);
    if (theirs && (this.text !== sent || theirs.text === null)) {
      // The old base stays, so that the next save merges the two once more.
      this.saved = sent;
      this.seen = entry.rev;
      this.note = { kind: "again", who, from: sent, to: theirs.text };
      return;
    }
    this.base = entry.rev;
    this.cid = entry.cid;
    this.note = null;
    this.saved = sent;
    if (theirs) {
      this.adopt(entry, theirs);
      this.note = { kind: "merged", who, from: sent, to: theirs.text };
    }
    for (const draft of drafts(this.prefix)) if (draft.text === sent) removeDraft(draft.slot);
    this.status = "Saved";
    clearTimeout(this.quiet);
    this.quiet = setTimeout(() => {
      this.status = "";
      this.emit();
    }, 2000);
  }

  async tookCopy(entry, copy, sent) {
    // A file of its own stands where a deleted one was. It is not a newer version of this one.
    const theirs = entry.id === this.id ? (await this.read(entry.rev)).file : null;
    this.note = null;
    if (theirs && this.text === sent) this.adopt(entry, theirs);
    else this.saved = sent;
    this.seen = entry.rev;
    for (const draft of drafts(this.prefix)) if (draft.text === sent) removeDraft(draft.slot);
    const { id } = this.store.info;
    toast(`Yours is saved as ${copy.name}.`, { action: "See both", onAction: () => navigate(urlFor("needs", id)) });
  }

  failed(error) {
    if (error.code === "unauthorized") return;
    const current = error.current;
    if (error.code === "stale" && current && !current.deleted) {
      this.attempt = null;
      this.seen = current.rev;
      this.note = { kind: "clash", who: this.who(current), why: reasonIn(error.message), current };
    } else if (error.code === "not_found" || (error.code === "stale" && current?.deleted)) {
      this.note = { kind: "gone" };
    } else if (error.code === "exists") {
      this.note = { kind: "taken", message: error.message };
    } else {
      const why = isTransient(error) ? "The server does not answer." : error.message;
      this.note = { kind: "failed", message: `Not saved. ${why} Your text is kept here.` };
    }
  }

  release() {
    if (docs.get(this.prefix) === this) docs.delete(this.prefix);
    if (this.dirty && this.attempt) unconfirmed.set(this.store, { slot: this.slot, data: this.attempt.data });
  }

  finishedAway() {
    this.release();
    if (this.dirty && this.note) kept(this, `Your changes to ${this.entry.name} were not saved. They are kept in this browser.`);
  }

  /** Throws away what was typed for what the server has, and offers it back. */
  async useTheirs() {
    const current = this.note?.current;
    const entry = current && current.rev > this.entry.rev ? current : this.entry;
    const mine = { base: this.base, cid: this.cid, saved: this.saved, text: this.text, shape: this.shape, mustCompare: this.mustCompare };
    const now = await this.read(entry.rev);
    if (current) {
      // A disconnected change feed can miss a save while Compare is open.
      const latest = await this.store.api.statID(this.id);
      if (latest.rev !== current.rev || latest.deleted) {
        await this.see(latest);
        toast("The file changed again. Your changes were not discarded.");
        return true;
      }
    }
    if (this.text !== mine.text || this.base !== mine.base || this.saving || this.entry.rev > entry.rev) {
      toast("Your changes were not discarded.");
      return true;
    }
    Object.assign(this, { note: null, restored: 0, attempt: null, mustCompare: false });
    if (now.file) this.adopt(entry, now.file);
    else this.saved = this.text;
    this.seen = entry.rev;
    this.flushNow();
    removeDraft(this.slot);
    toast("Your changes are discarded.", { action: "Undo", onAction: () => this.takeBack(mine) });
    return Boolean(now.file);
  }

  takeBack({ saved, mustCompare, ...mine }) {
    const draft = { ...mine, time: Date.now() };
    if (!this.area) return writeDraft(this.prefix + newKey().slice(0, 12), draft, this.openedAt);
    // What was typed since is kept beside it and offered next.
    if (this.dirty) writeDraft(this.prefix + newKey().slice(0, 12), { base: this.base, cid: this.cid, text: this.text, shape: this.shape, time: draft.time - 1 }, this.openedAt);
    Object.assign(this, { base: mine.base, cid: mine.cid, saved, mustCompare, shape: mine.shape, typedAt: draft.time, seen: 0 });
    this.replace(mine.text);
    this.flushNow();
    this.see(this.entry);
  }
}

/** @returns {(at: number) => number} where a place in the old text is in the new one */
function follower(old, text) {
  const rows = diffLines(old, text);
  const starts = (value) => {
    const out = [0];
    for (const line of value.split("\n")) out.push(out.at(-1) + line.length + 1);
    return out;
  };
  const before = starts(old);
  const after = starts(text);
  return (at) => {
    let line = 0;
    while (before[line + 1] <= at) line++;
    let near = 0;
    for (const row of rows) {
      if (row.kind === "same" && row.a === line + 1) return Math.min(text.length, after[row.b - 1] + at - before[line]);
      if (row.a > line) break;
      if (row.b) near = row.b;
    }
    return Math.min(text.length, after[near] + at - before[line]);
  };
}

function kept(doc, message) {
  const { api, info } = doc.store;
  const reopen = async () => {
    const from = location.href;
    const focused = document.activeElement;
    try {
      const entry = await api.statID(doc.id);
      if (location.href !== from) return;
      if (entry.deleted) return navigate(urlFor("trash", info.id));
      navigate(urlFor("files", info.id, entry.path, { edit: 1 }), { editID: doc.id });
      returning.set(doc.store, { prefix: doc.prefix, place: doc.place, focused, at: history.state?.at });
    } catch (error) {
      if (location.href !== from || error.code === "unauthorized") return;
      if (error.code === "not_found") return navigate(urlFor("trash", info.id));
      toast(`Couldn’t reopen ${doc.entry.name}. Your changes are still here.`, { tone: "error", action: "Try again", onAction: reopen });
    }
  };
  toast(message, { action: "Go back", onAction: reopen });
}

function docFor(store, entry) {
  const prefix = draftPrefix(store.me.user.id, store.info.id, entry.id);
  const held = docs.get(prefix);
  if (held && (held.saving || drafts(prefix)[0]?.slot === held.slot)) return held;
  const doc = new Doc(store, entry);
  docs.set(prefix, doc);
  return doc;
}

function compare(entry, title, from, to) {
  openDialog(({ close }) => html`
    <h2>${title}</h2>
    ${from === null || to === null ? html`<p>These versions cannot be compared here.</p>`
      : html`<div class="compare"><${Diff} rows=${diffLines(from, to)} words=${isProse(entry)} /></div>`}
    <div class="actions"><${Button} autofocus onClick=${() => close()}>Close<//></div>`, { label: title, wide: true });
}

async function resolveEdits(doc, note, useSaved) {
  const mine = doc.text;
  const label = "Compare changes";
  const choice = await openDialog(({ close }) => {
    const { data, loading, error, reload } = useLoad(() => doc.read(note.current.rev), []);
    const saved = data?.file?.text;
    return html`
      <header class="resolve-head"><h2>${label}</h2><${IconButton} name="close" label="Close" autofocus onClick=${() => close()} /></header>
      ${loading ? html`<${Loading} label="Opening the saved version" />`
        : error ? html`<${Notice} tone="error" action=${html`<${Button} onClick=${reload}>Try again<//>`}>${cause(error)}<//>`
        : saved == null ? html`<p>These versions cannot be compared here.</p>`
        : html`<div class="resolve-key"><span>− ${note.who === "You" ? "Saved version" : html`Saved by <${Name}>${note.who}<//>`}</span><span>+ Your draft</span></div>
          <div class="compare"><${Diff} rows=${diffLines(saved, mine)} words=${isProse(doc.entry)} /></div>`}
      <div class="actions resolve-actions">
        ${saved != null && html`<${Button} onClick=${() => close("saved")}>Use saved<//>
          <${Button} onClick=${() => close("mine")}>Use mine<//>`}
        <${Button} tone="primary" onClick=${() => close("copy")}>Keep both<//>
      </div>`;
  }, { label, wide: true });
  if (!choice || !doc.area) return;
  if (note !== doc.note || doc.entry.rev > note.current.rev || doc.text !== mine || doc.saving) {
    toast("The file changed again. Review the latest changes before choosing.");
    return;
  }
  if (choice === "saved") useSaved();
  else doc.save(choice);
}

/** Why the server could not merge, without its advice for programs: here the buttons say what can be done. */
const reasonIn = (message) => /since you read it\. (.*) Read it again/.exec(message)?.[1] ?? "";

/** On the page of a file that has changes waiting in this browser. */
export function DraftNotice({ entry, draft, onContinue, only }) {
  const store = useStore();
  // A save whose answer never came leaves a draft of what the file already holds.
  const { data: arrived } = useLoad(async (signal) => {
    if (needsCheck(store, draft, entry)) return null;
    const data = bytes(draft.text, draft.shape);
    if (data.length !== entry.size) return null;
    const got = await store.api.readRevision(entry.id, entry.rev, { signal });
    return sameBytes(data, got.bytes) ? draft : null;
  }, [draft.slot, draft.time, entry.rev]);
  useEffect(() => {
    // By now the draft shown may be another, so only the one that was compared goes.
    if (arrived && drafts(draftPrefix(store.me.user.id, store.info.id, entry.id)).some((one) => one.slot === arrived.slot && one.text === arrived.text)) removeDraft(arrived.slot);
  }, [arrived]);
  const discard = () => {
    const { slot, ...record } = draft;
    removeDraft(slot);
    toast("Your changes are discarded.", { action: "Undo", onAction: () => writeDraft(slot, record) });
  };
  const resume = () => { continued.add(entry.id); onContinue(); };
  if (only) return html`<${Empty} title="Unsaved draft" action=${html`
      <${Button} tone="quiet" onClick=${discard}>Discard<//>
      <${Button} tone="primary" class="edit-button" aria-keyshortcuts="Meta+E" onClick=${resume}>Continue<//>`}>
    ${tabOnly(draft) ? lostOnClose : "Your changes are only in this browser."}<//>`;
  return html`<${Restored} time=${draft.time} temporary=${tabOnly(draft)} onContinue=${resume} onDiscard=${discard} />`;
}

// WebKit loses caret positions on exceptionally wide lines. Soft wrap
// those files so a click on a match edits the word that's under the pointer.
function longLines(text) {
  const limit = 8192;
  for (let pos = 0; pos + limit < text.length;) {
    const end = text.lastIndexOf("\n", pos + limit);
    if (end < pos) return true;
    pos = end + 1;
  }
  return false;
}

/** The bar and the body of a file while it is being edited. */
export function Editor({ entry, history, where, aside, onDone }) {
  const store = useStore();
  const [doc] = useState(() => docFor(store, entry));
  const [, setTurn] = useState(0);
  const [preview, setPreview] = useState(false);
  const area = useRef();
  const beforePreview = useRef();
  const [find, setFind] = useState(0);
  const finder = useRef();
  const newest = useDraft(store, entry);
  const kind = kindOf(entry);
  const prose = kind === "markdown" || kind === "text";

  useLayoutEffect(() => {
    const redraw = () => setTurn((n) => n + 1);
    doc.listeners.add(redraw);
    doc.load();
    const part = () => doc.part();
    const hidden = () => document.visibilityState === "hidden" && doc.flush();
    const leaving = (event) => {
      doc.part();
      if (doc.unkept) event.preventDefault();
    };
    addEventListener("pagehide", part);
    addEventListener("beforeunload", leaving);
    document.addEventListener("visibilitychange", hidden);
    return () => {
      removeEventListener("pagehide", part);
      removeEventListener("beforeunload", leaving);
      document.removeEventListener("visibilitychange", hidden);
      doc.listeners.delete(redraw);
      doc.part();
      const el = doc.area;
      if (el) {
        const [top, left] = el.hidden && beforePreview.current ? beforePreview.current : [el.scrollTop, el.scrollLeft];
        doc.place = { from: el.selectionStart, to: el.selectionEnd, top, left, direction: el.selectionDirection, text: el.value };
      }
      doc.area = null;
      const route = parse(location);
      // A rename or a move rebuilds the page at the new address, still editing.
      const sameFile = route.view === "files" && route.drive === store.info.id && route.path === doc.entry.path;
      if (sameFile && route.query.has("edit")) return;
      if (!doc.saving) doc.release();
      // The preview already offers Continue and Discard for this draft.
      if (sameFile && !route.query.has("v") && !doc.deleted && store.info.write) return;
      if (doc.dirty && doc.ready && !(doc.saving && doc.sending === doc.text)) {
        kept(doc, doc.unkept ? `Your changes to ${doc.entry.name} are only held until you close this page.` : `Your changes to ${doc.entry.name} are kept in this browser.`);
      }
    };
  }, [doc]);

  useLayoutEffect(() => {
    const el = area.current;
    if (!doc.ready || !el) return;
    doc.area = el;
    el.value = doc.text;
    const back = returning.get(store);
    returning.delete(store);
    const resumed = back?.prefix === doc.prefix && back.at === window.history.state?.at;
    if (resumed && back.place?.text === doc.text) doc.place = back.place;
    const { from = 0, to = 0, top = 0, left = 0, direction } = doc.place ?? {};
    const active = document.activeElement;
    if (!resumed || active === back.focused || active === document.body || active?.matches("main")) el.focus({ preventScroll: true });
    el.setSelectionRange(from, to, direction);
    Object.assign(el, { scrollTop: top, scrollLeft: left });
  }, [doc, doc.ready]);

  useEffect(() => { doc.see(entry); }, [doc, entry, doc.ready]);

  useLayoutEffect(() => {
    if (!preview && beforePreview.current) {
      area.current?.focus({ preventScroll: true });
      beforePreview.current = null;
    }
  }, [preview]);

  useLayoutEffect(() => {
    const onKey = (event) => {
      const save = (event.metaKey || event.ctrlKey) && !event.altKey && event.key.toLowerCase() === "s";
      if (save) event.preventDefault();
      if (history.covered || event.target.closest?.("dialog, .menu")) return;
      if (save) {
        saveNow();
      } else if (event.key === "Escape" && find && !event.isComposing && (event.target === document.body || event.target.closest?.(".editor, .editing-bar"))) {
        event.preventDefault();
        closeFind();
      } else if (event.key === "Escape" && !doc.dirty && !event.target.closest?.("input, textarea, select")) {
        onDone();
      }
    };
    addEventListener("keydown", onKey);
    return () => removeEventListener("keydown", onKey);
  }, [doc, onDone, history.covered, find]);

  const openFind = () => setFind((n) => n + 1);
  const closeFind = () => {
    finder.current?.leave();
    setFind(0);
  };
  const findKeys = (event) => {
    const command = appleKeys() ? event.metaKey && !event.ctrlKey : event.ctrlKey && !event.metaKey;
    if (!command || event.altKey || event.isComposing) return;
    const key = event.key.toLowerCase();
    if (key === "f" && !event.shiftKey) openFind();
    else if (key === "g" && find) finder.current?.step(event.shiftKey ? -1 : 1);
    else return;
    event.preventDefault();
    event.stopPropagation();
  };

  const elsewhere = newest && newest.slot !== doc.slot && newest.time > Math.max(doc.typedAt, doc.openedAt);
  const useTheirs = () => doc.useTheirs().then((text) => text || onDone(), toastError);
  const saveNow = () => doc.save("merge", (note) => resolveEdits(doc, note, useTheirs));
  const state = doc.saving ? "Saving…" : doc.dirty ? "Unsaved" : doc.status;
  const local = doc.dirty && !(doc.saving && doc.sending === doc.text);
  const finish = () => {
    if (local && !doc.unkept) {
      doc.part();
      if (doc.unkept) return; // Show the storage warning before leaving.
    }
    onDone();
  };
  const wraps = prose || longLines(doc.text);
  const mode = preview ? "Write" : "Preview";
  const switchMode = () => {
    if (history.covered) history.toggle();
    if (!preview && area.current) beforePreview.current = [area.current.scrollTop, area.current.scrollLeft];
    setFind(0);
    setPreview(!preview);
  };

  return html`
    <${Bar} class="editing-bar">${where}
      <span class="save-state muted" role="status">${state}</span>
      ${!preview && html`<${IconButton} name="search" label="Find" aria-keyshortcuts=${appleKeys() ? "Meta+F" : "Control+F"}
        aria-expanded=${find > 0} disabled=${!doc.ready || history.covered} onClick=${openFind} />`}
      ${kind === "markdown" && html`<${Button} tone="quiet" disabled=${!doc.ready} onClick=${switchMode}>${mode}<//>`}
      <${IconButton} class="history-trigger" name="history" label="History" aria-pressed=${history.open} onClick=${history.toggle} />
      <${Button} tone="quiet" title=${local && !doc.unkept ? "Keep changes in this browser" : undefined} onClick=${finish}>
        ${!local ? "Done" : doc.unkept ? "Close" : "Keep draft"}<//>
      <${Button} tone="primary" busy=${doc.saving} disabled=${history.covered || !doc.ready || !(doc.dirty || doc.deleted)} title="Save (⌘S or Ctrl+S)" onClick=${saveNow}>Save<//>
    <//>
    <div class="file-row"><div class="file-body editor" inert=${history.covered} aria-hidden=${history.covered || undefined}>
      ${doc.deleted && html`<${Notice} tone="warn">This file was moved to the trash. Saving puts it back.<//>`}
      ${doc.unkept && html`<${Notice} tone="warn">This browser cannot keep unsaved changes. Save before you leave.<//>`}
      ${elsewhere && html`<${Notice} tone="warn">Newer changes to this file were typed in another tab. What you see here has not been replaced.<//>`}
      ${doc.restored > 0 && html`<${Restored} time=${doc.restored} onContinue=${() => { doc.restored = 0; doc.emit(); doc.area?.focus(); }} onDiscard=${useTheirs} />`}
      <${DocNotice} doc=${doc} onUseTheirs=${useTheirs} />
      ${doc.error ? html`<${Empty} icon="text" title="This file did not open for editing" action=${html`<${Button} onClick=${() => doc.load()}>Try again<//>`}>${cause(doc.error)}<//>`
        : !doc.ready ? html`<${Loading} label="Opening the file" />`
        : html`${find > 0 && !preview && html`<${Find} handle=${finder} doc=${doc} area=${area} ask=${find} onKeys=${findKeys} onClose=${closeFind} />`}
          <textarea ref=${area} class=${prose ? "editor-text" : wraps ? "editor-code" : "editor-code numbered"} aria-label=${`Text of ${entry.name}`} hidden=${preview}
            wrap=${wraps ? "soft" : "off"} spellcheck=${prose} autocomplete="off" autocapitalize=${prose ? "sentences" : "off"} autocorrect=${prose ? "on" : "off"}
            onInput=${(event) => doc.type(event.target.value)} onKeyDown=${findKeys} />
          ${!wraps && html`<${LineNumbers} area=${area} text=${doc.text} />`}
          ${preview && html`<${Body} text=${doc.text} entry=${entry} kind="markdown" />`}`}
    </div>${aside}</div>`;
}

function lineCount(text) {
  let count = 1;
  for (let at = -1; (at = text.indexOf("\n", at + 1)) >= 0;) count++;
  return count;
}

/** Numbers for the lines in view. Only for text that does not wrap, where every line has the same height. */
function LineNumbers({ area, text }) {
  const box = useRef();
  useLayoutEffect(() => {
    const el = area.current;
    const { lineHeight, paddingTop } = getComputedStyle(el);
    const [height, inset] = [parseFloat(lineHeight), parseFloat(paddingTop)];
    let count = lineCount(text);
    const draw = () => {
      el.parentElement.style.setProperty("--digits", String(count).length);
      const first = Math.max(0, Math.floor((el.scrollTop - inset) / height));
      const last = Math.min(count, first + Math.ceil(el.clientHeight / height) + 1);
      Object.assign(box.current.style, { top: `${el.offsetTop}px`, height: `${el.clientHeight}px` });
      const sheet = box.current.firstChild;
      sheet.style.transform = `translateY(${inset + first * height - el.scrollTop}px)`;
      sheet.textContent = Array.from({ length: Math.max(0, last - first) }, (_, i) => first + i + 1).join("\n");
    };
    const typed = () => {
      count = lineCount(el.value);
      draw();
    };
    draw();
    const watch = new ResizeObserver(draw);
    watch.observe(el);
    el.addEventListener("scroll", draw);
    el.addEventListener("input", typed);
    return () => {
      watch.disconnect();
      el.removeEventListener("scroll", draw);
      el.removeEventListener("input", typed);
    };
  });
  return html`<div ref=${box} class="editor-lines" aria-hidden="true"><div></div></div>`;
}

function Restored({ time, temporary, onContinue, onDiscard }) {
  const age = when(time, useNow());
  return html`<${Notice} tone=${temporary ? "warn" : ""} action=${html`<div class="edit-choices">
      <${Button} tone="quiet" onClick=${onContinue}>Continue<//>
      <${Button} tone="quiet" onClick=${onDiscard}>Discard<//></div>`}>
    ${temporary ? lostOnClose : html`Unsaved draft${age !== "now" && html` <span class="muted">· ${age}</span>`}`}<//>`;
}

function DocNotice({ doc, onUseTheirs }) {
  const { note } = doc;
  if (!note || note.kind === "gone") return null;
  if (note.kind === "failed") return html`<${Notice} tone="error">${note.message}<//>`;
  if (note.kind === "taken") {
    return html`<${Notice} tone="warn" action=${html`<${Button} onClick=${() => doc.save("copy")}>Keep both<//>`}>
      Not saved. ${note.message}<//>`;
  }
  const who = html`<${Name}>${note.who}<//>`;
  if (note.kind === "clash") {
    return html`<${Notice} tone="warn" action=${html`<${Button} disabled=${doc.saving} aria-haspopup="dialog"
      onClick=${(event) => {
        event.currentTarget.focus();
        resolveEdits(doc, note, onUseTheirs);
      }}>Compare<//>`}>
      Not saved. ${note.why || "The file changed again."}<//>`;
  }
  const see = html`<${Button} tone="quiet" onClick=${() => compare(doc.entry, "What changed", note.from, note.to)}>See what changed<//>`;
  return html`<${Notice} tone=${note.kind === "merged" ? "" : "warn"} action=${see}>
    ${note.kind === "merged" ? html`${who} also changed this file. Both changes are in it now.`
      : note.kind === "again" ? html`${who} also changed this file. Save again to put your latest words in with theirs.`
      : note.who === "You" ? "A newer version was saved." : html`${who} saved a new version.`}<//>`;
}
