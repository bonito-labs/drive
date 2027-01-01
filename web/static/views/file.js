import { html, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "../lib/html.js";
import { counts, diffLines, diffNotes, diffWords, foldSame } from "../lib/diff.js";
import { useDraft } from "../lib/draft.js";
import { kindOf } from "../lib/kinds.js";
import { midSentence, plural, size, unseenParts, visibleName, when } from "../lib/format.js";
import { restoreDeleted, restoreRevision } from "../lib/ops.js";
import { LastChange, Time } from "../lib/entry.js";
import { Bar, Crumbs, Modes, Nav } from "../lib/page.js";
import { useShowInFolder } from "../lib/places.js";
import { Link, leave, navigate, parse, place, urlFor } from "../lib/router.js";
import { useChanges, useNow, useStore } from "../lib/store.js";
import { download, entryMenu, linkTo } from "../lib/actions.js";
import { Actor, Button, Empty, Icon, IconButton, Loading, Name, Notice, openMenu, toast, toastError, useLoad } from "../lib/ui.js";
import { ROWS } from "../lib/held.js";
import { placesOf } from "../lib/words.js";
import { Preview, hasSource, readText } from "./preview.js";
import { VersionLink } from "./conflicts.js";
import { DraftNotice, EDIT_LIMIT, Editor } from "./edit.js";
import { MadeFrom, StaleNotice, useOrigin } from "./origin.js";

const PAGE = 100;
const TEXT_KINDS = ["markdown", "text", "code", "table", "html", "svg"];

/**
 * A file. In a pane beside a list it has a bar of its own; opened, it has the whole page.
 * @param {{entry: object, version?: number, full?: boolean, find?: {query: string, position: {current: number}}, onOpen?: () => void}} props version is an earlier one to show instead of what the file is now; find is marked and scrolled to
 */
export function FileView({ entry, version, full = false, find, onOpen }) {
  const store = useStore();
  const now = useNow();
  const history = useHistory(store, entry);
  const showInFolder = useShowInFolder(store, entry.id);
  const versions = useMemo(() => contentVersions(history.changes), [history.changes]);
  const [mode, setMode] = useState("file");
  const [open, setOpen] = useState(Boolean(version));
  const [busy, setBusy] = useState(false);
  const [local, setLocal] = useState();
  const box = useRef();
  const asked = full ? version : local;
  const old = Boolean(asked && asked !== entry.rev);
  const at = old ? versions.findIndex((one) => one.entry.rev === asked) : 0;
  const seek = at < 0 && (!history.loading || history.changes.length) ? asked : undefined;
  const exact = useRevision(store, entry.id, seek);
  const shown = at < 0 ? exact?.change : versions[at];
  const missing = old && !shown;
  const base = urlFor("files", store.info.id, entry.path);
  const editID = full ? window.history.state?.editID : entry.id;
  const go = (index) => {
    if (full) navigate(index ? urlFor("files", store.info.id, entry.path, { v: versions[index].entry.rev }) : base, { replace: true, editID });
    else setLocal(index ? versions[index].entry.rev : undefined);
  };
  const parent = entry.path.split("/").slice(0, -1).join("/");
  const kind = kindOf(entry);
  const textual = !["image", "pdf", "audio", "video", "archive"].includes(kind);
  const draft = useDraft(store, entry);
  const [found, setFound] = useState({});
  const [arrived, setArrived] = useState();
  // Asked only once the content is in, so that it never waits for this. Pictures and the like load on their own.
  const asText = textual && !(["html", "svg"].includes(kind) && mode !== "source");
  const revision = asked || entry.rev;
  // History groups identical bytes, but a restore can have different sources.
  const ready = !missing && (!asText || mode === "changes" || arrived === revision);
  const origin = useOrigin(store, entry, ready ? revision : undefined);
  const isText = found.rev === entry.rev ? found.isText : undefined;
  const canEdit = store.info.write && !old && !entry.deleted && textual
    && (Boolean(draft) || (entry.size <= EDIT_LIMIT && (TEXT_KINDS.includes(kind) ? isText !== false : isText === true)));
  // App already follows navigation. A second subscription here can miss Edit on the first frame.
  const wanted = full && !old && textual && parse(location).query.has("edit");
  const was = useRef(false);
  // Once open, the editor stays: a role or a file that changes under it must not take the text away.
  const editing = wanted && (was.current || (store.info.write && !entry.deleted && (Boolean(draft) || entry.size <= EDIT_LIMIT)));

  const panel = useRef();
  const [overlay, setOverlay] = useState(false);
  const covered = open && overlay;
  // The side-by-side panel can also close while its button has focus.
  const leavingHistory = !open && panel.current?.contains(document.activeElement);
  // In a narrow pane, History can cover the file. Follow the CSS layout.
  useLayoutEffect(() => {
    const el = panel.current;
    if (!el) {
      // Write may already have returned focus to the insertion point.
      const file = box.current;
      if ((overlay || leavingHistory) && file && !file.querySelector(".file-body:focus-within")) {
        file.querySelector(".history-trigger")?.focus({ preventScroll: true });
      }
      setOverlay(false);
      return;
    }
    const measure = () => setOverlay(getComputedStyle(el).position === "absolute");
    const observer = new ResizeObserver(measure);
    observer.observe(el);
    observer.observe(el.parentElement);
    measure();
    return () => observer.disconnect();
  }, [open, editing, entry.deleted, missing]);
  useLayoutEffect(() => {
    if (covered) panel.current?.querySelector("header button")?.focus({ preventScroll: true });
  }, [covered, editing]);

  const edit = () => {
    if (covered) setOpen(false);
    store.seen.set(entry.path, entry);
    navigate(urlFor("files", store.info.id, entry.path, { edit: 1 }), { replace: full, visit: !full, editID: entry.id });
  };
  const done = useCallback(() => leave(base), [base]);
  useLayoutEffect(() => {
    if (editing && !editID) window.history.replaceState({ ...window.history.state, editID: entry.id }, "");
  }, [editing, editID, entry.id]);
  useEffect(() => {
    if (was.current && !editing && !covered) box.current?.querySelector(".edit-button")?.focus();
    was.current = editing;
  }, [editing]);

  useEffect(() => { if (full) document.title = `${entry.name} - Bonito Drive`; }, [entry.name]);
  useLayoutEffect(() => {
    const onKey = (event) => {
      if (event.defaultPrevented || event.isComposing || event.target.closest?.("input, textarea, select, [contenteditable], dialog, .menu")) return;
      if (covered && event.key === "Escape" && box.current?.contains(event.target)) {
        event.preventDefault();
        return setOpen(false);
      }
      if (editing) return;
      if (event.key === "e" && canEdit && event.metaKey !== event.ctrlKey && !event.altKey && !event.shiftKey) {
        if (document.querySelector('dialog[open], dialog.look, [role="menu"]')) return;
        event.preventDefault();
        return edit();
      }
      if (!full || event.key !== "Escape") return;
      if (old) go(0);
      else if (place().back) window.history.back();
      else navigate(urlFor("files", store.info.id, parent));
    };
    addEventListener("keydown", onKey);
    return () => removeEventListener("keydown", onKey);
  }, [old, base, parent, editing, canEdit, covered, entry.path, full]);

  // Source and the rendered preview can have different numbers of matches.
  useLayoutEffect(() => {
    if (find && mode !== "file") find.position.current = 0;
  }, [find, mode]);

  const where = full && html`<${Nav}><${Crumbs} path=${entry.path} /><//>`;
  if (entry.deleted && !editing) return html`<${Bar}>${where}<//><${Gone} entry=${entry} parent=${parent} />`;

  if (missing) return html`<${Bar}>${where}<${Button} onClick=${() => go(0)}>Back to now<//><//>
    ${!exact ? html`<${Loading} label="Loading this version" />`
      : html`<${Empty} title="This version is unavailable">${exact.error?.message}<//>`}`;

  const restore = async () => {
    setBusy(true);
    try {
      const before = entry.rev;
      const [{ entry: after }] = (await store.api.commit([restoreRevision(entry, shown.entry.rev)])).results;
      go(0);
      toast(`Restored the version from ${midSentence(when(shown.time, now))}.`, {
        action: "Undo",
        onAction: () => store.api.commit([restoreRevision(after, before)]).then(() => toast("Back to how it was."), toastError),
      });
    } catch (error) {
      toastError(error);
    }
    setBusy(false);
  };

  const modes = [["file", "Preview"], hasSource(entry) && ["source", "Source"], textual && ["changes", "Changes"]].filter(Boolean);
  const current = modes.some(([id]) => id === mode) ? mode : "file";
  const hasDraft = draft && !old && store.info.write;
  const draftOnly = hasDraft && entry.size === 0 && current === "file";
  const pick = (index) => {
    go(index);
    if (covered) setOpen(false);
  };
  const aside = open && html`<aside class="history" ref=${panel} aria-label="History">
    <header><h2>History</h2><${IconButton} name="close" label="Close the history" onClick=${() => setOpen(false)} /></header>
    ${history.error ? html`<${Notice} tone="error">${history.error.message}<//>` : !history.changes.length && html`<${Loading} label="Loading the history" />`}
    <${HistoryList} changes=${history.changes} versions=${versions} at=${at} onPick=${pick} now=${now} />
    ${history.more && html`<${Button} busy=${history.loading} onClick=${history.older}>Show older versions<//>`}
    <${MadeFrom} store=${store} origin=${origin} />
  </aside>`;

  if (editing) {
    return html`<div class="file" ref=${box}>
      <${Editor} key=${entry.id} entry=${entry} history=${{ open, covered, toggle: () => setOpen(!open) }} where=${where} onDone=${done} aside=${aside} />
    </div>`;
  }

  const last = old ? shown : { time: entry.mod_time, entry };
  const details = html`<div class="file-info">
    <strong><${Name}>${entry.name}<//></strong>
    <p><${LastChange} actor=${last.entry.actor} time=${last.time} me=${store.me} now=${now} /> · ${size(last.entry.size)}</p>
  </div><hr />`;
  const openFile = () => {
    store.seen.set(entry.path, entry);
    if (onOpen) onOpen();
    else navigate(base, { editID });
  };
  const actions = (event) => openMenu(event.currentTarget, [
    ...(modes.length > 1 ? modes.map(([id, label]) => ({ label, checked: current === id, onSelect: () => setMode(id) })) : []),
    { label: "History", icon: "history", onSelect: () => setOpen(!open) },
    full && !old && { label: "Show in folder", icon: "locate", onSelect: () => showInFolder(entry.id) },
    null,
    ...(old ? [
      { label: "Download this version", icon: "download", onSelect: () => download(store, entry, revision) },
      { label: "Share this version…", icon: "share", onSelect: () => linkTo(store, entry, { version: shown.entry }) },
    ]
      : entryMenu(store, [entry], { folder: parent, onOpen: full ? undefined : openFile })),
  ], { label: "File actions", header: details });
  return html`<div class="file" ref=${box}>
    <${Bar} class="reading-bar">
      ${full ? where : html`<h2 class="bar-title" title=${visibleName(entry.name)}><${Name}>${entry.name}<//></h2>`}
      <${VersionLink} entry=${entry} />
      ${current !== "file" && html`<button type="button" class="read-mode" title="Back to preview" onClick=${() => setMode("file")}>
        <span>${current === "source" ? "Source" : "Changes"}</span><span class="offscreen">Back to preview</span><${Icon} name="close" />
      </button>`}
      ${textual && current !== "changes" && html`<button type="button" class="last-change" title="See what changed" onClick=${() => setMode("changes")}>
        ${full ? html`<${LastChange} actor=${last.entry.actor} time=${last.time} me=${store.me} now=${now} />` : "What changed"}</button>`}
      ${canEdit && !draftOnly && html`<${Button} class="edit-button" aria-keyshortcuts="Meta+E" onClick=${edit}>Edit<//>`}
      <${IconButton} class="history-trigger" name="more" label="More actions" aria-haspopup="menu" onClick=${actions} />
    <//>
    ${find && !asked && asText && current !== "changes" && html`<${Matches} key=${`${revision}/${current}/${find.query}`}
      box=${box} find=${find.query} position=${current === "file" ? find.position : undefined} />`}
    <div class="file-row">
      <div class="file-body" tabindex="-1" inert=${covered} aria-hidden=${covered || undefined}>
        ${hasDraft && html`<${DraftNotice} entry=${entry} draft=${draft} only=${draftOnly} onContinue=${edit} />`}
        ${old && html`<${Notice} action=${html`
            <${Button} onClick=${() => go(0)}>Back to now<//>
            ${store.info.write && html`<${Button} tone="primary" busy=${busy} onClick=${restore}>Restore this version<//>`}`}>
          Version from ${midSentence(when(shown.time, now))}<//>`}
        <${StaleNotice} store=${store} origin=${origin} />
        ${current === "changes"
          ? shown ? html`<${Changes} entry=${entry} after=${shown} before=${at < 0 ? exact.before : versions[at + 1]}
              more=${at >= 0 && history.more} newest=${versions[0] ?? { entry, time: entry.mod_time }} />` : html`<${Loading} label="Loading the history" />`
          : !draftOnly && html`<${Preview} entry=${old ? { ...shown.entry, path: entry.path, name: entry.name } : entry} rev=${old ? shown.entry.rev : undefined} source=${current === "source"}
              onText=${(isText) => {
                setArrived(revision);
                if (!old) setFound({ rev: entry.rev, isText });
              }} />`}
      </div>
      ${aside}
    </div>
  </div>`;
}

function rangeOf({ node, at, length }) {
  const range = document.createRange();
  while (at >= node.length) {
    at -= node.length;
    node = node.nextSibling;
  }
  range.setStart(node, at);
  let end = at + length;
  while (end > node.length) {
    end -= node.length;
    node = node.nextSibling;
  }
  range.setEnd(node, end);
  return range;
}

// A single span can wrap over many screens or hold a whole chunk of a log.
function reveal(range) {
  for (let pane = range.startContainer.parentElement; pane; pane = pane.parentElement) {
    if (pane.scrollHeight > pane.clientHeight || pane.scrollWidth > pane.clientWidth) {
      const hit = range.getBoundingClientRect();
      const view = pane.getBoundingClientRect();
      const head = pane.querySelector(":scope > table > thead")?.offsetHeight ?? 0;
      if (hit.top < view.top + head || hit.bottom > view.top + pane.clientHeight) pane.scrollTop += hit.top - view.top + (hit.height - pane.clientHeight) / 2;
      if (hit.left < view.left || hit.right > view.left + pane.clientWidth) pane.scrollLeft += hit.left - view.left + (hit.width - pane.clientWidth) / 2;
    }
    if (pane.classList.contains("file-body")) break;
  }
}

function Matches({ box, find, position }) {
  const [hits, setHits] = useState([]);
  const [selected, setSelected] = useState(position?.current ?? 0);
  const index = selected < hits.length ? selected : 0;
  useLayoutEffect(() => {
    if (!globalThis.Highlight) return;
    const pane = box.current.querySelector(".file-body");
    const found = new Highlight();
    let walk;
    const scan = () => {
      if (!walk) {
        const body = pane.querySelector(".prose, .code, .sheet");
        if (!body) return;
        observer.disconnect();
        walk = document.createTreeWalker(body, NodeFilter.SHOW_TEXT);
        // Show more appends rows after the last text node the walker visited.
        if (body.matches(".sheet")) observer.observe(body.querySelector("tbody"), { childList: true });
        CSS.highlights.set("found", found);
      }
      // Keep offsets for navigation, but only a bounded number of live ranges.
      const added = [];
      for (let node = walk.nextNode(); node; node = walk.nextNode()) {
        if (node.previousSibling?.nodeType === Node.TEXT_NODE) continue;
        for (const { at, length } of placesOf(node.wholeText, find)) {
          const hit = { node, at, length };
          added.push(hit);
          if (found.size < 500) found.add(rangeOf(hit));
        }
      }
      if (added.length) setHits((before) => before.length ? before.concat(added) : added);
    };
    const observer = new MutationObserver(scan);
    observer.observe(pane, { childList: true, subtree: true });
    scan();
    return () => {
      observer.disconnect();
      CSS.highlights.delete("found");
    };
  }, []);

  const active = hits[index];
  useLayoutEffect(() => {
    if (!active) return;
    const range = rangeOf(active);
    // A skipped chunk estimates its height as if none of its lines wrap.
    const chunk = active.node.parentElement.closest(".code-chunk");
    if (chunk) chunk.style.contentVisibility = "visible";
    CSS.highlights.set("current-match", new Highlight(range));
    reveal(range);
    return () => {
      if (chunk) chunk.style.removeProperty("content-visibility");
      CSS.highlights.delete("current-match");
    };
  }, [active]);

  if (hits.length < 2) return null;
  const step = (by) => (event) => {
    event.currentTarget.focus({ preventScroll: true });
    const next = (index + by + hits.length) % hits.length;
    if (position) position.current = next;
    setSelected(next);
  };
  return html`<div class="matches" role="group" aria-label="Matches in preview">
    <span role="status">${(index + 1).toLocaleString("en-US")} of ${plural(hits.length, "match", "matches")}</span>
    <${IconButton} name="up" label="Previous match" onClick=${step(-1)} />
    <${IconButton} name="down" label="Next match" onClick=${step(1)} />
  </div>`;
}

/** Changes that gave the file new content, newest first. A rename is not a version. */
function contentVersions(changes) {
  return changes.filter((change, i) => !change.entry.deleted && change.entry.cid !== changes[i + 1]?.entry.cid);
}

// A shared revision can be far outside the open history page. Keep its lookup separate from paging.
function useRevision(store, id, rev) {
  const [point, setPoint] = useState();
  useEffect(() => {
    if (!rev) return;
    if (!Number.isSafeInteger(rev) || rev < 1) return setPoint({ id, rev });
    const controller = new AbortController();
    const { signal } = controller;
    const finish = (result) => signal.aborted || setPoint({ id, rev, ...result });
    store.api.history({ id, before: rev + 1, limit: 2 }, signal).then(({ changes }) => {
      const [change] = changes;
      if (change?.entry.id !== id || change.entry.rev !== rev || change.entry.deleted) return finish({});
      finish({ change, before: changes.find((one) => one.entry.rev < rev && !one.entry.deleted) });
    }, (error) => finish({ error }));
    return () => controller.abort();
  }, [store, id, rev]);
  return point?.id === id && point.rev === rev ? point : undefined;
}

function useHistory(store, entry) {
  const [state, setState] = useState({ changes: [], more: false, loading: true });
  const load = async (before, signal) => {
    const page = await store.api.history({ id: entry.id, before, limit: PAGE }, signal);
    if (signal?.aborted) return;
    setState((old) => {
      // Live changes can arrive while the first page is in flight.
      const keep = before || !page.changes.length ? old.changes
        : old.changes.filter((change) => change.seq > page.changes[0].seq);
      return { changes: [...keep, ...page.changes], more: page.more, next: page.next, loading: false };
    });
  };
  useEffect(() => {
    const controller = new AbortController();
    setState({ changes: [], more: false, loading: true });
    load(undefined, controller.signal).catch((error) => {
      if (!controller.signal.aborted) setState((old) => ({ ...old, loading: false, error }));
    });
    return () => controller.abort();
  }, [store, entry.id]);
  useChanges(store, (changes) => {
    const mine = changes.filter((change) => change.entry.id === entry.id);
    if (!mine.length) return;
    setState((old) => {
      const fresh = mine.filter((change) => !old.changes.length || change.seq > old.changes[0].seq);
      return { ...old, changes: [...fresh.reverse(), ...old.changes] };
    });
  });
  const older = () => {
    setState((old) => ({ ...old, loading: true }));
    load(state.next).catch((error) => {
      setState((old) => ({ ...old, loading: false }));
      toastError(error);
    });
  };
  return { ...state, older };
}

const VERBS = { put: "Changed", restore: "Restored", delete: "Moved to the trash" };

function HistoryList({ changes, versions, at, onPick, now }) {
  const store = useStore();
  return html`<ol class="versions">${changes.map((change, i) => {
    const index = versions.indexOf(change);
    const { entry } = change;
    const what = change.undo ? "Undid an earlier change" : change.kind === "move" ? moved(change)
      : change.kind === "put" && i === changes.length - 1 && !change.prev_rev ? "Added" : VERBS[change.kind];
    const body = html`<${Actor} actor=${entry.actor} me=${store.me} full /><${Time} at=${change.time} now=${now} short />
      <span class="version-what">${change.message ? html`<${Name}>${change.message}<//>` : what}</span>
      ${change.draft && html`<span class="version-what">from the draft <${Name}>${change.draft}<//></span>`}
      ${index >= 0 && index === at && entry.actor.session && html`<span class="version-what">Session <${Name}>${entry.actor.session}<//></span>`}`;
    return html`<li key=${`${change.seq}-${i}`}>${index < 0 ? html`<div class="version">${body}</div>`
      : html`<button type="button" class="version" aria-current=${index === at} onClick=${() => onPick(index)}>${body}</button>`}</li>`;
  })}</ol>`;
}

function moved({ from = "", entry }) {
  const before = from.split("/");
  const name = before.pop();
  if (name !== entry.name) return html`Renamed from <${Name}>${name}<//>`;
  return before.length ? html`Moved here from <${Name}>${before.at(-1)}<//>` : "Moved here from the top folder";
}

function Changes({ entry, after, before, more, newest }) {
  const store = useStore();
  const now = useNow();
  const [against, setAgainst] = useState("before");
  const isNewest = after === newest;
  const withNow = against === "now" && !isNewest;
  // The version before the oldest one loaded is on the next page of the history.
  const seek = !withNow && !before && more ? after.entry.rev : undefined;
  const point = useRevision(store, entry.id, seek);
  const from = withNow ? after : before ?? point?.before;
  const to = withNow ? newest : after;
  const missing = Boolean(seek && !from && after.prev_rev);
  const { data, error, loading } = useLoad(async (signal) => {
    if (seek && !from) return;
    const read = (one) => (one ? readText(store, { ...one.entry, path: entry.path }, one.entry.rev, signal) : { text: "", cut: false });
    const [a, b] = await Promise.all([read(from), read(to)]);
    if (a.text === null || b.text === null) return { binary: true };
    const cut = a.cut || b.cut;
    return { rows: diffLines(a.text, b.text), notes: diffNotes(a.text, b.text, cut), cut };
  }, [from?.entry.rev, to.entry.rev, entry.path, seek && !from]);

  const choice = !isNewest && html`<${Modes} label="Compare with" modes=${[["before", "With the version before"], ["now", "With now"]]} value=${against} onChange=${setAgainst} />`;
  if (missing && point) return html`${choice}<${Notice} tone="error">${point.error?.message || "The previous version is unavailable."}<//>`;
  if (error) return html`${choice}<${Notice} tone="error">${error.message}<//>`;
  if (!data) return html`${choice}<${Loading} label="Comparing" />`;
  if (data.binary) return html`${choice}<${Empty} title="These versions cannot be compared">They are not text. The size went from ${size(from?.entry.size ?? 0)} to ${size(to.entry.size)}.<//>`;
  const { added, removed } = counts(data.rows);
  return html`<div class=${loading ? "refreshing" : ""}>
    ${choice}
    <p class="diff-sum">${!from ? "This is the first version." : data.cut ? "" : html`Since ${midSentence(when(from.time, now))}: <span class="plus">${plural(added, "line")} added</span>, <span class="minus">${removed.toLocaleString("en-US")} removed</span>.`}
      ${[data.notes].flat().filter(Boolean).map((note) => html` ${note}`)}
      ${data.cut && " Only the start of the file is compared."}</p>
    <${Diff} rows=${data.rows} cut=${data.cut} words=${isProse(entry)} />
  </div>`;
}

/** Characters that cannot be seen could hide what a change says. */
const spelled = (text) => unseenParts(text).map((part) => (typeof part === "string" ? part
  : html`<span class="unseen" title=${part.unseen.join(" ")}>${part.unseen.length > 1 ? `${part.unseen.length} hidden characters` : "hidden character"}</span>`));

/** Text to read, not code: its changes are shown in the type it is read in. */
export const isProse = (entry) => ["markdown", "text"].includes(kindOf(entry));

const CHANGED = { del: ["−", "Removed"], add: ["+", "Added"] };
const SIDES = { del: ["1", "Version 1"], add: ["2", "Version 2"] };

/** @param {{rows: object[], words?: boolean, sides?: boolean, cut?: boolean}} props words shows them as text, without line numbers; sides for two versions where neither replaces the other */
export function Diff({ rows, words = false, sides = false, cut = false }) {
  const [opened, setOpened] = useState(() => new Set());
  const [limit, setLimit] = useState(ROWS);
  const folded = useMemo(() => foldSame(rows, 3), [rows]);
  const { shown, left } = useMemo(() => {
    const all = folded.flatMap((row) => (opened.has(row) ? row.rows : [row]));
    return { shown: pairWords(all.slice(0, limit)), left: all.length - limit };
  }, [folded, opened, limit]);
  if (!rows.some((row) => row.kind !== "same")) return html`<${Empty} title=${cut ? "The parts shown are the same" : "The text is the same"} />`;
  const signs = sides ? SIDES : CHANGED;
  const line = (row) => html`<div class=${`line ${row.kind}`}>
    <span class="no" data-no=${row.a ?? ""}></span><span class="no" data-no=${row.b ?? ""}></span>
    <span class="sign" aria-label=${signs[row.kind]?.[1]}>${signs[row.kind]?.[0] ?? " "}</span>
    <span class="src">${row.words ? row.words.map((word) => (word.changed ? html`<mark>${spelled(word.text)}</mark>` : spelled(word.text))) : spelled(row.text)}${"\n"}</span></div>`;
  return html`<div class=${`code diff ${words ? "words" : ""} ${sides ? "sides" : ""}`} tabindex="0">${shown.map((row) => row.kind !== "fold" ? line(row)
    : html`<button type="button" class="fold" onClick=${() => setOpened(new Set(opened).add(row))}><${Icon} name="right" />${plural(row.count, "line")} the same</button>`)}
    ${left > 0 && html`<button type="button" class="fold" onClick=${() => setLimit(limit + ROWS)}><${Icon} name="down" />Show more, ${plural(left, "line")} left</button>`}</div>`;
}

/** Two words that changed are marked as one, with the space between them. */
function joined(words) {
  const out = [];
  words.forEach((word, i) => {
    const changed = word.changed || (!word.text.trim() && Boolean(words[i - 1]?.changed && words[i + 1]?.changed));
    if (out.at(-1)?.changed === changed) out.at(-1).text += word.text;
    else out.push({ text: word.text, changed });
  });
  return out;
}

/** Marks only help while most of the line is as it was. */
const mostlySame = (words) => words.reduce((sum, { text, changed }) => sum + (changed ? -1 : 1) * text.trim().length, 0) > 0;

/** Marks the words that differ where a run of removed lines is replaced by as many added ones. */
function pairWords(rows) {
  const out = rows.slice();
  for (let i = 0; i < out.length;) {
    if (out[i].kind !== "del") { i++; continue; }
    let mid = i;
    while (out[mid]?.kind === "del") mid++;
    let end = mid;
    while (out[end]?.kind === "add") end++;
    if (end - mid === mid - i) {
      for (let k = i; k < mid; k++) {
        const other = mid + k - i;
        const [a, b] = diffWords(out[k].text, out[other].text).map(joined);
        if (mostlySame(a) || mostlySame(b)) {
          out[k] = { ...out[k], words: a };
          out[other] = { ...out[other], words: b };
        }
      }
    }
    i = Math.max(end, i + 1);
  }
  return out;
}

function Gone({ entry, parent }) {
  const store = useStore();
  const [busy, setBusy] = useState(false);
  const back = async () => {
    setBusy(true);
    try {
      await store.api.commit([restoreDeleted(entry)]);
    } catch (error) {
      toastError(error);
    }
    setBusy(false);
  };
  return html`<${Empty} title="This file is in the trash" action=${html`
    ${store.info.write && html`<${Button} busy=${busy} onClick=${back}>Put it back<//>`}
    <${Link} class="button" href=${urlFor("files", store.info.id, parent)}>Go to the folder<//>`}>
    <${Name}>${entry.name}<//> was deleted. Every version of it is kept.<//>`;
}
