import { html, useEffect, useMemo, useRef, useState } from "../lib/html.js";
import { MAX_OPS } from "../lib/api.js";
import { linkTo } from "../lib/actions.js";
import { EntryIcon, ICONS, LastChange, PickedList, Time } from "../lib/entry.js";
import { globForSearch, plural, visibleName, whenClock, whenExact } from "../lib/format.js";
import { decodeText, kindOf } from "../lib/kinds.js";
import { Lines, List } from "../lib/list.js";
import { checkName, commitBatches, freeName, restoreDeleted, trash } from "../lib/ops.js";
import { Bar, Nav, Split, Title } from "../lib/page.js";
import { placesApart } from "../lib/places-apart.js";
import { useShowInFolder } from "../lib/places.js";
import { navigate, parse, place, urlFor, useRoute } from "../lib/router.js";
import { useChanges, useNow, useStore } from "../lib/store.js";
import { Actor, Button, Empty, Loading, Name, Notice, cause, openMenu, reason, toast, toastError, useLoad } from "../lib/ui.js";
import { folderOf } from "./activity.js";
import { Body } from "./preview.js";

const PAGE = 100;
const HISTORY_PAGE = 1000;
const PREVIEW = 256 << 10;
const INSIDE = 100;
const EVERY = { deleted: true, recursive: true };

const newestFirst = (a, b) => b.rev - a.rev || a.path.localeCompare(b.path);

/** Takes what one change from the feed says into a set of trashed entries. */
function applyChange(entries, { kind, entry }) {
  if (kind === "delete") entries.set(entry.id, entry);
  else if (!entry.deleted && entries.get(entry.id)?.rev <= entry.rev) entries.delete(entry.id);
}

/**
 * What is in the trash, kept up to date. The history says what went last, so the first rows come from it.
 * The listing, which is by path, gives the whole of it in the background.
 * @returns {{entries: Map<string, object>, version: number, complete: boolean, walked: boolean, times: Map<number, string>, error?: Error, reload: () => void}}
 */
function useTrash(store, wanted) {
  const [version, setVersion] = useState(0);
  const [turn, setTurn] = useState(0);
  const redraw = () => setVersion((n) => n + 1);
  const times = useRef(new Map());
  const blank = () => ({ found: new Map(), seen: new Set(), before: undefined, walked: Boolean(store.info.prefix), walking: false, listed: null, missed: [] });
  const data = useRef(null);
  data.current ??= blank();

  useEffect(() => {
    const controller = new AbortController();
    const own = data.current = turn ? { ...blank(), found: data.current.found, seen: data.current.seen } : data.current;
    own.signal = controller.signal;
    redraw();
    store.api.listAll(EVERY, { signal: controller.signal }).then(({ entries }) => {
      own.listed = new Map(entries.map((entry) => [entry.id, entry]));
      for (const change of own.missed) applyChange(own.listed, change);
      own.missed = [];
      redraw();
    }, (error) => {
      if (controller.signal.aborted) return;
      own.error = error;
      redraw();
    });
    return () => controller.abort();
  }, [store, turn]);

  useEffect(() => {
    const own = data.current;
    // A walk already under way reads this, so that asking for more while it runs is not lost.
    own.wanted = wanted;
    if (own.walking) return;
    own.walking = true;
    (async () => {
      while (!own.walked && !own.listed && own.found.size < own.wanted && !own.signal.aborted) {
        const page = await store.api.history({ before: own.before, limit: HISTORY_PAGE }, own.signal);
        for (const change of page.changes) {
          if (change.kind === "delete") times.current.set(change.entry.rev, change.time);
          // Newest first, so only the first change seen says what became of an entry.
          if (own.seen.has(change.entry.id)) continue;
          own.seen.add(change.entry.id);
          if (change.kind === "delete") own.found.set(change.entry.id, change.entry);
        }
        own.before = page.next;
        own.walked = !page.more;
        redraw();
      }
    })().catch(() => { /* the listing still shows everything, or says what went wrong */ })
      .finally(() => { own.walking = false; });
  }, [store, wanted, turn]);

  const update = (changes) => {
    const own = data.current;
    for (const change of changes) {
      if (change.kind === "delete") times.current.set(change.entry.rev, change.time);
      own.seen.add(change.entry.id);
      applyChange(own.found, change);
      if (own.listed) applyChange(own.listed, change);
      else own.missed.push(change);
    }
    redraw();
  };
  useChanges(store, update);
  const retire = (restored) => update(restored.map((entry) => ({ kind: "restore", entry })));

  const { listed, found, walked, error } = data.current;
  return { entries: listed ?? found, version, complete: Boolean(listed), walked, error, times: times.current, retire, reload: () => setTurn((n) => n + 1) };
}

/** The deleted entries whose name contains `text`, or null while they are being looked for. */
function useMatches(store, text) {
  const [state, setState] = useState({ text: "" });
  const [turn, setTurn] = useState(0);
  const pending = useRef(null);
  useEffect(() => {
    if (!text) return;
    const controller = new AbortController();
    const timer = setTimeout(() => {
      // Restores can arrive while the search is reading an older snapshot.
      const missed = pending.current = [];
      store.api.listAll({ ...EVERY, glob: globForSearch(text) }, { signal: controller.signal }).then(
        ({ entries }) => {
          if (controller.signal.aborted) return;
          pending.current = null;
          const matches = new Map(entries.map((entry) => [entry.id, entry]));
          for (const change of missed) applyChange(matches, change);
          setState({ text, entries: matches });
        },
        (error) => {
          if (controller.signal.aborted) return;
          pending.current = null;
          setState({ text, error });
        },
      );
    }, 150);
    return () => {
      clearTimeout(timer);
      controller.abort();
      pending.current = null;
    };
  }, [store, text, turn]);
  const update = (changes) => {
    for (const change of changes) pending.current?.push(change);
    setState((old) => {
      if (!old.entries) return old;
      const entries = new Map(old.entries);
      for (const change of changes) applyChange(entries, change);
      return entries.size === old.entries.size ? old : { ...old, entries };
    });
  };
  useChanges(store, (changes) => {
    if (!text) return;
    if (changes.some((change) => change.kind === "delete")) return setTurn((n) => n + 1);
    update(changes);
  });
  const retire = (restored) => update(restored.map((entry) => ({ kind: "restore", entry })));
  return state.text === text ? { entries: state.entries ?? null, error: state.error, retire, reload: () => setTurn((n) => n + 1) } : { entries: null, retire };
}

/**
 * When the rows on screen were deleted, looked up as they come into view. One page of history covers many of them.
 * @returns {(rev: number) => void} asks for one
 */
function useDeletionTimes(store, times) {
  const [, redraw] = useState(0);
  const waiting = useRef(new Set());
  const timer = useRef(0);
  const running = useRef(new AbortController());
  useEffect(() => () => { clearTimeout(timer.current); running.current.abort(); }, []);
  const look = async () => {
    let need = [...waiting.current].filter((rev) => !times.has(rev));
    waiting.current.clear();
    for (let asked = 0; need.length && asked < 10; asked++) {
      const page = await store.api.history({ before: Math.max(...need) + 1, limit: 1000 }, running.current.signal);
      for (const change of page.changes) times.set(change.seq, change.time);
      need = need.filter((rev) => page.more && rev < page.next && !times.has(rev));
      redraw((n) => n + 1);
    }
  };
  return (rev) => {
    if (times.has(rev)) return;
    waiting.current.add(rev);
    clearTimeout(timer.current);
    timer.current = setTimeout(() => look().catch(() => { /* the order still says which came last */ }), 40);
  };
}

function DeletedAt({ entry, times, onNeed, now, clock }) {
  const time = times.get(entry.rev);
  useEffect(() => { if (!time) onNeed(entry.rev); }, [entry.rev, time]);
  if (!time) return null;
  return clock ? html`<time datetime=${time} title=${whenExact(time)}>${whenClock(time, now)}</time>` : html`<${Time} at=${time} now=${now} short />`;
}

/** Only a parent restored in this operation can bypass a file blocking its old path. */
export async function restoreFolder(api, entry, restoredParent = false) {
  const orMissing = (error) => { if (error.code !== "not_found") throw error; };
  if (!restoredParent) {
    let path = "";
    for (const name of folderOf(entry.path).split("/")) {
      path = path ? `${path}/${name}` : name;
      const current = await api.stat(path).catch(orMissing);
      if (!current) break;
      if (current.kind !== "folder") return { blocked: path };
    }
  }
  const parent = await api.statID(entry.parent).catch(orMissing);
  return parent?.kind === "folder" && parent.id === entry.parent && !parent.deleted ? { folder: parent.path } : {};
}

// This notice can outlive the Trash view. Hide the jump after leaving and keep Undo.
function RestoredLocation({ store, entry }) {
  const route = useRoute();
  const show = useShowInFolder(store, route.url);
  if (route.view !== "trash" || route.drive !== store.info.id) return null;
  return html` <button class="link show-restored" type="button" aria-description=${visibleName(entry.path)}
    onClick=${() => show(entry.id)}>Show in folder</button>`;
}

/**
 * Puts deleted entries back. One whose old name is taken gets a free one.
 * @returns {Promise<{done: object[], remaining: object[], already: object[], issues: Map<string, string>, renamed: number, movedTo: string[], error: Error|null}>}
 */
export async function putBack(store, entries, restored = []) {
  // A parent was deleted after its children. In one commit the shorter path comes first.
  let waiting = [...entries].sort(newestFirst).map((entry) => ({ entry, folder: folderOf(entry.path), name: entry.name, tries: 0 }));
  const folders = new Map(restored.filter((entry) => entry.kind === "folder").map((entry) => [entry.id, entry.path]));
  const followed = new Set();
  const taken = new Map();
  const done = [];
  const remaining = [];
  const already = [];
  const issues = new Map();
  let seq = 0;
  let renamed = 0;
  let failure = null;

  const target = (item, map = folders) => {
    const folder = map.get(item.entry.parent) ?? item.folder;
    return folder ? `${folder}/${item.name}` : item.name;
  };
  const operation = (item, map) => {
    const { entry } = item;
    const to = target(item, map);
    if (entry.kind === "folder") map.set(entry.id, to);
    if (entry.parent === "root") return restoreDeleted(entry, to === entry.path ? undefined : to);
    // Only an explicit destination checks the parent ID instead of creating missing folders.
    if (!entry.parent) throw new Error("Couldn’t find the original folder. Try again.");
    return { ...restoreDeleted(entry, to), folder: entry.parent };
  };

  const namesIn = async (folder, refresh = false) => {
    if (refresh || !taken.has(folder)) {
      const found = await store.api.listAll({ folder }).catch((error) => {
        if (error.code === "not_found") return { entries: [] };
        throw error;
      });
      taken.set(folder, new Set(found.entries.map((entry) => entry.name)));
    }
    return taken.get(folder);
  };

  const rewritePrefix = (oldPrefix, nextPrefix) => {
    if (!oldPrefix || oldPrefix === nextPrefix) return;
    for (const other of waiting) {
      if (other.folder === oldPrefix || other.folder.startsWith(`${oldPrefix}/`)) {
        other.folder = nextPrefix + other.folder.slice(oldPrefix.length);
      }
    }
  };

  const skipWithDescendants = (match, message) => {
    const skipped = new Set();
    const blocked = new Set();
    let added = true;
    while (added) {
      added = false;
      for (const other of waiting) {
        if (skipped.has(other)) continue;
        if (match(other) || blocked.has(other.entry.parent)) {
          skipped.add(other);
          remaining.push(other.entry);
          issues.set(other.entry.id, message);
          if (other.entry.kind === "folder") {
            blocked.add(other.entry.id);
            added = true;
          }
        }
      }
    }
    waiting = waiting.filter((other) => !skipped.has(other));
  };

  try {
    while (waiting.length) {
      const batch = waiting.slice(0, MAX_OPS);
      const batchFolders = new Map(folders);
      try {
        const answer = await store.api.commit(batch.map((item) => operation(item, batchFolders)));
        let confirmed = 0;
        for (const [i, item] of batch.entries()) {
          const { entry, outcome } = answer.results[i] ?? {};
          if (outcome === "applied" && entry?.id === item.entry.id && entry.rev === answer.seq && !entry.deleted) {
            done.push(entry);
            if (entry.kind === "folder") folders.set(entry.id, entry.path);
            if (entry.name !== item.entry.name) renamed++;
            confirmed++;
          } else if (outcome === "unchanged" && entry?.id === item.entry.id && !entry.deleted) {
            already.push(entry);
            if (entry.kind === "folder") folders.set(entry.id, entry.path);
            failure ??= new Error("Some items changed. Check the trash and try again.");
          } else {
            failure = new Error("Some items changed. Check the trash and try again.");
            remaining.push(item.entry);
            issues.set(item.entry.id, failure.message);
          }
        }
        waiting = waiting.slice(batch.length);
        // Only consecutive restores can advance an earlier folder’s Undo past our own changes.
        if (confirmed !== batch.length) break;
        if (!seq || answer.seq === seq + 1) seq = answer.seq;
      } catch (error) {
        const item = batch[error.op ?? 0];
        const { entry } = item;
        const to = target(item, batchFolders);
        if (error.code === "stale" && !error.current && entry.parent !== "root" && !followed.has(entry.parent)) {
          const { folder, blocked } = await restoreFolder(store.api, entry, folders.has(entry.parent));
          if (folder && folder !== folderOf(to)) {
            rewritePrefix(folderOf(to), folder);
            folders.set(entry.parent, folder);
            followed.add(entry.parent);
            continue;
          }
          failure = blocked
            ? new Error(`Couldn’t put back ${visibleName(entry.name)}. Rename ${visibleName(blocked)} and try again.`)
            : new Error(`Couldn’t put back ${visibleName(entry.name)}. Put back the original folder first.`);
          skipWithDescendants((other) => other.entry.parent === entry.parent, failure.message);
        } else if (error.code === "exists" && item.tries++ < 10) {
          const parentFolder = folderOf(to);
          const names = await namesIn(parentFolder, item.tries > 1);
          const busy = new Set(names);
          busy.add(item.name);
          for (const other of waiting) {
            if (other !== item && folderOf(target(other, batchFolders)) === parentFolder) busy.add(other.name);
          }
          const candidate = freeName(entry.name, busy);
          // A long extension can leave no room for even one letter and a number.
          if (checkName(candidate)) {
            failure = new Error("The name is too long to add a number. Free the original name in Files or leave this item in the trash.");
            skipWithDescendants((other) => other === item, failure.message);
            continue;
          }
          item.name = candidate;
          names.add(item.name);
          if (entry.kind === "folder") {
            // A subfolder can come back with its ancestor. Its path is a hint, still checked by ID.
            const nextTo = target(item, batchFolders);
            for (const other of waiting) {
              if (other.folder.startsWith(`${to}/`)) other.folder = nextTo + other.folder.slice(to.length);
            }
          }
        } else if (error.code === "stale" && error.current?.id === entry.id && !error.current.deleted) {
          failure = error;
          already.push(error.current);
          if (error.current.kind === "folder") {
            rewritePrefix(to, error.current.path);
            folders.set(error.current.id, error.current.path);
            followed.add(error.current.id);
          }
          waiting = waiting.filter((other) => other !== item);
        } else if (error.code === "stale" || error.code === "exists") {
          failure = error;
          skipWithDescendants((other) => other === item, reason(error));
        } else {
          throw error;
        }
      }
    }
  } catch (error) {
    failure = error;
  }

  for (const item of waiting) {
    remaining.push(item.entry);
    if (failure) issues.set(item.entry.id, issues.get(item.entry.id) ?? reason(failure));
  }

  if (failure) toastError(failure);
  if (!done.length) return { done, remaining, already, issues, renamed, movedTo: [], error: failure };
  const what = done.length === 1 ? done[0].name : plural(done.length, "item");
  const note = !renamed ? "" : done.length === 1 ? " The old name was taken." : ` ${plural(renamed, "item")} got a new name because the old one was taken.`;
  const summary = !failure ? what : `${done.length.toLocaleString("en-US")} of ${plural(entries.length, "item")}`;
  const location = failure && renamed && done.length === 1 ? ` Restored as ${visibleName(what)}.` : note;
  const movedTo = [...new Set(done.filter((entry) => followed.has(entry.parent)).map((entry) => folderOf(entry.path)))];
  const destination = movedTo.length ? ` Restored to ${visibleName(movedTo[0])}${movedTo.length > 1 ? ` and ${plural(movedTo.length - 1, "other folder")}` : ""}.` : "";
  const message = `Put back ${visibleName(summary)}.${location}${destination}`;
  const receipt = !failure && entries.length === 1
    ? html`<span class="restore-summary" title=${message}>${message}</span><${RestoredLocation} store=${store} entry=${done[0]} />`
    : message;
  toast(receipt, {
    action: "Undo",
    onAction: async () => {
      const ops = [...done].reverse().map((entry) => trash(entry, Math.max(entry.rev, seq)));
      const { results, error } = await commitBatches(store.api, ops);
      if (!error) return toast(`Moved ${what} to the trash again.`);
      if (!results.length) return toastError(error);
      toast(`Moved ${results.length.toLocaleString("en-US")} of ${plural(done.length, "item")} to the trash again. ${reason(error)}`, { tone: "error" });
    },
  });
  return { done, remaining, already, issues, renamed, movedTo, error: failure };
}

function mergeUnique(first, second) {
  const seen = new Map();
  for (const entry of first) seen.set(entry.id, entry);
  for (const entry of second) seen.set(entry.id, entry);
  return [...seen.values()];
}

function recoveryGuidance(recovery) {
  const notes = [...recovery.issues.values(), recovery.error ? reason(recovery.error) : ""];
  if (notes.some((text) => text.includes("Rename ") && text.includes("try again"))) {
    return "Rename the item blocking the old path in Files, then put back the remaining items.";
  }
  if (notes.some((text) => text.includes("original folder first"))) {
    return "Include the original deleted folder, then put back the remaining items.";
  }
  return "Put back remaining retries only the original deletions. Review any newer deletions separately.";
}

function RecoveryLists({ recovery, driveName, limit }) {
  const { restored, remaining, already, issues, error } = recovery;
  const stopping = error ? reason(error) : "";
  return html`
    ${restored.length > 0 && html`<ul class="left trash-inside" aria-label="Restored items">
      ${restored.slice(0, limit).map((entry) => html`<li key=${entry.id}><${EntryIcon} entry=${entry} /> <${Name}>${entry.name}<//> <span class="muted">to <${Name}>${folderOf(entry.path) || driveName}<//></span></li>`)}
      ${restored.length > limit && html`<li class="muted">And ${(restored.length - limit).toLocaleString("en-US")} more</li>`}
    </ul>`}
    ${already.length > 0 && html`<p class="muted">${plural(already.length, "item")} already put back earlier.</p>`}
    <p><b>${plural(remaining.length, "item")} still in the trash.</b>${stopping && ` ${stopping}`}</p>
    <ul class="left trash-inside" aria-label="Remaining items">
      ${remaining.slice(0, limit).map((entry) => {
        const why = issues.get(entry.id);
        return html`<li key=${entry.id}><${EntryIcon} entry=${entry} /> <${Name}>${entry.name}<//> <span class="muted">from <${Name}>${folderOf(entry.path) || driveName}<//>${why && why !== stopping ? ` — ${why}` : ""}</span></li>`;
      })}
      ${remaining.length > limit && html`<li class="muted">And ${(remaining.length - limit).toLocaleString("en-US")} more</li>`}
    </ul>
    <p class="muted">${recoveryGuidance(recovery)}</p>`;
}

function recoveryHeadline({ total, restored, renamed, movedTo }) {
  const parts = [`Put back ${restored.length.toLocaleString("en-US")} of ${plural(total, "item")}.`];
  if (renamed) parts.push(renamed === 1 ? "1 item got a new name because the old one was taken." : `${plural(renamed, "item")} got a new name because the old one was taken.`);
  if (movedTo.length) parts.push(`Restored to ${visibleName(movedTo[0])}${movedTo.length > 1 ? ` and ${plural(movedTo.length - 1, "other folder")}` : ""}.`);
  return parts.join(" ");
}

function RecoveryNotice({ recovery, driveName, busy, disabled, onResume, onDismiss }) {
  return html`<${Notice} tone="warn">
    <p><b>${recoveryHeadline(recovery)}</b></p>
    <${RecoveryLists} recovery=${recovery} driveName=${driveName} limit=${3} />
    <div class="actions">
      <${Button} tone="primary" busy=${busy} disabled=${disabled} onClick=${onResume}>Put back remaining<//>
      <${Button} disabled=${busy} onClick=${onDismiss}>Dismiss<//>
    </div>
  <//>`;
}

function RecoveryDetail({ recovery, driveName, busy, disabled, onResume, onDismiss }) {
  return html`<${Bar} class="recovery-bar"><div class="bar-about"><h2 class="bar-title">Put back paused</h2></div>
      <${Button} disabled=${busy} onClick=${onDismiss}>Dismiss<//>
      <${Button} tone="primary" busy=${busy} disabled=${disabled} onClick=${onResume}>Put back remaining<//><//>
    <div class="file-body">
      <${Notice} tone="warn">
        <p>${recoveryHeadline(recovery)}</p>
        <${RecoveryLists} recovery=${recovery} driveName=${driveName} limit=${5} />
      <//>
    </div>`;
}

// Restoring a file and deleting it again keeps the ID but changes the deletion.
const deletions = (entries) => new Map(entries.map(({ id, rev }) => [id, rev]));

export function TrashView({ route }) {
  const store = useStore();
  const now = useNow();
  const [query, setQuery] = useState("");
  const [picked, setPicked] = useState(() => new Map());
  const [allThrough, setAllThrough] = useState(0);
  const wantAll = Boolean(allThrough);
  const [busy, setBusy] = useState(false);
  const [recovery, setRecovery] = useState(null);
  const grid = useRef();
  const field = useRef();
  const refocus = useRef();
  const base = urlFor("trash", store.info.id);
  const address = (entry) => urlFor("trash", store.info.id, "", { item: entry.id, rev: entry.rev });
  const item = route.query.get("item");
  const rev = route.query.get("rev");
  const trashed = useTrash(store, PAGE);
  const text = query.trim();
  const matches = useMatches(store, text);
  const entries = text ? matches.entries : trashed.entries;
  const complete = text ? Boolean(matches.entries) : trashed.complete;
  const error = text ? matches.error : trashed.error;
  const rows = useMemo(() => [...(entries?.values() ?? [])].sort(newestFirst), [entries, trashed.version]);
  const target = item && entries?.get(item);
  const linked = target && (rev === null || String(target.rev) === rev) ? target : undefined;
  const selection = useMemo(() => {
    if (item) return linked ? [linked] : [];
    return picked.size ? rows.filter((entry) => picked.get(entry.id) === entry.rev) : [];
  }, [rows, item, linked, picked]);
  const chosen = useMemo(() => new Set(selection.map((entry) => entry.id)), [selection]);
  const apart = useMemo(() => placesApart(rows), [rows]);
  // Copies of one file differ only in when they were deleted.
  const copies = useMemo(() => {
    const seen = new Set();
    return new Set(rows.filter(({ path }) => seen.has(path) || !seen.add(path)).map(({ path }) => path));
  }, [rows]);
  const { write } = store.info;
  const { times } = trashed;
  const needTime = useDeletionTimes(store, times);
  // The last item of a batch passing through the list is not a new preview request.
  const opened = selection.length === 1 && !wantAll && (!busy || item || picked.size === 1) ? selection[0] : undefined;
  // The paused batch owns the detail pane until the user picks something else,
  // for example a deleted file together with the folder needed to restore it.
  const retryInList = Boolean(opened) || (recovery && selection.length > 1 &&
    (selection.length !== recovery.remaining.length || recovery.remaining.some(({ id }) => !chosen.has(id))));

  useEffect(() => { document.title = `Trash - ${store.info.name} - Bonito Drive`; }, [store.info.name]);
  useEffect(() => {
    if (!linked) return;
    if (rev === null) navigate(address(linked), { replace: true });
    grid.current?.reveal(linked.id, false);
  }, [linked?.id, rev]);
  useEffect(() => {
    if (!allThrough || !complete) return;
    setPicked(deletions(rows.filter((entry) => entry.rev <= allThrough)));
    setAllThrough(0);
  }, [allThrough, complete]);

  useChanges(store, (changes) => {
    setRecovery((old) => {
      if (!old) return old;
      const restoredById = new Map(old.restored.map((entry) => [entry.id, entry]));
      const alreadyById = new Map(old.already.map((entry) => [entry.id, entry]));
      let remaining = old.remaining;
      let changed = false;
      for (const { kind, entry } of changes) {
        if (kind === "delete") {
          if (restoredById.delete(entry.id)) changed = true;
        } else if (!entry.deleted) {
          if (remaining.some((one) => one.id === entry.id)) {
            remaining = remaining.filter((one) => one.id !== entry.id);
            alreadyById.set(entry.id, entry);
            changed = true;
          }
        }
      }
      if (!changed) return old;
      if (!remaining.length) return null;
      return { ...old, restored: [...restoredById.values()], already: [...alreadyById.values()], remaining };
    });
  });

  useEffect(() => {
    if (!refocus.current || item) return;
    refocus.current = false;
    const focus = document.activeElement;
    if (rows.length && (focus === document.body || focus?.matches("main"))) grid.current?.focusRow();
  });

  const pick = (ids, { all = false } = {}) => {
    if (item) navigate(base, { replace: true });
    // Only an explicit Select all includes later pages. Exclude newer deletions.
    setAllThrough(all && !complete ? rows[0].rev : 0);
    setPicked(deletions(rows.filter((entry) => ids.has(entry.id))));
  };
  const filter = (value) => {
    setQuery(value);
    pick(new Set());
  };
  const clear = () => {
    filter("");
    field.current.focus();
  };
  const searchKey = (event) => {
    if (event.isComposing) return;
    if (event.key === "Escape") clear();
    else if (event.key === "ArrowDown" && rows.length) {
      grid.current?.focusRow(rows[0].id);
      pick(new Set([rows[0].id]));
    }
    else return;
    event.preventDefault();
  };
  const restore = async (list, { resuming = false } = {}) => {
    const { at, back } = place();
    setBusy(true);
    const result = await putBack(store, list, resuming ? [...recovery.restored, ...recovery.already] : []);
    const retired = [...result.done, ...result.already];
    if (retired.length) {
      trashed.retire(retired);
      matches.retire(retired);
    }
    if (place().at === at && parse(location).url === route.url) {
      // Keep the original IDs and revisions even if the first request failed.
      // A failed attempt to restore a missing parent must not replace an existing retry.
      if (result.remaining.length && (!recovery || result.done.length || resuming)) {
        setRecovery((old) => resuming && old ? {
          total: old.total,
          restored: mergeUnique(old.restored, result.done),
          already: mergeUnique(old.already, result.already),
          remaining: result.remaining,
          issues: result.issues,
          error: result.error,
          renamed: old.renamed + result.renamed,
          movedTo: [...new Set([...old.movedTo, ...result.movedTo])],
        } : {
          total: list.length,
          restored: result.done,
          already: result.already,
          remaining: result.remaining,
          issues: result.issues,
          error: result.error,
          renamed: result.renamed,
          movedTo: result.movedTo,
        });
        // One leftover row would open its preview instead of the recovery details.
        setPicked(deletions(result.remaining.length === 1 ? [] : result.remaining));
      } else if (result.done.length || result.already.length) {
        refocus.current = true;
        setPicked(new Map());
        if (resuming) {
          setRecovery(null);
        } else {
          const doneIds = new Set(retired.map((entry) => entry.id));
          setRecovery((old) => {
            if (!old) return null;
            const remaining = old.remaining.filter((entry) => !doneIds.has(entry.id));
            const pending = new Set(old.remaining.map((entry) => entry.id));
            const restored = result.done.filter((entry) => pending.has(entry.id));
            return remaining.length ? { ...old, restored: mergeUnique(old.restored, restored), remaining } : null;
          });
        }
        if (linked) {
          if (back) history.back();
          else navigate(base, { replace: true });
        }
      }
    }
    setBusy(false);
  };
  const resume = () => {
    if (!recovery?.remaining.length || busy) return;
    // A second deletion has a new revision, even when the file ID is unchanged.
    restore(recovery.remaining, { resuming: true });
  };
  const placeOf = (entry) => {
    const full = folderOf(entry.path) || store.info.name;
    return html`<span title=${visibleName(full)}><${Name}>${apart.get(entry.path) || full}<//></span>`;
  };
  const deletedAt = (entry) => html`<${DeletedAt} entry=${entry} times=${times} onNeed=${needTime} now=${now} clock=${copies.has(entry.path)} />`;
  const columns = useMemo(() => [
    { id: "name", label: "Name", cell: (entry, _, two) => {
      const name = html`<span class="name"><${Name}>${entry.name}<//></span>`;
      const meta = two && html`<span class="trash-meta">
        <span>${placeOf(entry)}, <${Actor} actor=${entry.actor} me=${store.me} /></span>${deletedAt(entry)}
      </span>`;
      return html`<${EntryIcon} entry=${entry} />${two ? html`<${Lines} under=${meta}>${name}<//>` : name}`;
    } },
    { id: "folder", label: "Was in", width: 150, min: 400, cell: placeOf },
    { id: "who", label: "Deleted by", width: 104, min: 520, cell: (entry) => html`<${Actor} actor=${entry.actor} me=${store.me} />` },
    { id: "changed", label: "When", width: copies.size ? 140 : 92, min: 400, cell: deletedAt },
  ], [now, trashed.version, apart, copies]);

  const nothing = !query && !rows.length && (complete || error);
  const again = html`<${Button} onClick=${text ? matches.reload : trashed.reload}>Try again<//>`;
  const list = html`<${Bar} class="trash-bar"><${Nav}><${Title}>Trash<//><//>
      ${!nothing && html`<input ref=${field} type="search" class="filter" aria-label="Search the trash" placeholder="Search" autocomplete="off" spellcheck=${false}
        value=${query} onInput=${(event) => filter(event.target.value)} onKeyDown=${searchKey} />`}
    <//>
    ${error && rows.length > 0 && html`<${Notice} tone="error" action=${again}>${cause(error)}<//>`}
    ${recovery && retryInList && html`<${RecoveryNotice} recovery=${recovery} driveName=${store.info.name} busy=${busy} disabled=${wantAll} onResume=${resume} onDismiss=${() => setRecovery(null)} />`}
    ${rows.length ? html`<${List} label="Deleted files and folders" rows=${rows} columns=${columns} picked=${chosen} onPick=${pick} nameOf=${(entry) => entry.name} handle=${grid}
        tall onOpen=${(row) => !chosen.size && pick(new Set([row.id]))}
        onMenu=${write && ((chosen, at) => openMenu(at, [{ label: "Put back", disabled: busy || wantAll, onSelect: () => restore(chosen) }]))} />`
      : !complete && !error ? html`<${Loading} label=${text ? "Searching the trash" : "Opening the trash"} />`
      : error ? html`<${Empty} role="alert" icon=${text ? "search" : "trash"} title=${text ? "The search did not finish" : "The trash did not open"} action=${again}>${cause(error)}<//>`
      : html`<${Empty} icon=${text ? "search" : "trash"} title=${text ? "Nothing in the trash matches" : "The trash is empty"}
          action=${text && html`<${Button} onClick=${clear}>Clear search<//>`}>${!text && "Deleted files and folders stay here until you put them back."}<//>`}`;
  const act = (chosen) => write && html`<${Button} busy=${busy} disabled=${wantAll} onClick=${() => restore(chosen)}>Put back<//>`;
  const detail = opened ? html`<${LastVersion} key=${`${opened.id}/${opened.rev}`} entry=${opened} time=${times.get(opened.rev)} action=${act([opened])} />`
    : item ? html`<${Bar} />${target || complete
      ? html`<${Empty} icon="trash" title="This deletion is unavailable">${target ? "This item was deleted again." : "It may already have been put back."}<//>`
      : !error && html`<${Loading} label="Finding the deletion" />`}`
    : recovery && !retryInList ? html`<${RecoveryDetail} recovery=${recovery} driveName=${store.info.name} busy=${busy} disabled=${wantAll} onResume=${resume} onDismiss=${() => setRecovery(null)} />`
    : selection.length ? html`<${Bar}><h2 class="bar-title" role="status">${wantAll ? "Selecting everything" : `${plural(selection.length, "item")} selected`}</h2>${act(selection)}<//>
        <${PickedList} entries=${selection} />`
    : html`<${Bar} />${rows.length > 0 && html`<${Empty} icon="trash" title="Select an item to preview it" />`}`;
  return html`<${Split} list=${list} detail=${detail}
    hideDetail=${!item && !recovery && !rows.length && (complete || error)} />`;
}

/** A folder and some of its children can be deleted separately in the same commit. */
async function folderContents(api, folder, signal) {
  const { changes } = await api.history({ before: folder.rev + 1, limit: 1 }, signal);
  const batch = changes.filter((one) => one.seq === folder.rev).reverse();
  const first = batch.find((one) => one.entry.id === folder.id);
  const changed = new Map(batch.map(({ entry }) => [entry.id, entry]));
  const entries = [...changed.values()].filter((one) => one.parent === folder.id && !one.deleted);
  let cursor;
  if (folder.rev > 1 && first?.kind !== "mkdir") {
    do {
      const page = await api.list({ folder: first?.from || folder.path, asOf: folder.rev - 1, limit: INSIDE, cursor }, signal);
      entries.push(...page.entries.filter((one) => one.parent === folder.id && !changed.has(one.id)));
      cursor = page.cursor;
    } while (cursor && entries.length < INSIDE);
  }
  entries.sort((a, b) => a.name.localeCompare(b.name));
  return { entries: entries.slice(0, INSIDE), more: Boolean(cursor) || entries.length > INSIDE };
}

function Inside({ entries, more }) {
  if (!entries.length) return html`<${Empty} icon="folder" title="This folder is empty" />`;
  return html`<ul class="short trash-inside" aria-label="In this folder">
    ${entries.map((one) => html`<li key=${one.id}><${EntryIcon} entry=${one} /><${Name}>${one.name}<//></li>`)}
    ${more && html`<li class="muted">And more</li>`}
  </ul>`;
}

/** The last version of a deleted file, or what was in a deleted folder. */
function LastVersion({ entry, time, action }) {
  const store = useStore();
  const now = useNow();
  const folder = entry.kind === "folder";
  const { data, error } = useLoad(async (signal) => {
    if (folder) return folderContents(store.api, entry, signal);
    const { bytes, truncated } = await store.api.readRevision(entry.id, entry.rev, { deleted: true, maxBytes: PREVIEW, signal });
    return { text: decodeText(bytes), truncated };
  }, [entry.id]);
  return html`<${Bar} class="review-bar"><h2 class="bar-title"><${Name}>${entry.name}<//></h2>${action}<//>
    <div class="file-body">
      <p class="said muted">${time ? html`<${LastChange} actor=${entry.actor} time=${time} me=${store.me} now=${now} verb="deleted it" />` : html`Deleted by <${Actor} actor=${entry.actor} me=${store.me} />`} from <${Name}>${folderOf(entry.path) || store.info.name}<//></p>
      ${!folder && html`<p class="said muted link-note">Putting this file back can reactivate unexpired links.${" "}
        <button type="button" class="link" onClick=${() => linkTo(store, entry, { manage: true })}>Check links…</button></p>`}
      ${error ? html`<${Notice} tone="error">${error.message}<//>`
        : !data ? html`<${Loading} label="Opening the last version" />`
        : folder ? html`<${Inside} ...${data} />`
        : data.text === null ? html`<${Empty} icon=${ICONS[kindOf(entry)]} title="No preview for this kind of file">Put it back to open it.<//>`
        : data.text === "" ? html`<${Empty} icon=${ICONS[kindOf(entry)]} title="This file is empty" />`
        : html`${data.truncated && html`<${Notice}>Only the start of the file is shown.<//>`}<${Body} text=${data.text} entry=${entry} kind=${kindOf(entry)} cut=${data.truncated} />`}
    </div>`;
}
