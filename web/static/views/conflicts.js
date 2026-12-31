import { html, useEffect, useRef, useState } from "../lib/html.js";
import { diffLines, diffNotes } from "../lib/diff.js";
import { Time } from "../lib/entry.js";
import { plural, size, visibleName } from "../lib/format.js";
import { isConflictCopy } from "../lib/kinds.js";
import { freeName, rename, restoreDeleted, restoreRevision, trash } from "../lib/ops.js";
import { readSeparate, sameFiles, separateIDs } from "../lib/separate.js";
import { useSharedNeeds } from "../lib/needs.js";
import { Bar, Modes, inApp } from "../lib/page.js";
import { Link, urlFor } from "../lib/router.js";
import { useChanges, useNow, useStore } from "../lib/store.js";
import { Actor, Button, Icon, Loading, Name, Notice, cause, toast, toastError, useLoad } from "../lib/ui.js";
import { folderOf } from "./activity.js";
import { Diff, isProse } from "./file.js";
import { Preview, readText } from "./preview.js";

const SETTLE = 800;
const VIEWS = [
  ["compare", "Compare"],
  ["original", html`<span class="version-word">Version </span>1`],
  ["copy", html`<span class="version-word">Version </span>2`],
];

const FILE_VIEWS = [
  ["compare", "Compare"],
  ["original", html`<span class="version-word">File </span>1`],
  ["copy", html`<span class="version-word">File </span>2`],
];

const join = (folder, name) => (folder ? `${folder}/${name}` : name);
const originalPath = (copy) => join(folderOf(copy.path), isConflictCopy(copy.name)?.original ?? copy.name);

/** Whether a change can add, remove or rename a second version. */
function couldMatter({ kind, entry, from }) {
  if (entry.copy_of || isConflictCopy(entry.name)) return true;
  if (from && isConflictCopy(from.split("/").at(-1))) return true;
  return entry.kind === "folder" && kind !== "mkdir";
}

export const readCopies = (api, signal) => api.listAll({ recursive: true, glob: "* (conflict *" }, { signal })
  .then(({ entries }) => entries.filter((entry) => entry.kind === "file" && (entry.copy_of || isConflictCopy(entry.name))));

/** The conflict copies in the drive, listed again only when a change could matter. */
export function useCopies(store) {
  const [state, setState] = useState({ copies: [], loading: true });
  const [turn, setTurn] = useState(0);
  const timer = useRef();
  useEffect(() => {
    const controller = new AbortController();
    readCopies(store.api, controller.signal).then(
      (copies) => setState({ copies, loading: false }),
      (error) => controller.signal.aborted || setState((old) => ({ ...old, loading: false, error })),
    );
    return () => controller.abort();
  }, [store, turn]);
  useEffect(() => () => clearTimeout(timer.current), []);
  useChanges(store, (changes) => {
    if (!changes.some(couldMatter)) return;
    clearTimeout(timer.current);
    timer.current = setTimeout(() => setTurn((n) => n + 1), SETTLE);
  });
  return { ...state, reload: () => setTurn((n) => n + 1) };
}

/** On a file that has another version waiting, or that is one. */
export function VersionLink({ entry }) {
  const store = useStore();
  const { copies } = useSharedNeeds();
  const own = isConflictCopy(entry.name);
  const mine = own ? [entry] : copies.filter((copy) => (copy.copy_of ? copy.copy_of === entry.id : originalPath(copy) === entry.path));
  if (!mine.length) return null;
  const href = urlFor("needs", store.info.id, `conflict/${mine[0].id}`);
  const label = own ? "Compare" : plural(mine.length + 1, "version");
  const action = own ? "Compare with original" : mine.length > 1 ? `Compare two of ${label}` : `Compare ${label}`;
  return html`<${Link} class="version-link" href=${href} aria-label=${action} title=${action}
    aria-description=${own ? "This is a conflict copy." : undefined}><${Icon} name="versions" /><span>${label}</span><//>`;
}

async function findOriginal(store, copy, signal) {
  try {
    const found = copy.copy_of ? await store.api.statID(copy.copy_of, signal) : await store.api.stat(originalPath(copy), signal);
    return found.deleted ? null : found;
  } catch (error) {
    if (error.code === "not_found") return null;
    throw error;
  }
}

const failed = (error) => toastError(error.code === "stale" ? new Error("This changed just now. Look again, then choose.") : error);
const undoWith = (store, ops) => ({ action: "Undo", onAction: () => store.api.commit(ops).then(() => toast("Undone."), toastError) });

async function keepOriginal(store, copy, it = "Version 2") {
  const [{ entry }] = (await store.api.commit([trash(copy, store.seq)])).results;
  toast(`${it} is in the trash.`, undoWith(store, [restoreDeleted(entry)]));
}

/** One commit: the original takes the copy's content, and the copy goes to the trash. */
async function useCopy(store, original, copy) {
  const { entry, blocks } = await store.api.manifest(copy.id, copy.rev);
  const put = { kind: "put", id: original.id, path: original.path, base: original.rev, content: { size: entry.size, blocks }, ...(entry.exec ? { exec: true } : {}) };
  const [changed, removed] = (await store.api.commit([put, trash(copy, store.seq)], { message: `Used the second version of ${original.name}` })).results;
  const undo = [restoreDeleted(removed.entry)];
  if (changed.outcome !== "unchanged") undo.unshift(restoreRevision(changed.entry, original.rev));
  toast(`${original.name} now has version 2.`, undoWith(store, undo));
}

/** Gives the copy an ordinary name. */
async function keepBoth(store, copy, it = "Version 2") {
  const folder = folderOf(copy.path);
  const { entries } = await store.api.listAll({ folder });
  const name = freeName(originalPath(copy).split("/").at(-1), new Set(entries.map((entry) => entry.name)));
  const [{ entry }] = (await store.api.commit([rename(copy, name)])).results;
  toast(`${it} is now called ${name}.`, undoWith(store, [{ kind: "move", id: entry.id, base: entry.rev, to: copy.path }]));
}

/** Both versions of a file, line by line, and the choice between them. */
export function ConflictDetail({ copy }) {
  const store = useStore();
  const [busy, setBusy] = useState(false);
  const [turn, setTurn] = useState(0);
  const [reviewFrom, setReviewFrom] = useState(0);
  const [view, setView] = useState("compare");
  useEffect(() => setView("compare"), [copy.id, copy.rev, turn, reviewFrom]);
  const { data, error, loading, reload } = useLoad(async (signal) => {
    const original = await findOriginal(store, copy, signal);
    if (!original) return { original, copy, turn };
    return { ...await compare(store, original, copy, signal), turn };
  }, [copy.id, copy.rev, copy.path, turn]);

  useChanges(store, (changes) => {
    // The list refreshes after a delay. Stop choices as soon as either file changes.
    const next = changes.findLast(({ entry }) => entry.id === copy.id)?.entry;
    if (next && next.rev > copy.rev) setReviewFrom(next.rev);
    const id = copy.copy_of ?? data?.original?.id;
    const first = changes.findLast(({ entry }) => id ? entry.id === id : entry.path === originalPath(copy))?.entry;
    if (first && !next && first.rev > (data?.original?.rev ?? 0)) {
      setTurn((n) => n + 1);
      if (!first.deleted) setReviewFrom((rev) => Math.max(rev, copy.rev));
    }
  });
  const ready = !loading && data?.turn === turn && copy.rev >= reviewFrom
    && data.copy.rev === copy.rev && data.copy.path === copy.path;

  const act = async (choice) => {
    setBusy(true);
    try {
      await choice();
    } catch (failure) {
      failed(failure);
    }
    setBusy(false);
  };
  const made = isConflictCopy(copy.name);
  const name = data?.original?.name ?? made?.original ?? copy.name;
  const { write } = store.info;
  const choose = (label, run, version) => html`<${Button} aria-label=${data.original ? `Keep ${label}` : label}
    aria-describedby=${version && `version-${version}`} disabled=${busy} onClick=${() => act(run)}>
    <span>${data.original && html`<span class="keep-verb">Keep </span>`}${label}</span><//>`;

  return html`<${Bar} class="comparison-bar"><div class="bar-about"><h2 class="bar-title" title=${visibleName(name)}><${Name}>${name}<//></h2>
      <p><${Name}>${folderOf(data?.original?.path ?? copy.path) || store.info.name}<//></p></div>
      ${ready && !reviewFrom && data.original && html`<${Modes} label="View versions" modes=${VIEWS} value=${view} onChange=${setView} />`}
    <//>
    <div class="detail-body">
    ${error ? html`<${Notice} tone="error" action=${html`<${Button} onClick=${reload}>Try again<//>`}>${cause(error)}<//>`
      : !ready ? html`<${Loading} label="Comparing" />`
      : reviewFrom ? html`<${Notice} tone="warn" action=${html`<${Button} onClick=${() => setReviewFrom(0)}>Compare again<//>`}>
          A version changed while you were looking.<//>`
      : !data.original ? html`<p class="pair-note">The original is gone. This is the only version left.
          <${Link} href=${urlFor("files", store.info.id, copy.path, { v: copy.rev })}><${Name}>${copy.name}<//><//></p>
          <${Preview} entry=${copy} rev=${copy.rev} source />`
      : html`<${Comparison} pair=${data} view=${view} />`}
    </div>
    ${write && ready && !reviewFrom && html`<div class="decide keep-versions" role="group" aria-label="Which to keep">${data.original ? html`
      <span class="keep-label" aria-hidden="true">Keep</span>
      ${choose("version 1", () => keepOriginal(store, data.copy), 1)}
      ${choose("version 2", () => useCopy(store, data.original, data.copy), 2)}
      ${choose("both", () => keepBoth(store, data.copy))}` : html`
      ${choose("Keep it", () => keepBoth(store, data.copy, "It"))}
      ${choose("Move to trash", () => keepOriginal(store, data.copy, "It"))}`}</div>`}`;
}

async function compare(store, original, copy, signal) {
  const pair = { original, copy };
  const [a, b] = await Promise.all([original, copy].map((entry) => readText(store, entry, entry.rev, signal)));
  if (a.text === null || b.text === null) return { ...pair, binary: true };
  const cut = a.cut || b.cut;
  return { ...pair, rows: diffLines(a.text, b.text), notes: cut ? [] : diffNotes(a.text, b.text), cut };
}

/** Neither side is a conflict copy. The only decision here is about a local reminder. */
export function SeparateDetail({ path, pair, refresh, refreshing, cancel, dismiss }) {
  const store = useStore();
  const [view, setView] = useState("compare");
  const [changed, setChanged] = useState(false);
  const [checking, setChecking] = useState(false);
  const [failure, setFailure] = useState("");
  const pending = useRef();
  useEffect(() => () => pending.current?.abort(), []);
  const files = pair?.files;
  const [original, copy] = files ?? [];
  const { data, error, loading, reload } = useLoad(async (signal) => {
    if (!original || !copy) return null;
    return compare(store, original, copy, signal);
  }, [original?.rev, original?.path, copy?.rev, copy?.path]);
  useChanges(store, (changes) => {
    if (!changes.some(({ entry, from }) => separateIDs(path).includes(entry.id) ||
      (entry.kind === "folder" && files?.some((file) => file?.path.startsWith(`${from || entry.path}/`))))) return;
    pending.current?.abort();
    setChecking(false);
    setChanged(true);
  });
  const keep = async () => {
    const controller = pending.current = new AbortController();
    setChecking(true);
    setFailure("");
    try {
      // A restore after this read must have a higher revision than the dismissal.
      const seq = original && copy ? undefined : (await store.api.info(controller.signal)).seq;
      const current = await readSeparate(store.api, path, controller.signal);
      if (controller.signal.aborted) return;
      if (sameFiles(files, current)) return dismiss(files, seq);
      setChanged(true);
      refresh();
    } catch (error) {
      if (!controller.signal.aborted) setFailure(error.message);
    }
    setChecking(false);
  };
  const problem = pair?.error ?? error;
  const ready = data && !loading && files && sameFiles([data.original, data.copy], files);
  const remaining = original ?? copy;
  return html`<${Bar} class="comparison-bar"><div class="bar-about"><h2 class="bar-title">Saved separately</h2></div>
    ${ready && !changed && html`<${Modes} label="View files" modes=${FILE_VIEWS} value=${view} onChange=${setView} />`}<//>
    <div class="detail-body">
      ${changed ? html`<${Notice} tone="warn" action=${html`<${Button} disabled=${refreshing} onClick=${() => { setChanged(false); setView("compare"); }}>Compare again<//>`}>
          A file changed while you were looking.<//>`
        : problem ? html`<${Notice} tone="error" action=${html`<${Button} onClick=${pair?.error ? refresh : reload}>Try again<//>`}>${cause(problem)}<//>`
        : !files || loading ? html`<${Loading} label="Comparing" />`
        : !original || !copy ? html`<p class="pair-note">${remaining ? "Only one file is available." : "Neither file is available."}
            ${remaining && html`<${Revision} entry=${remaining} />`}</p>`
        : ready && html`<${Comparison} pair=${data} view=${view} separate />`}
      ${ready && !changed && html`<p class="pair-note">Keeping both clears this reminder in ${inApp ? "the Mac app" : "this browser"}. Neither file changes.</p>`}
      ${failure && html`<${Notice} tone="error">${failure}<//>`}
    </div>
    <div class="decide"><${Button} onClick=${() => { pending.current?.abort(); cancel(); }}>Cancel<//>
      ${!changed && files && !problem && !loading && (ready || !original || !copy) && html`<${Button} disabled=${checking || refreshing} onClick=${keep}>
        ${original && copy ? "Keep both files" : "Dismiss reminder"}<//>`}</div>`;
}

function Revision({ entry }) {
  const store = useStore();
  return html`<${Link} href=${urlFor("files", store.info.id, entry.path, { v: entry.rev, id: entry.id })}><${Name}>${entry.path}<//><//>`;
}

function Comparison({ pair, view, separate }) {
  const store = useStore();
  const now = useNow();
  const { original, copy, binary, cut, notes, rows } = pair;
  const noun = separate ? "file" : "version";
  const side = (number, entry, other) => html`<li id=${`version-${number}`}>
    <span class="version-key" aria-hidden=${separate ? undefined : "true"}>${number}</span>
    ${separate ? html`<${Revision} entry=${entry} />` : html`<${Link} href=${urlFor("files", store.info.id, entry.path, { v: entry.rev })} title=${visibleName(entry.path)}>Version ${number}<//>`}
    <span class="muted">${separate && `Revision ${entry.rev} · `}<${Actor} actor=${entry.actor} me=${store.me} full /> · <${Time} at=${entry.mod_time} now=${now} short />
      ${Date.parse(entry.mod_time) > Date.parse(other.mod_time) && " (newer)"}</span>
    ${(cut || binary) && html`<span><a download href=${store.api.fileURL(entry.path, { rev: entry.rev, id: entry.id, download: true })}
      aria-label=${`Download ${noun} ${number}`}>Download ${size(entry.size)}</a></span>`}</li>`;
  const preview = view === "original" ? original : view === "copy" ? copy : null;
  // Diff reports equality when all visible rows match. A prefix cannot establish that.
  const showDiff = rows && ((!cut && !notes.length) || rows.some((row) => row.kind !== "same"));
  return html`<div class="pair-note">
      <ul aria-label="Last changed by">${side(1, original, copy)}${side(2, copy, original)}</ul>
    </div>
    ${preview ? html`<${Preview} entry=${preview} rev=${preview.rev} source />`
      : binary ? html`<p class="pair-note">Choose a ${noun} to preview it.</p>`
      : html`${cut && html`<p class="pair-note">Only the start of each file is compared. Download both ${noun}s to see the rest.</p>`}
        ${notes.map((note) => html`<p class="pair-note">${note}</p>`)}
        ${showDiff && html`<${Diff} rows=${rows} words=${isProse(original)} sides />`}`}`;
}
