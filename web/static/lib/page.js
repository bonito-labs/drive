import { createContext, html, useContext, useEffect, useLayoutEffect, useRef, useState } from "./html.js";
import { AccountButton, manyDrives, useDrivePicker } from "./account.js";
import { useDropFolder } from "./drop.js";
import { visibleName } from "./format.js";
import { placeOf } from "./list.js";
import { Pinned } from "./places.js";
import { usePreference, useWidths } from "./preferences.js";
import { RecentlyOpened } from "./recent.js";
import { Link, isPlainClick, leave, navigate, openSettings, place, urlFor } from "./router.js";
import { appleKeys } from "./shortcuts.js";
import { useStore } from "./store.js";
import { Icon, IconButton, Name, openMenu } from "./ui.js";

/* The frame every screen shares: the sidebar, the bar above each pane, and two panes with a line to drag between them. */

const app = globalThis.webkit?.messageHandlers?.bonito;
export const inApp = Boolean(app);
export const tell = (message) => { try { app?.postMessage(message); } catch { /* the page works without the app */ } };

/** An empty part of the top of the window moves the window of the Mac app. */
const windowDrag = inApp ? {
  onPointerDown: (event) => event.button === 0 && !event.target.closest("button, a, input, select") && tell({ drag: true }),
  onDblClick: (event) => !event.target.closest("button, a, input, select") && tell({ zoom: true }),
} : {};

/** Where a page has no bar, the window can still be taken by its top. */
export const WindowStrip = () => inApp && html`<div class="window-strip" ...${windowDrag}></div>`;

/** A line between two panes that can be dragged, or moved with the arrow keys. */
function Divider({ label, value, min, max, onChange, onReset }) {
  const start = useRef();
  const set = (next) => onChange(Math.round(Math.max(min, Math.min(max(), next))));
  return html`<div class="divider" role="separator" aria-orientation="vertical" aria-label=${label} aria-valuenow=${Math.round(value())} aria-valuemin=${min} tabindex="0"
    onDblClick=${onReset}
    onPointerDown=${(event) => {
      event.preventDefault();
      event.currentTarget.setPointerCapture(event.pointerId);
      start.current = { x: event.clientX, width: value() };
    }}
    onPointerMove=${(event) => event.buttons === 1 && start.current && set(start.current.width + event.clientX - start.current.x)}
    onKeyDown=${(event) => {
      const by = { ArrowLeft: -16, ArrowRight: 16 }[event.key];
      if (!by) return;
      event.preventDefault();
      set(value() + by);
    }}></div>`;
}

/** Show the list and its selection side by side. */
export function Split({ list, detail, hideDetail = false, drop }) {
  const [width, change] = useWidths("bonito.split");
  const pane = useRef();
  return html`<div class="split" style=${width ? { "--split": `${width}px` } : {}}>
    <div class="split-list" ref=${pane}>${list}</div>
    ${!hideDetail && html`
      <${Divider} label="Width of the list" min=${240} max=${() => pane.current.parentElement.clientWidth - 320} value=${() => pane.current?.clientWidth ?? 0} onChange=${change} onReset=${() => change(0)} />
      <div class="split-detail" ...${drop}>${detail}</div>`}
  </div>`;
}

export const Bar = ({ children, class: extra = "" }) => html`<header class=${`bar ${extra}`} ...${windowDrag}>${children}</header>`;

export const SettingsBack = createContext(null);

/** Back, forward and the current location at the left of the bar. */
export function Nav({ children }) {
  const settings = useContext(SettingsBack);
  if (settings) return html`${settings.back}${children}`;
  const { back, forward } = place();
  return html`<${IconButton} name="back" label="Back" disabled=${!back} onClick=${() => history.back()} />
    <${IconButton} name="forward" label="Forward" disabled=${!forward} onClick=${() => history.forward()} />
    ${children}`;
}

export const Title = ({ children }) => html`<h1 class="bar-title">${children}</h1>`;

function Crumb({ path, id, last, children }) {
  const store = useStore();
  const [over, drop] = useDropFolder(store, path, id);
  return html`<${Link} href=${urlFor("files", store.info.id, path)} title=${visibleName(children)} class=${`crumb ${over ? "drop" : ""}`} aria-current=${last ? "location" : undefined}
    draggable=${false} ...${last ? {} : drop}><${Name}>${children}<//><//>`;
}

/** How many of the last names to show, so that a long one does not squeeze its parents down to a letter. */
function readable(parts, count, width) {
  const need = (name, most) => Math.min(most, 12 + name.length * 8.5);
  while (count > 2) {
    const shown = parts.slice(-count);
    const last = need(shown.pop(), 200);
    const parents = shown.reduce((sum, name) => sum + need(name, 88) + 16, 0);
    if ((count < parts.length ? 44 : 0) + parents + last <= width) break;
    count--;
  }
  return count;
}

export function Crumbs({ path, parent }) {
  const { info } = useStore();
  const bar = useRef();
  const [width, setWidth] = useState(0);
  useLayoutEffect(() => {
    const measure = () => setWidth(bar.current.clientWidth);
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(bar.current);
    return () => observer.disconnect();
  }, []);

  const parts = path ? [info.name, ...path.split("/")] : [info.name];
  // Leave room for the menu and a readable name beside each separator.
  const fits = parts.length * 80 <= width ? parts.length : Math.max(1, Math.floor((width - 28) / 80));
  const count = readable(parts, fits, width);
  const hidden = parts.length - count;
  const pathTo = (index) => parts.slice(1, index + 1).join("/");
  const parents = (event) => openMenu(event.currentTarget, parts.slice(0, hidden).map((label, index) => ({
    label, onSelect: () => navigate(urlFor("files", info.id, pathTo(index))),
  })));
  return html`<nav ref=${bar} class="crumbs" aria-label="Location" style=${{ "--name": `${parts.at(-1).length * .9 + 1}ch` }}>
    ${hidden > 0 && html`<${IconButton} name="more" label="Parent folders" aria-haspopup="menu" onClick=${parents} />`}
    ${parts.slice(hidden).map((part, i) => html`${i + hidden > 0 && html`<${Icon} name="right" />`}
      <${Crumb} key=${i + hidden} path=${pathTo(i + hidden)} id=${i === count - 2 ? parent : undefined} last=${i === count - 1}>${part}<//>`)}
  </nav>`;
}

/** A choice between a few views of the same thing. */
export const Modes = ({ label, modes, value, onChange }) => html`<div class="modes" role="group" aria-label=${label}>
  ${modes.map(([id, name]) => html`<button type="button" key=${id} aria-pressed=${value === id} onClick=${() => onChange(id)}>${name}</button>`)}</div>`;

const PLACES = [["files", "folder", "Files"], ["activity", "activity", "Activity"], ["inbox", "versions", "Review inbox"], ["needs", "needs", "Needs you"], ["trash", "trash", "Trash"]];
const SHARING = [["people", "people", "People"], ["access", "devices", "Agents and devices"]];

const waiting = (count) => count > 0 && html`<b aria-label=${`${count} waiting`}>${count}</b>`;

export function Sidebar({ view, route, folder, drives, needs, elsewhere, trouble, onCreate, children }) {
  const store = useStore();
  const { info, me } = store;
  const [width, change] = useWidths("bonito.sidebar");
  const scope = usePreference("search") === "folder" && view === "files" ? folder : "";
  const box = useRef();
  useLayoutEffect(() => {
    if (width) document.documentElement.style.setProperty("--sidebar", `${width}px`);
    else document.documentElement.style.removeProperty("--sidebar");
  }, [width]);

  const item = ([id, icon, label], onClick) => html`<${Link} key=${id} class="place" href=${urlFor(id, info.id)} onClick=${onClick} aria-current=${view === id ? "page" : undefined}>
    <${Icon} name=${icon} /><span>${label}</span>${id === "needs" && waiting(needs)}<//>`;

  const account = { me, info, drives };
  const compact = manyDrives(drives);
  const showDrives = useDrivePicker(account);
  const switchDrive = (event) => {
    // Safari does not focus a button on click. Return here when My drives closes.
    event.currentTarget.focus({ preventScroll: true });
    showDrives();
  };

  const inside = html`
    <div class="side-top" ...${windowDrag}></div>
    <${Search} view=${view} route=${route} folder=${scope} />
    <nav aria-label="Drive">
      ${PLACES.filter(([id]) => id !== "needs" || needs > 0 || view === "needs").map((entry) => item(entry))}
      <${Pinned} path=${view === "files" ? route.path : undefined} />
      <div class="side-head"><h2>Drives</h2>${onCreate && html`<${IconButton} name="plus" label="Create a drive" onClick=${onCreate} />`}</div>
      ${(compact ? [info] : drives).map((drive) => html`<${Link} key=${drive.id} class="place" href=${urlFor("files", drive.id)} title=${visibleName(drive.name)} aria-current=${drive.id === info.id ? "true" : undefined}>
        <${Icon} name="drive" /><${Name}>${drive.name}<//>${waiting(elsewhere.get(drive.id))}<//>`)}
      ${compact && html`<button type="button" class="place" aria-haspopup="dialog" onClick=${switchDrive}>
        <${Icon} name="switch" /><span>Switch drive…</span></button>`}
      <div class="side-head"><h2>Sharing</h2></div>
      ${SHARING.map((entry) => item(entry, (event) => {
        if (!isPlainClick(event)) return;
        event.preventDefault();
        event.currentTarget.focus({ preventScroll: true });
        openSettings(entry[0]);
      }))}
    </nav>
    <div class="side-foot">
      ${children}
      ${trouble && html`<p class="offline" role="status">${trouble}</p>`}
      <${AccountButton} key=${route.url} ...${account} />
    </div>`;
  return html`<div class="side" ref=${box}>${inside}</div>
    <${Divider} label="Width of the sidebar" min=${160} max=${() => 320} value=${() => box.current?.offsetWidth ?? 0} onChange=${change} onReset=${() => change(0)} />`;
}

/** The sidebar of a page outside a drive: the drives to go to, and the account. */
export function PlainSidebar({ me, drives }) {
  const [width] = useWidths("bonito.sidebar");
  const compact = manyDrives(drives);
  const showDrives = useDrivePicker({ me, drives });
  return html`<div class="side" style=${width && { "--sidebar": `${width}px` }}>
    <div class="side-top" ...${windowDrag}></div>
    <nav aria-label="Drives">
      ${drives.length > 0 && html`<div class="side-head"><h2>Drives</h2></div>`}
      ${!compact && drives.map((drive) => html`<${Link} key=${drive.id} class="place" href=${urlFor("files", drive.id)} title=${visibleName(drive.name)}>
        <${Icon} name="drive" /><${Name}>${drive.name}<//><//>`)}
      ${compact && html`<button type="button" class="place" aria-haspopup="dialog" onClick=${showDrives}>
        <${Icon} name="switch" /><span>Switch drive…</span></button>`}
    </nav>
    <div class="side-foot"><${AccountButton} me=${me} drives=${drives} /></div>
  </div>`;
}

function Search({ view, route, folder = "" }) {
  const { info } = useStore();
  const field = useRef();
  const from = useRef(null);
  const scope = view === "search" ? route.path : folder;
  const [query, setQuery] = useState(route.query.get("q") ?? "");
  const [showRecent, setShowRecent] = useState(false);
  useLayoutEffect(() => setShowRecent(false), [route.url]);
  useLayoutEffect(() => { setQuery(view === "search" ? route.query.get("q") ?? "" : ""); }, [view, scope]);
  useEffect(() => {
    if (view !== "search") return;
    // Returning from a file, let the desktop results restore the selected row.
    if (placeOf(history.state?.results)?.active) return;
    if (!route.query.get("q") || history.state?.visit) field.current.focus();
  }, [view, scope]);
  useLayoutEffect(() => {
    const onKey = (event) => {
      const typing = event.target.closest?.("input, textarea, select, [contenteditable], dialog, .menu");
      const command = event.metaKey || event.ctrlKey;
      if ((event.key !== "/" || command || typing) && (event.key.toLowerCase() !== "k" || !command || event.target.closest?.("dialog"))) return;
      event.preventDefault();
      field.current.focus();
      field.current.select();
      setShowRecent(true);
    };
    addEventListener("keydown", onKey);
    return () => removeEventListener("keydown", onKey);
  }, []);
  // The search is one step in the history, however much is typed. Clearing it goes back to where it began.
  const fromSidebar = () => from.current === place().at - 1;
  const find = (value) => {
    setQuery(value);
    if (value.trim()) {
      if (view !== "search") from.current = place().at;
      navigate(urlFor("search", info.id, scope, { q: value.trim() }), { replace: view === "search" });
    } else if (view === "search") {
      if (fromSidebar()) history.back();
      else if (scope) navigate(urlFor("search", info.id, scope), { replace: true });
      else leave(urlFor("files", info.id));
    }
  };
  const input = html`<label class="search"><${Icon} name="search" /><span class="offscreen">${scope ? `Search in ${scope}` : "Search this drive"}</span>
    <input ref=${field} type="search" placeholder=${folder ? "Search here" : "Search"} value=${query} autocomplete="off" spellcheck=${false} aria-keyshortcuts=${appleKeys() ? "Meta+k" : "Control+k"} onInput=${(event) => find(event.target.value)}
      onFocus=${() => setShowRecent(true)} onClick=${() => setShowRecent(true)}
      onKeyDown=${(event) => {
        if (event.key === "Escape") {
          event.preventDefault();
          if (scope && view === "search" && !fromSidebar()) leave(urlFor("files", info.id, scope));
          else find("");
          event.target.blur();
        }
        if (event.key === "ArrowDown" || event.key === "Enter") {
          event.preventDefault();
          const first = document.querySelector(".recent-open a");
          if (first && event.key === "Enter") first.click();
          else (first ?? document.querySelector("main .list"))?.focus();
        }
      }} />${!query && html`<kbd aria-hidden="true">${appleKeys() ? "⌘K" : "Ctrl K"}</kbd>`}</label>`;
  return html`<div class="search-anchor"
    onFocusOut=${(event) => { if (!event.currentTarget.contains(event.relatedTarget)) setShowRecent(false); }}
    onKeyDown=${(event) => { if (event.key === "Escape") setShowRecent(false); }}>
    ${input}
    ${showRecent && !query && view !== "search" && html`<${RecentlyOpened} scope=${scope} current=${view === "files" ? route.path : ""} />`}
  </div>`;
}
