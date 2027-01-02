import { isClaimed } from "../lib/account.js";
import { html, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "../lib/html.js";
import { plural, size, visibleName, whenExact, whenShort } from "../lib/format.js";
import { Link, navigate, openSettings, urlFor } from "../lib/router.js";
import { checkParent, useFolder, useNow, useStore } from "../lib/store.js";
import { download, entryMenu, moveWithPicker, newFolder, newNote, renameTo, trashEntries } from "../lib/actions.js";
import { startDrag, uploadTo, useDropFolder } from "../lib/drop.js";
import { EntryIcon, EntryName, Live, PickedList, RenameField, Thumbnail, Time, albumOf } from "../lib/entry.js";
import { List, placeOf, setPlace } from "../lib/list.js";
import { applyChanges } from "../lib/ops.js";
import { folderSpot, openParent, pinAction } from "../lib/places.js";
import { Bar, Crumbs, Nav, Split } from "../lib/page.js";
import { Actor, Button, Empty, Icon, IconButton, Loading, Name, Notice, cause, describeActor, openMenu, toast, useLoad } from "../lib/ui.js";
import { placesApart } from "../lib/places-apart.js";
import { choose, sortOrders, usePreference } from "../lib/preferences.js";
import { useOpenRecent } from "../lib/recent.js";
import { connectDialog } from "./access.js";
import { canWelcome, welcomeURL } from "./welcome.js";
import { folderOf } from "./activity.js";
import { FileView } from "./file.js";
import { Preview } from "./preview.js";
import { kindOf } from "../lib/kinds.js";
import { lastChange, useTracker } from "./working.js";

const collator = new Intl.Collator(undefined, { numeric: true, sensitivity: "base" });
const HURRY = 160;
const BATCH = 200;

const ORDER = {
  name: (a, b) => collator.compare(a.name, b.name),
  who: (a, b, last) => collator.compare(last(a).actor.label || last(a).actor.name, last(b).actor.label || last(b).actor.name),
  changed: (a, b, last) => Date.parse(last(b).time) - Date.parse(last(a).time),
  size: (a, b) => b.size - a.size,
};

function sorted(entries, { by, reversed, foldersFirst = true }, last) {
  const order = ORDER[by] ?? ORDER.name;
  const sign = reversed ? -1 : 1;
  return [...entries].sort((a, b) => {
    if (foldersFirst && a.kind !== b.kind) return a.kind === "folder" ? -1 : 1;
    return sign * order(a, b, last) || ORDER.name(a, b);
  });
}

/** What is selected, a moment later while an arrow key is held, so that files flying by are not opened. */
function useSettled(value, key) {
  const [settled, setSettled] = useState(value);
  const last = useRef(0);
  useEffect(() => {
    const now = performance.now();
    const hurry = now - last.current < HURRY;
    last.current = now;
    if (!hurry) return setSettled(value);
    const timer = setTimeout(() => setSettled(value), HURRY);
    return () => clearTimeout(timer);
  }, [key]);
  return settled?.id === value?.id ? value : settled;
}

const NONE = new Set();

function EmptyFolder({ path, upload }) {
  const store = useStore();
  const { write } = store.info;
  const add = write && html`<${Button} onClick=${upload}>Upload files…<//>`;
  if (path || !write) {
    return html`<${Empty} icon=${path ? "folder" : "drive"} title=${path ? "This folder is empty" : "This drive is empty"}
      action=${add}>${write && "Drop files or folders here."}<//>`;
  }
  return html`<${Empty} icon="drive" title="This drive is empty"
    action=${html`<${Button} tone="primary" onClick=${() => connectDialog(store)}>Connect an agent<//>${add}`}>
    Drop files or folders here. Connected agents can pick up each other’s work, even after a session ends.
    ${isClaimed(store.me) && html`<span class="muted setup-keep-access">Before signing out, add a second browser in Agents and devices or run <code>bonito login ${location.origin}</code> on your computer.</span>`}
  <//>`;
}

/** @param {{path: string, entry?: object, moved?: (error: Error|null, signal: AbortSignal) => Promise<boolean>, welcome?: boolean, onWelcomeShown?: () => void}} props entry is the folder itself, which the top one has not */
export function FolderView({ path, entry: self, moved, welcome = false, onWelcomeShown }) {
  const store = useStore();
  const now = useNow();
  const { entries, listed, loading, error, gone, movedTo, reload } = useFolder(store, path, self?.id, moved);
  const spot = useMemo(() => folderSpot(store, self?.id), [store, self?.id]);
  const { sort: order, foldersFirst, columns: visible, preview } = usePreference();
  const sort = useMemo(() => ({ ...order, foldersFirst }), [order, foldersFirst]);
  const [picked, setPicked] = useState(() => placeOf(spot)?.picked ?? NONE);
  const [renaming, setRenaming] = useState("");
  const [looking, setLooking] = useState(false);
  const [over, drop] = useDropFolder(store, path, self?.id);
  const files = useRef();
  const folder = useRef();
  const list = useRef();
  const section = useRef();
  const awaited = useRef("");
  const renamed = useRef();
  const tracker = useTracker(store);
  const { write } = store.info;
  const name = path ? path.split("/").at(-1) : store.info.name;

  const last = (entry) => (entry.kind === "folder" ? lastChange(entry, tracker.folders.get(entry.id)) : lastChange(entry));
  const timed = sort.by === "changed" || sort.by === "who";
  const rows = useMemo(() => sorted(entries.values(), sort, last), [entries, sort, timed && tracker.turn]);
  const selection = useMemo(() => {
    if (!picked.size) return [];
    if (picked.size === 1) {
      const entry = entries.get(picked.values().next().value);
      return entry ? [entry] : [];
    }
    return rows.filter((entry) => picked.has(entry.id));
  }, [rows, picked]);
  const chosen = useRef();
  chosen.current = selection;
  const one = selection.length === 1 ? selection[0] : undefined;
  const lookingAt = looking && one ? rows.indexOf(one) : -1;
  // A collaborator can move the previewed item out of this folder.
  useLayoutEffect(() => {
    if (!looking || one) return;
    setLooking(false);
    if (document.activeElement === document.body) list.current?.focus();
  }, [looking, one]);
  const settled = useSettled(one, one?.id);
  const shown = looking ? one : settled;
  const sample = useSample((preview || looking) && one && shown?.kind === "folder" ? shown : undefined, { listed });
  const about = !one || !shown;
  const readme = useMemo(() => {
    if (!preview || selection.length > 1 || !about) return;
    for (const entry of entries.values()) if (entry.kind === "file" && README.test(entry.name)) return entry;
  }, [preview, selection.length, about, entries]);
  const current = !preview ? undefined : (about ? readme : shown)?.id;

  useEffect(() => { document.title = `${name} - Bonito Drive`; }, [name]);
  // Only sorting by actor or time needs the last change in every folder.
  useEffect(() => { if (timed) tracker.ask([...entries.values()]); }, [tracker, entries, timed]);
  const askWindow = useCallback((from, to) => {
    tracker.ask(rows.slice(Math.floor(from / BATCH) * BATCH, Math.ceil(to / BATCH) * BATCH));
  }, [tracker, rows]);
  useEffect(() => { if (movedTo) navigate(urlFor("files", store.info.id, movedTo), { replace: true }); }, [movedTo]);
  useEffect(() => {
    if (!welcome || path || !listed || error || gone) return;
    onWelcomeShown?.();
    if (!store.info.write) return;
    if (!entries.size) {
      toast("Your drive is ready. You’re signed in as the owner.");
    } else {
      toast("Your drive is ready. You’re signed in as the owner.", {
        action: "Connect an agent",
        onAction: () => connectDialog(store),
      });
    }
  }, [welcome, path, listed, error, gone]);
  // The keys work from the first moment, without a click into the list.
  useLayoutEffect(() => {
    const focus = document.activeElement;
    if (focus !== document.body && focus !== section.current && !focus?.matches("main")) return;
    if (rows.length) list.current?.focus();
    else if (!loading) section.current?.focus({ preventScroll: true });
  }, [Boolean(rows.length), loading]);
  // The requested row may arrive after the first page. Do not override a
  // different selection made while the rest of the folder was loading.
  useLayoutEffect(() => {
    if (loading || error || gone || movedTo) return;
    const saved = placeOf(spot);
    if (!saved?.reveal) return;
    const { reveal, ...rest } = saved;
    setPlace(spot, rest);
    if (picked.size !== 1 || !picked.has(reveal)) return;
    if (entries.has(reveal)) list.current?.reveal(reveal, false);
    else {
      setPicked(NONE);
      toast("This item is no longer in this folder.");
    }
  }, [spot, loading, error]);
  // A rename can sort the row offscreen. Its new name may reach the list before or after the reply.
  useLayoutEffect(() => {
    const after = renamed.current;
    if (!after) return;
    if (!renaming && one?.id === after.id) {
      if (one.rev < after.rev) return;
      if (one.name === after.name) list.current?.reveal(one.id, false);
    }
    renamed.current = undefined;
  }, [renaming, one]);
  // A new folder is named where it stands, as soon as the list has it.
  useEffect(() => {
    if (awaited.current && entries.has(awaited.current) && list.current?.reveal(awaited.current, false)) {
      setRenaming(awaited.current);
      awaited.current = "";
    }
  }, [rows]);

  const taken = () => new Set(rows.map((entry) => entry.name));
  const open = (entry, query) => {
    // Enter can arrive after a rename succeeds but before the list shows the new name.
    const saved = renamed.current?.id === entry.id;
    if (saved) entry = renamed.current;
    store.seen.set(entry.path, entry);
    navigate(urlFor("files", store.info.id, entry.path, query), { visit: Boolean(query), editID: query?.edit || saved ? entry.id : undefined });
  };
  const up = () => {
    if (self) openParent(store, self);
  };
  const createFolder = async () => {
    const made = await newFolder(store, path, taken());
    if (!made) return;
    awaited.current = made.id;
    setPicked((old) => new Set(old));
    if (entries.has(made.id) && list.current?.reveal(made.id, false)) {
      awaited.current = "";
      setRenaming(made.id);
    }
  };
  const createNote = async () => {
    const made = await newNote(store, path, taken());
    if (made) open(made, { edit: 1 });
  };
  const add = (event) => openMenu(event.currentTarget, [
    { label: "Upload files…", icon: "upload", onSelect: () => files.current.click() },
    { label: "Upload a folder…", icon: "uploadFolder", onSelect: () => folder.current.click() },
    null,
    { label: "New folder", icon: "newFolder", onSelect: createFolder },
    { label: "New note…", icon: "newNote", onSelect: createNote },
  ]);
  const viewOptions = (anchor) => {
    const { by, reversed } = sort;
    openMenu(anchor, [
      ...Object.entries({ name: "Name", changed: "Last changed", size: "Size", who: "Changed by" }).map(([key, label]) => ({
        label, checked: key === by, onSelect: () => choose("sort", { by: key, reversed: key === by && reversed }),
      })),
      null,
      ...sortOrders[by].map((label, index) => ({
        label, checked: reversed === Boolean(index), onSelect: () => choose("sort", { by, reversed: Boolean(index) }),
      })),
      null,
      { label: foldersFirst ? "Mix files and folders" : "Show folders first", onSelect: () => choose("foldersFirst", !foldersFirst) },
      { label: preview ? "Hide preview pane" : "Show preview pane", onSelect: () => choose("preview", !preview) },
      null,
      { label: "Preferences…", onSelect: () => openSettings("preferences") },
      !path && canWelcome(store) && { label: "Welcome to Bonito Drive…", onSelect: () => navigate(welcomeURL(store.info.id), { replace: true }) },
    ], { label: "View options", header: html`<div class="view-menu-title">Sort by</div>` });
  };
  const browseFolder = (event) => {
    const anchor = event.currentTarget;
    openMenu(anchor, [...folderActions(self), null, { label: "View options…", icon: "preferences", onSelect: () => viewOptions(anchor) }]);
  };
  const rename = (entry) => write && setRenaming(entry.id);
  const finishRename = (after) => {
    setRenaming("");
    // A save can finish after Tab has taken the person to another control.
    const focus = document.activeElement;
    if (focus !== document.body && !focus?.matches("main, .rename")) return;
    renamed.current = after;
    if (after && !chosen.current.length) list.current?.reveal(after.id, false);
    list.current?.focus();
  };
  const folderActions = (entry) => [
    pinAction(store, entry),
    { label: "Search this folder", icon: "findFolder", onSelect: () => navigate(urlFor("search", store.info.id, entry.path), { visit: true }) },
  ];
  const menu = (chosen, at) => {
    const items = entryMenu(store, chosen, {
      folder: path, listKeys: true, onRename: write ? () => rename(chosen[0]) : undefined, onOpen: () => open(chosen[0]), onLook: () => setLooking(true),
    });
    if (chosen.length === 1 && chosen[0].kind === "folder") items.splice(2, 0, ...folderActions(chosen[0]));
    const header = chosen.length > 1 && html`<div class="view-menu-title">${plural(chosen.length, "item")} selected</div>`;
    openMenu(at, items, { header });
  };
  const look = (entry) => {
    if (selection.length > 1) return;
    if (!one) list.current.reveal(entry.id, false);
    setLooking(true);
  };
  const columns = useMemo(() => [
    { id: "name", label: "Name", sort: "ascending", cell: (entry, editing) => {
      const busy = entry.kind === "folder" ? tracker.marks.folders.get(entry.path) : tracker.marks.files.get(entry.id);
      if (editing) {
        return html`<${Thumbnail} entry=${entry} /><${RenameField} entry=${entry} onRename=${(target, to) => renameTo(store, target, to)}
          onDone=${finishRename} />`;
      }
      return html`<${EntryName} entry=${entry} href=${urlFor("files", store.info.id, entry.path)}>${busy && html`<${Live} name=${busy} />`}<//>`;
    } },
    { id: "who", label: "Changed by", width: 104, min: visible.includes("changed") ? 400 : 300, sort: "ascending", cell: (entry) => html`<${Actor} actor=${last(entry).actor} me=${store.me} />` },
    { id: "changed", label: "When", width: 92, sort: "descending", cell: (entry) => html`<${Time} at=${last(entry).time} now=${now} short />` },
    { id: "size", label: "Size", width: 72, min: 340 + (visible.includes("who") ? 116 : 0) + (visible.includes("changed") ? 104 : 0), end: true, sort: "descending", cell: (entry) => (entry.kind === "folder" ? "" : size(entry.size)) },
  ].filter(({ id }) => id === "name" || visible.includes(id)), [now, tracker.turn, store, visible]);
  const useRow = useCallback((entry) => {
    const [target, props] = useDropFolder(store, entry.path, entry.id);
    return [target && entry.kind === "folder" ? "drop" : "", {
      ...(entry.kind === "folder" ? props : {}),
      "aria-current": entry.id === current ? "true" : undefined,
      draggable: store.info.write || entry.kind === "file",
      onDragStart: (event) => startDrag(store, event, chosen.current.some((one) => one.id === entry.id) ? chosen.current : [entry]),
    }];
  }, [store, current]);

  if (gone || (error && !entries.size)) {
    const missing = gone || error.code === "not_found";
    return html`<${Bar}><${Nav}><${Crumbs} path=${path} parent=${self?.parent} /><//><//>
      <${Empty} icon=${gone ? "trash" : missing ? "search" : "folder"} title=${gone ? "Someone moved this folder to the trash" : missing ? "This folder is not here" : "This folder did not open"}
        action=${html`${gone ? html`<${Link} class="button" href=${urlFor("trash", store.info.id)}>Open the trash<//>` : html`<${Button} onClick=${reload}>Try again<//>`}
          <${Link} class="button" href=${urlFor("files", store.info.id)}>Go to <${Name}>${store.info.name}<//><//>`}>
        ${gone ? null : missing ? "It may have been moved or deleted, or you may not have access to it." : cause(error)}<//>`;
  }

  const keys = (event) => {
    if (event.target !== section.current && !event.target.matches('[role="row"], [role="grid"]')) return;
    if (event.metaKey && event.key === "ArrowUp") up();
    else if ((event.key === "Delete" || event.key === "Backspace") && write) {
      if (selection.length && !event.repeat) trashEntries(store, selection);
    } else return;
    event.preventDefault();
  };
  const pane = html`<section ref=${section} tabindex="-1" onKeyDown=${keys} class=${`folder ${over ? "drop" : ""}`} aria-label=${name} ...${drop}>
    <${Bar}><${Nav}><${Crumbs} path=${path} parent=${self?.parent} /><//>
      ${self && html`<${IconButton} name="more" label="Folder actions" aria-haspopup="menu" onClick=${browseFolder} />`}
      <${IconButton} name="preferences" label="View options" class=${self ? "folder-view" : ""} aria-haspopup="menu" onClick=${(event) => viewOptions(event.currentTarget)} />
      ${rows.length > 0 && html`<${IconButton} name="pane" class="preview-toggle" label=${preview ? "Hide preview pane" : "Show preview pane"} onClick=${() => choose("preview", !preview)} />`}
      ${write ? html`<button class="folder-new icon-button" type="button" aria-label="New" title="New" aria-haspopup="menu" onClick=${add}><${Icon} name="plus" /><span>New</span></button>
        <input ref=${files} type="file" multiple hidden onChange=${(event) => { uploadTo(store, path, event.target.files, self?.id); event.target.value = ""; }} />
        <input ref=${folder} type="file" webkitdirectory hidden onChange=${(event) => { uploadTo(store, path, event.target.files, self?.id); event.target.value = ""; }} />`
        : html`<span class="muted read-only" title="You can look, but not change anything here.">Read only</span>`}
    <//>
    ${error && html`<${Notice} tone="error" action=${html`<${Button} onClick=${reload}>Try again<//>`}>Some files may be missing from this list. ${cause(error)}<//>`}
    ${!rows.length ? loading ? html`<${Loading} label="Opening the folder" />`
      : html`<${EmptyFolder} path=${path} upload=${() => files.current.click()} />`
      : html`<${List} label="Files" class="files" rows=${rows} columns=${columns} picked=${picked} onPick=${setPicked} nameOf=${(entry) => entry.name} place=${spot} handle=${list}
        sort=${sort} onSort=${(next) => choose("sort", next)} onWindow=${timed ? undefined : askWindow} onOpen=${(entry) => open(entry)} onLook=${look} onMenu=${menu} onRename=${write ? rename : undefined} useRow=${useRow}
        editing=${renaming} />`}
    ${!preview && selection.length > 1 && html`<${Many} entries=${selection} folder=${path} compact />`}
    ${lookingAt >= 0 && html`<${QuickLook} entry=${one} sample=${sample} index=${lookingAt} count=${rows.length} partial=${loading || error}
      onStep=${(by) => list.current.reveal(rows[lookingAt + by].id, false)} onOpen=${() => open(one)} onClose=${() => { setLooking(false); list.current?.focus(); }} />`}
  </section>`;

  return html`<${Split} list=${pane} drop=${drop} hideDetail=${!preview || (!loading && !rows.length)} detail=${selection.length > 1 ? html`<${Many} entries=${selection} folder=${path} />`
    : about ? html`<${About} key=${self?.id} path=${path} id=${self?.id} ready=${!loading && !movedTo && entries.size > 0} readme=${readme} rows=${rows} />`
    : shown.kind === "folder" ? html`<${FolderPreview} key=${shown.id} entry=${shown} sample=${sample} onOpen=${open} />`
    : html`<${FileView} key=${shown.id} entry=${shown} />`} />`;
}

/** Several things at once: how many, how large, and what can be done with them. */
function Many({ entries, folder, compact = false }) {
  const store = useStore();
  const files = entries.filter((entry) => entry.kind === "file");
  const total = files.reduce((sum, entry) => sum + entry.size, 0);
  const selected = `${plural(entries.length, "item")} selected`;
  const actions = html`<div class="actions">
    ${files.length === entries.length && html`<${Button} onClick=${() => files.forEach((entry) => download(store, entry))}>Download<//>`}
    ${store.info.write && html`<${Button} onClick=${() => moveWithPicker(store, entries, folder)}>Move…<//>
      <${Button} onClick=${() => trashEntries(store, entries)}>Move to trash<//>`}
  </div>`;
  if (compact) return html`<div class="select-bar" role="group" aria-label="Selected">
    <span role="status">${selected}${files.length === entries.length && html`<small class="muted"> · ${size(total)}</small>`}</span>
    ${actions}
  </div>`;
  const folders = entries.length - files.length;
  const about = !folders ? size(total) : files.length ? `${plural(folders, "folder")} · ${plural(files.length, "file")}, ${size(total)}` : "";
  return html`<${Bar} class="picked-bar"><div class="bar-about inline"><h2 class="bar-title" role="status">${selected}</h2>${about && html`<p>${about}</p>`}</div>${actions}<//>
    <${PickedList} entries=${entries} />`;
}

const SAMPLE = 200;

// The side pane and Quick Look share one page. Only opening the folder follows its cursors.
function useSample({ path, id } = {}, { listed, moved }) {
  const store = useStore();
  const [sample, setSample] = useState();
  // Subscribe before the feed can advance past the row being drawn.
  useLayoutEffect(() => {
    setSample(undefined);
    if (!path) return;
    const controller = new AbortController();
    const { signal } = controller;
    let reading = false, missed = false;
    let items, more;
    const show = () => setSample({ path, id, rows: sorted(items.values(), { by: "name" }), more });
    const read = async () => {
      if (reading) { missed = true; return; }
      reading = true;
      try {
        // A move can finish before the list hears about it. The listing itself
        // may be ahead of the change feed, especially after an ancestor moved.
        const asOf = listed ? Math.max(listed, store.seq) : undefined;
        const page = await store.api.list({ folder: path, asOf, limit: SAMPLE }, signal);
        checkParent(page.entries, id);
        if (!page.entries.length && moved && await moved(null, signal)) return;
        items = new Map(page.entries.map((entry) => [entry.id, entry]));
        more = Boolean(page.cursor);
        if (!signal.aborted) show();
      } catch (error) {
        items = null;
        if (signal.aborted || (moved && await moved(error, signal))) return;
        setSample({ path, id, error });
      }
      reading = false;
      if (missed && !signal.aborted) { missed = false; read(); }
    };
    const stop = store.onChanges((changes) => {
      const direct = changes.filter(({ entry, from }) => folderOf(entry.path) === path || (from && folderOf(from) === path));
      if (!direct.length) return;
      if (reading || !items) return read();
      // An edit leaves a file in place. A rename or deletion can bring a new item onto the page.
      if (more && direct.some(({ kind, prev_rev }) => kind !== "put" || !prev_rev)) return read();
      const visible = more ? direct.filter(({ entry }) => items.has(entry.id)) : direct;
      if (!visible.length) return;
      const next = applyChanges(items, path, visible);
      if (next.reload || next.entries.size > SAMPLE) return read();
      items = next.entries;
      show();
    });
    read();
    return () => { stop(); controller.abort(); };
  }, [store, path, id, listed]);
  return sample?.path === path && sample?.id === id ? sample : undefined;
}

export function Peek({ entry, onOpen, moved }) {
  const sample = useSample(entry, { moved });
  return html`<${FolderPreview} entry=${entry} sample=${sample} onOpen=${onOpen} />`;
}

function sampleCount(sample) {
  if (!sample?.rows?.length) return "";
  const count = plural(sample.rows.length, "item");
  return sample.more ? `First ${count}` : count;
}

function FolderPreview({ entry, sample, onOpen }) {
  return html`<${Bar}><div class="bar-about inline"><h2 class="bar-title"><${Name}>${entry.name}<//></h2>
      <p>${sampleCount(sample)}</p></div>
      <${Button} onClick=${() => onOpen(entry)}>Open<//><//>
    <${Contents} sample=${sample} />`;
}

function Contents({ sample, details = false }) {
  const store = useStore();
  const now = useNow();
  if (!sample) return html`<${Loading} label="Opening the folder" />`;
  if (sample.error) return html`<${Notice} tone="error">${sample.error.message}<//>`;
  if (!sample.rows.length) return html`<${Empty} icon="folder" title="This folder is empty" />`;
  if (!details && albumOf(sample.rows)) return html`<${Album} entries=${sample.rows} more=${sample.more} />`;
  return html`<ul class="short linked">${sample.rows.map((entry) => html`<li key=${entry.id}>
    <${Link} href=${urlFor("files", store.info.id, entry.path)} onClick=${() => store.seen.set(entry.path, entry)}><${EntryIcon} entry=${entry} /><${Name}>${entry.name}<//><//>
    ${details && html`<${Time} at=${entry.mod_time} now=${now} short /><span class="look-size">${entry.kind === "file" && size(entry.size)}</span>`}</li>`)}
    ${sample.more && html`<li class="muted">Open the folder to see all items.</li>`}</ul>`;
}

const ALBUM = 200;

/** Pictures large enough to tell apart, in the order of the list beside them. */
function Album({ entries, more = false }) {
  const store = useStore();
  return html`<ul class="album">${entries.slice(0, ALBUM).map((entry) => html`<li key=${entry.id}>
      <${Link} href=${urlFor("files", store.info.id, entry.path)} title=${visibleName(entry.name)} onClick=${() => store.seen.set(entry.path, entry)}>
        <${Thumbnail} entry=${entry} /><${Name}>${entry.name}<//><//></li>`)}
    ${(more || entries.length > ALBUM) && html`<li class="album-more muted">The list has the rest.</li>`}</ul>`;
}

const README = /^readme(\.(md|markdown|txt))?$/i;

/** Nothing is selected: what the folder says about itself, or else what happened in it last. */
function About({ path, id, ready, readme, rows }) {
  const store = useStore();
  if (readme) return html`<${FileView} key=${readme.id} entry=${readme} />`;
  const pictures = ready && albumOf(rows);
  if (pictures) {
    return html`<section class="recent" aria-labelledby="album-title">
      <${Bar}><div class="bar-about inline"><h2 class="bar-title" id="album-title">Pictures</h2><p>${pictures.length}</p></div><//>
      <${Album} entries=${pictures} /></section>`;
  }
  return ready ? html`<${Recent} path=${path} id=${id} seq=${store.seq} />` : html`<${Bar} />`;
}

function Recent({ path, id, seq }) {
  const store = useStore();
  const now = useNow();
  const { data, error, reload } = useLoad((signal) => store.api.recent(path, signal, id), [store, path, id, seq]);
  const open = useOpenRecent(path, reload);
  if (error) return html`<${Bar} /><${Notice} tone="error" action=${html`<${Button} onClick=${reload}>Try again<//>`}>Could not load recent files.<//>`;
  if (!data) return html`<${Bar} /><${Loading} label="Loading recent files" />`;
  if (!data.files.length) return html`<${Bar} /><${Empty} icon="text" title="Select a file to preview it" />`;
  const rows = data.files.map((file) => ({ ...file, kind: "file", name: file.path.split("/").at(-1) }));
  const apart = placesApart(rows);
  const [first] = rows;
  const sameActor = rows.every(({ actor }) => actor.user === first.actor.user && actor.kind === first.actor.kind && actor.label === first.actor.label && actor.name === first.actor.name);
  const label = whenShort(first.time, now);
  const sameTime = rows.every(({ time }) => whenShort(time, now) === label);
  const detail = (entry) => `${visibleName(describeActor(entry.actor, store.me).name)} · ${whenExact(entry.time)}`;
  return html`<section class="recent" aria-labelledby="recent-title">
    <${Bar}><h2 class="bar-title" id="recent-title">Recently changed</h2>
      ${sameActor && html`<${Actor} actor=${first.actor} me=${store.me} />`}
      ${sameTime && html`<span>${label}</span>`}
    <//>
    <ul class="short linked">${rows.map((entry) => html`<li key=${entry.id}>
      <${Link} href=${urlFor("files", store.info.id, entry.path)} title=${`${visibleName(entry.path)}\n${detail(entry)}`}
        aria-description=${detail(entry)} onClick=${(event) => open(event, entry.id)}>
        <${EntryIcon} entry=${entry} /><${Name}>${entry.name}<//>
        ${apart.has(entry.path) && html`<small><${Name}>${apart.get(entry.path) || store.info.name}<//></small>`}
      <//>
      ${!sameActor && html`<${Actor} actor=${entry.actor} me=${store.me} />`}
      ${!sameTime && html`<${Time} at=${entry.time} now=${now} short />`}
    </li>`)}</ul></section>`;
}

/** The selected file, large, over everything. The arrow keys still move through the list. */
function QuickLook({ entry, sample, index, count, partial, onStep, onOpen, onClose: onClosed }) {
  const box = useRef();
  const body = useRef();
  // Nothing behind an open dialog takes the focus, so it closes first.
  const onClose = () => { box.current.close(); onClosed(); };
  useLayoutEffect(() => { box.current.showModal(); body.current.focus(); }, []);
  useLayoutEffect(() => { body.current.scrollTo(0, 0); }, [entry.id]);
  const step = (by) => {
    if (index + by >= 0 && index + by < count) onStep(by);
  };
  const keys = (event) => {
    event.stopPropagation();
    if (event.target.closest("audio, video, input, textarea, select")) return;
    const by = { ArrowDown: 1, ArrowRight: 1, ArrowUp: -1, ArrowLeft: -1 }[event.key];
    if (by) step(by);
    else if (event.key === " " && !event.target.closest("button, a")) onClose();
    else if (event.key === "Enter" && !event.target.closest("button, a")) onOpen();
    else return;
    event.preventDefault();
  };
  const short = entry.kind === "folder" || entry.size === 0 || ["audio", "archive"].includes(kindOf(entry));
  return html`<dialog class=${short ? "look look-short" : "look"} ref=${box} aria-label=${`Quick look at ${entry.name}`} onKeyDown=${keys} onCancel=${(event) => { event.preventDefault(); onClose(); }}
      onPointerDown=${(event) => event.target === box.current && onClose()}>
    <header class="bar"><${IconButton} name="close" label="Close" aria-keyshortcuts="Escape" onClick=${onClose} />
      <h2 class="bar-title" title=${visibleName(entry.name)}><${Name}>${entry.name}<//></h2>
      ${sample && html`<span class="muted">${sampleCount(sample)}</span>`}
      ${count > 1 && html`<div class="look-nav" role="group" aria-label="Browse folder">
        <${IconButton} name="back" label="Previous item" aria-keyshortcuts="ArrowLeft" aria-disabled=${index === 0} onClick=${() => step(-1)} />
        <span class="muted" aria-live="polite" aria-atomic="true">${index + 1} of ${count}${partial ? "+" : ""}</span>
        <${IconButton} name="forward" label="Next item" aria-keyshortcuts="ArrowRight" aria-disabled=${index === count - 1} onClick=${() => step(1)} />
      </div>`}
      <${Button} onClick=${onOpen}>Open<//></header>
    <div class="look-body" ref=${body} tabindex="-1">${entry.kind === "folder" ? html`<${Contents} key=${entry.id} sample=${sample} details />` : html`<${Preview} key=${entry.id} entry=${entry} source=${false} />`}</div>
  </dialog>`;
}
