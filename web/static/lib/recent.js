import { html, useLayoutEffect, useRef, useState } from "./html.js";
import { EntryIcon } from "./entry.js";
import { visibleName } from "./format.js";
import { usePreference } from "./preferences.js";
import { placeHints } from "./places-apart.js";
import { isPlainClick, Link, navigate, urlFor } from "./router.js";
import { useChanges, useStore } from "./store.js";
import { IconButton, Name, toast } from "./ui.js";

// Each open drive has its own short list. A reload, sign-out or drive switch forgets it.
const visits = new WeakMap();

export function clearRecent(store) {
  visits.get(store)?.clear();
}

export function rememberOpened(store, { id, path, name, kind }) {
  if (!visits.has(store)) {
    store.onChanges((changes) => {
      const items = visits.get(store);
      for (const { kind, entry, from } of changes) {
        if (kind !== "move" && kind !== "delete") continue;
        const parent = from || entry.path;
        for (const [key, item] of items) {
          const same = key === entry.id;
          if (!same && !(entry.kind === "folder" && item.path.startsWith(parent + "/"))) continue;
          if (kind === "delete") items.delete(key);
          else if (same) items.set(key, { ...item, path: entry.path, name: entry.name });
          else items.set(key, { ...item, path: entry.path + item.path.slice(parent.length) });
        }
      }
    });
    visits.set(store, new Map());
  }
  const items = visits.get(store);
  items.delete(id);
  items.set(id, { id, path, name, kind });
  if (items.size > 6) items.delete(items.keys().next().value);
}

/** Resolve a short list's links by identity. The name may have changed hands while the feed was reconnecting. */
export function useOpenRecent(scope, unavailable) {
  const store = useStore();
  const choice = useRef(0);
  return async (event, id) => {
    if (!isPlainClick(event)) return;
    event.preventDefault();
    const link = event.currentTarget;
    const before = location.href;
    const selected = ++choice.current;
    const entry = await store.api.statID(id).catch((error) => error.code === "not_found" ? { deleted: true } : null);
    if (choice.current !== selected || !link.isConnected || before !== location.href) return;
    if (!entry || entry.deleted || entry.id !== id || (scope && !entry.path.startsWith(scope + "/"))) {
      if (entry) unavailable(id);
      return toast("This item is unavailable. Try again later.", { tone: "error" });
    }
    document.querySelector(".search input")?.blur();
    store.seen.set(entry.path, entry);
    // Keep the entry's identity across navigation in case it moves again before PathView reads it.
    navigate(urlFor("files", store.info.id, entry.path), { editID: entry.id });
  };
}

export function RecentlyOpened({ scope = "", current = "", children }) {
  const store = useStore();
  const enabled = usePreference("recent");
  const [, refresh] = useState(0);
  const section = useRef();
  const focusNext = useRef(null);
  const items = visits.get(store);
  const open = useOpenRecent(scope, (id) => {
    items?.delete(id);
    refresh((n) => n + 1);
  });
  useChanges(store, (changes) => {
    if (changes.some(({ kind }) => kind === "move" || kind === "delete")) refresh((n) => n + 1);
  });
  const opened = [...(items?.values() ?? [])].reverse().filter(({ path }) => !scope || path.startsWith(scope + "/"));
  const rows = opened.filter(({ path }) => path !== current).slice(0, 5);
  useLayoutEffect(() => {
    const id = focusNext.current;
    if (!id) return;
    focusNext.current = null;
    const index = rows.findIndex((item) => item.id === id);
    if (index >= 0) section.current?.querySelectorAll(".recent-item")[index]?.querySelector("a")?.focus({ preventScroll: true });
  });
  if (!enabled || !rows.length) return children ?? null;
  const here = opened.find(({ path }) => path === current);
  const choices = here ? [...rows, here] : rows;
  const hint = placeHints(choices, store.info.name);
  const remove = (entry) => {
    if (!items?.has(entry.id)) return;
    const at = rows.findIndex((item) => item.id === entry.id);
    const els = [...(section.current?.querySelectorAll(".recent-item") ?? [])];
    const active = document.activeElement;
    const inside = Boolean(els[at]?.contains(active));
    const nextRows = opened.filter((item) => item.id !== entry.id && item.path !== current).slice(0, 5);
    if (inside) {
      const target = nextRows[at] ?? nextRows[at - 1];
      if (target) {
        const currentAt = rows.findIndex((item) => item.id === target.id);
        if (currentAt >= 0) els[currentAt]?.querySelector("a")?.focus({ preventScroll: true });
        else {
          // A 6th item is about to take the last slot; keep focus in the popover until layout commits.
          els[at - 1]?.querySelector("a")?.focus({ preventScroll: true });
          focusNext.current = target.id;
        }
      } else {
        document.querySelector(".search input")?.focus({ preventScroll: true });
      }
    }
    items.delete(entry.id);
    refresh((n) => n + 1);
  };
  const move = (event) => {
    if (event.isComposing) return;
    const modified = event.metaKey || event.ctrlKey || event.altKey || event.shiftKey;
    const itemsEl = [...event.currentTarget.querySelectorAll(".recent-item")];
    const at = itemsEl.indexOf(event.target.closest?.(".recent-item"));
    if (event.key === "ArrowDown" && !modified) itemsEl[(at + 1) % itemsEl.length]?.querySelector("a")?.focus();
    else if (event.key === "ArrowUp" && !modified && at > 0) itemsEl[at - 1]?.querySelector("a")?.focus();
    else if ((event.key === "ArrowUp" && !modified) || event.key === "Escape") {
      document.querySelector(".search input")?.focus();
    } else if ((event.key === "Delete" || event.key === "Backspace") && !modified && at >= 0) {
      remove(rows[at]);
    } else return;
    event.preventDefault();
  };
  return html`<section ref=${section} class="recent-open" aria-labelledby="recent-open-title" onKeyDown=${move}>
    <h2 id="recent-open-title">Recently opened</h2>
    ${rows.map((entry) => {
      const { text, dir } = hint(entry);
      const name = visibleName(entry.name) + (text ? " in " + visibleName(text) : "");
      return html`<div class="recent-item" key=${entry.id}>
        <${Link} href=${urlFor("files", store.info.id, entry.path)}
          title=${visibleName(entry.path)} aria-keyshortcuts="Delete Backspace"
          onMouseDown=${(event) => { if (isPlainClick(event)) event.preventDefault(); }}
          onClick=${(event) => open(event, entry.id)}>
          <${EntryIcon} entry=${entry} /><${Name}>${entry.name}<//>
          ${text && html`<small dir=${dir}><${Name}>${text}<//></small>`}
        <//>
        <${IconButton} name="close" class="recent-remove" label=${`Remove ${name} from recently opened`}
          onMouseDown=${(event) => { if (isPlainClick(event)) event.preventDefault(); }}
          onClick=${() => remove(entry)} />
      </div>`;
    })}
  </section>`;
}
