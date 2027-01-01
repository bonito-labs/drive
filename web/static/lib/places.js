import { html, useEffect, useLayoutEffect, useRef, useState } from "./html.js";
import { visibleName } from "./format.js";
import { setPlace } from "./list.js";
import { placeHints } from "./places-apart.js";
import { isPlainClick, Link, navigate, place, urlFor } from "./router.js";
import { useChanges, useStore } from "./store.js";
import { Icon, IconButton, Name, openMenu, toast, toastError } from "./ui.js";

// A folder can move between choosing a result and listing its siblings.
export const folderSpot = (store, id) => `${place().at}:${store.info.id}:${id || "root"}`;

export function openParent(store, entry) {
  const path = entry.path.split("/").slice(0, -1).join("/");
  const parent = path ? entry.parent : undefined;
  navigate(urlFor("files", store.info.id, path), { editID: parent });
  setPlace(folderSpot(store, parent), { active: entry.id, picked: new Set([entry.id]), reveal: entry.id });
}

/** Resolve the item at the time of the action. A search result may outlive its path. */
export function useShowInFolder(store, selected) {
  const pending = useRef();
  useLayoutEffect(() => () => pending.current?.abort(), [store, selected]);
  return async (id) => {
    pending.current?.abort();
    const request = new AbortController();
    pending.current = request;
    const here = location.href;
    const stillHere = () => !request.signal.aborted && location.href === here && !document.querySelector('dialog[open], [role="menu"]');
    let entry;
    try {
      entry = await store.api.statID(id, request.signal);
    } catch (error) {
      if (error.code !== "not_found") return stillHere() && toastError(error);
    }
    if (!stillHere()) return;
    if (!entry || entry.id !== id || entry.deleted) return toast("This item is no longer available.", { tone: "error" });
    openParent(store, entry);
  };
}

// Only stable IDs live on this computer. Names and paths always come from the open drive.
const keyFor = (store) => `bonito.pins.${store.me.user.id}.${store.info.id}`;
const limit = 20;
const storageError = "Allow storage on this device to change pinned folders.";

function readStored(key) {
  const raw = localStorage.getItem(key);
  try {
    const ids = JSON.parse(raw);
    if (Array.isArray(ids)) return [...new Set(ids.filter((id) => typeof id === "string" && id && id.length < 256))].slice(0, limit);
  } catch { /* ignore malformed saved data */ }
  return [];
}

function read(key) {
  try {
    return readStored(key);
  } catch { /* storage may be unavailable */ }
  return [];
}

function save(key, ids) {
  if (ids.length) localStorage.setItem(key, JSON.stringify(ids));
  else localStorage.removeItem(key);
  dispatchEvent(new Event("bonito-pins"));
}

function updateIDs(key, change) {
  try {
    const next = change(readStored(key));
    if (!next) return false;
    save(key, next);
    return true;
  } catch {
    toast(storageError, { tone: "error" });
    return false;
  }
}

const sameIDs = (a, b) => a.length === b.length && a.every((id, i) => id === b[i]);

function siblingPlace(row) {
  if (!row) return null;
  for (const side of ["nextElementSibling", "previousElementSibling"]) {
    for (let el = row[side]; el; el = el[side]) {
      if (el.classList.contains("pin-row")) continue;
      const hit = el.matches?.("a.place, button.place") ? el : el.querySelector?.("a.place, button.place");
      if (hit) return hit;
    }
  }
  return null;
}

export function pinAction(store, entry) {
  const key = keyFor(store);
  const pinned = read(key).includes(entry.id);
  return {
    label: pinned ? "Unpin from sidebar" : "Pin to sidebar",
    icon: pinned ? "unpin" : "pin",
    onSelect() {
      const saved = updateIDs(key, (ids) => {
        if (pinned) return ids.filter((id) => id !== entry.id);
        if (ids.includes(entry.id)) return ids;
        if (ids.length >= limit) {
          toast("Unpin a folder first. The sidebar holds 20 pinned folders.", { tone: "error" });
          return null;
        }
        return [...ids, entry.id];
      });
      if (saved) toast(pinned ? "Unpinned from the sidebar." : "Pinned to the sidebar on this device.");
    },
  };
}

export function Pinned({ path }) {
  const store = useStore();
  const key = keyFor(store);
  const [saved, setSaved] = useState(() => ({ key, ids: read(key) }));
  const ids = saved.key === key ? saved.ids : read(key);
  const [loaded, setLoaded] = useState({ entries: new Map() });
  const [turn, setTurn] = useState(0);
  const reload = () => setTurn((n) => n + 1);
  const rows = useRef(new Map());
  const restore = useRef(null);
  const choice = useRef(0);
  const showInFolder = useShowInFolder(store, path);

  useEffect(() => {
    const sync = () => {
      const next = read(key);
      setSaved((old) => old.key === key && sameIDs(old.ids, next) ? old : { key, ids: next });
    };
    const update = (event) => { if (!event.key || event.key === key) sync(); };
    sync();
    addEventListener("storage", update);
    addEventListener("bonito-pins", update);
    return () => {
      removeEventListener("storage", update);
      removeEventListener("bonito-pins", update);
    };
  }, [key]);

  useEffect(() => {
    // A local reorder can reuse a finished lookup. Never mark an interrupted
    // refresh as complete when a storage event changes the list in flight.
    const fresh = loaded.store === store && loaded.turn === turn;
    const entries = new Map();
    const missing = [];
    for (const id of ids) {
      if (fresh && loaded.entries.has(id)) entries.set(id, loaded.entries.get(id));
      else missing.push(id);
    }
    if (!missing.length) {
      if (loaded.entries.size !== entries.size) setLoaded({ store, turn, entries });
      return;
    }

    const controller = new AbortController();
    const gone = new Set();
    Promise.all(missing.map(async (id) => {
      try {
        const entry = await store.api.statID(id, controller.signal);
        if (entry.id === id) entries.set(id, entry);
      } catch (error) {
        if (error.code === "not_found") gone.add(id);
        else entries.set(id, { id, kind: "folder", name: "Unavailable folder", path: "", unavailable: true });
      }
    })).then(() => {
      if (controller.signal.aborted) return;
      setLoaded({ store, turn, entries });
      if (gone.size) {
        try { save(key, readStored(key).filter((id) => !gone.has(id))); } catch { /* still hide unavailable folders */ }
      }
    });
    return () => controller.abort();
  }, [store, key, ids, turn]);

  const folders = loaded.store === store ? ids.map((id) => loaded.entries.get(id))
    .filter((entry) => entry?.kind === "folder" && !entry.deleted) : [];
  const hint = placeHints(folders, store.info.name);

  useChanges(store, (changes) => {
    if (ids.length && changes.some(({ entry, from }) => ids.includes(entry.id) ||
      (entry.kind === "folder" && !folders.length) ||
      (entry.kind === "folder" && folders.some((pin) => pin.path.startsWith(`${from || entry.path}/`))))) reload();
  });

  useLayoutEffect(() => () => { restore.current = null; }, [store, path]);

  // A successful lookup replaces the retry button with a link. Check focus
  // just before the DOM update so tabbing away during the request wins.
  const active = document.activeElement;
  const retryRow = active?.localName === "button" && active.matches(".place")
    ? active.closest(".pin-row") : null;
  useLayoutEffect(() => {
    if (!retryRow || !document.body.contains(retryRow)) return;
    const link = retryRow.querySelector(".place");
    if (link?.localName === "a") link.focus({ preventScroll: true });
  }, [loaded]);

  useLayoutEffect(() => {
    const pending = restore.current;
    if (!pending) return;
    restore.current = null;
    if (pending.href !== location.href || document.querySelector('dialog[open], [role="menu"]')) return;
    const active = document.activeElement;
    if (active && active !== document.body && active !== document.querySelector("main") && !pending.nav?.contains(active)) return;
    if (!pending.id) return pending.fallback?.isConnected && pending.fallback.focus();
    const row = rows.current.get(pending.id);
    if (!row?.isConnected) return;
    row.querySelector(pending.kind === "menu" ? ".pin-menu" : ".place")?.focus();
  }, [ids]);

  // A path may have changed hands before the change feed catches up.
  const open = async (event, id) => {
    if (!isPlainClick(event)) return;
    event.preventDefault();
    const link = event.currentTarget;
    const before = location.href;
    const selected = ++choice.current;
    const entry = await store.api.statID(id).catch(() => null);
    if (choice.current !== selected || !link.isConnected || before !== location.href) return;
    if (entry?.kind !== "folder" || entry.id !== id || entry.deleted) {
      reload();
      return toast("This folder is unavailable. Try again later.", { tone: "error" });
    }
    navigate(urlFor("files", store.info.id, entry.path), { editID: entry.id });
  };

  const move = (id, delta, fromButton) => {
    const href = location.href;
    const nav = rows.current.get(id)?.closest("nav");
    const moved = updateIDs(key, (current) => {
      // Another window can reorder the pins while the menu is open.
      const visible = current.filter((item) => rows.current.has(item));
      const target = visible[visible.indexOf(id) + delta];
      const a = current.indexOf(id);
      const b = current.indexOf(target);
      if (!rows.current.has(id) || a < 0 || b < 0) return null;
      const next = [...current];
      [next[a], next[b]] = [next[b], next[a]];
      return next;
    });
    if (moved) restore.current = { id, kind: fromButton ? "menu" : "link", href, nav };
  };

  const unpin = (id, index) => {
    const next = folders[index + 1]?.id ?? folders[index - 1]?.id;
    const row = rows.current.get(id);
    const nav = row?.closest("nav");
    const fallback = next ? null : siblingPlace(row);
    const href = location.href;
    if (!updateIDs(key, (current) => current.filter((item) => item !== id))) return;
    restore.current = { id: next, fallback, kind: "link", href, nav };
    toast("Unpinned from the sidebar.");
  };

  const menuAt = (entry, index, anchor, fromButton = false) => {
    const label = visibleName(entry.name);
    const { text: context } = hint(entry);
    openMenu(anchor, [
      { label: "Show in folder", icon: "locate", onSelect: () => showInFolder(entry.id) },
      null,
      { label: "Move up", icon: "up", disabled: index === 0, onSelect: () => move(entry.id, -1, fromButton) },
      { label: "Move down", icon: "down", disabled: index === folders.length - 1, onSelect: () => move(entry.id, 1, fromButton) },
      null,
      { label: "Unpin from sidebar", icon: "unpin", onSelect: () => unpin(entry.id, index) },
    ], { label: context ? `${label} (${visibleName(context)})` : label });
  };

  if (!folders.length) return null;
  return html`<div class="side-head"><h2>Pinned</h2></div>
    ${folders.map((entry, index) => {
      const { text: context, dir } = hint(entry);
      const actions = context ? `Actions for ${visibleName(entry.name)} (${visibleName(context)})` : `Actions for ${visibleName(entry.name)}`;
      return html`<div key=${entry.id} class="pin-row" ref=${(el) => { if (el) rows.current.set(entry.id, el); else rows.current.delete(entry.id); }}
        onContextMenu=${(event) => {
          event.preventDefault();
          menuAt(entry, index, { x: event.clientX, y: event.clientY });
        }}
        onKeyDown=${(event) => {
          if (event.key !== "ContextMenu" && !(event.shiftKey && event.key === "F10")) return;
          event.preventDefault();
          const fromButton = event.target.classList?.contains("pin-menu");
          const box = event.target.getBoundingClientRect();
          menuAt(entry, index, fromButton ? event.target : { x: box.left + 24, y: box.bottom }, fromButton);
        }}>
        ${entry.unavailable ? html`<button class="place" onClick=${reload} title="Retry loading pinned folder">
          <${Icon} name="folder" />${entry.name}
        </button>` : html`<${Link} class="place" href=${urlFor("files", store.info.id, entry.path)}
          title=${visibleName(entry.path)} aria-current=${entry.path === path ? "true" : undefined} onClick=${(event) => open(event, entry.id)}>
          <${Icon} name="folder" /><${Name}>${entry.name}<//>${context && html` <small class="pin-place" dir=${dir}><${Name}>${context}<//></small>`}
        <//>`}
        <${IconButton} class="pin-menu" name="more" label=${actions} aria-haspopup="menu"
          onClick=${(event) => {
            event.currentTarget.focus({ preventScroll: true });
            menuAt(entry, index, event.currentTarget, true);
          }} />
      </div>`;
    })}`;
}
