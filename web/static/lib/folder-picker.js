import { html, useLayoutEffect, useMemo, useRef, useState } from "./html.js";
import { globForSearch, visibleName } from "./format.js";
import { useChanges } from "./store.js";
import { Button, Icon, IconButton, Loading, Name, Notice, cause, openDialog, useLoad } from "./ui.js";

const FIND_LIMIT = 50;
const FIND_PAGES = 5;
const parentOf = (path) => path.slice(0, Math.max(0, path.lastIndexOf("/")));

// Only match the selected folders and their descendants, never another folder with a similar name.
function blockedReason(entry, blocked) {
  if (blocked.ids.has(entry.id)) return "This folder";
  if (blocked.paths.size) {
    for (let path = entry.path; path; path = parentOf(path)) {
      if (blocked.paths.has(path)) return "Inside selection";
    }
  }
  return "";
}

async function findFolders(store, text, signal) {
  const clean = text.normalize("NFC");
  const encoder = new TextEncoder();
  if (encoder.encode(clean).length > 4096 || clean.split("/").some((part) => encoder.encode(part).length > 255)) {
    throw new Error("That search is too long. Use a shorter folder name.");
  }
  const glob = globForSearch(clean);
  const matches = new Map();
  let cursor;
  for (let page = 0; page < FIND_PAGES; page++) {
    const result = await store.api.list({ recursive: true, glob, limit: 200, cursor }, signal);
    for (const entry of result.entries) {
      if (entry.kind === "folder" && entry.id && entry.path) matches.set(entry.id, entry);
    }
    cursor = result.cursor;
    if (!cursor || matches.size >= FIND_LIMIT) break;
  }
  const entries = [...matches.values()];
  const needle = clean.toLowerCase();
  const rank = (entry) => {
    const name = entry.name.toLowerCase();
    return name === needle ? 0 : name.startsWith(needle) ? 1 : 2;
  };
  entries.sort((a, b) => rank(a) - rank(b) || a.path.split("/").length - b.path.split("/").length || a.path.localeCompare(b.path));
  return { text, entries: entries.slice(0, FIND_LIMIT), more: !!cursor || entries.length > FIND_LIMIT };
}

function listKeys(list, input, enter = false) {
  return (event) => {
    if (event.isComposing || event.metaKey || event.altKey || event.ctrlKey || event.shiftKey) return;
    const items = [...list.current.querySelectorAll("button:enabled")];
    const i = items.indexOf(event.target);
    if (event.key === "ArrowDown" || event.key === "ArrowUp") {
      event.preventDefault();
      if (event.key === "ArrowUp" && i === 0) input.current?.focus();
      else items[i + (event.key === "ArrowDown" ? 1 : -1)]?.focus();
    } else if (i >= 0 && (event.key === "Home" || event.key === "End")) {
      event.preventDefault();
      items[event.key === "Home" ? 0 : items.length - 1]?.focus();
    } else if (enter && event.key === "Enter" && i < 0 && items.length === 1) {
      event.preventDefault();
      items[0].click();
    }
  };
}

function FindFolder({ store, blocked, step, close, previous }) {
  const [query, setQuery] = useState(previous);
  const [search, setSearch] = useState(previous);
  const input = useRef();
  const list = useRef();
  const keys = listKeys(list, input);
  const clean = query.trim().replace(/^\/+|\/+$/g, "");
  const { data, loading, error, reload } = useLoad(
    (signal) => search ? findFolders(store, search, signal) : Promise.resolve(null), [store, search],
  );
  useLayoutEffect(() => {
    input.current.focus();
    input.current.select();
  }, []);
  const submit = (event) => {
    event.preventDefault();
    if (!clean) return;
    list.current.scrollTop = 0;
    if (search === clean) reload();
    else setSearch(clean);
  };
  return html`
    <form class="move-find-form" onSubmit=${submit}>
      <input ref=${input} type="search" class="folder-filter" placeholder="Folder name or path" aria-label="Find folder"
        value=${query} onInput=${(event) => { setQuery(event.target.value); setSearch(""); }} onKeyDown=${keys} />
      <${Button} type="submit" disabled=${!clean} busy=${!!search && loading}>Search<//>
    </form>
    <div class="picker folder-results" role="group" aria-label="Matching folders" aria-busy=${!!search && loading} ref=${list} onKeyDown=${keys}>
      ${!search ? html`<p class="muted" role="status">Search folders anywhere in this drive.</p>`
        : error ? html`<${Notice} tone="error" action=${html`<${Button} onClick=${reload}>Try again<//>`}>${cause(error)}<//>`
        : loading || data?.text !== search ? html`<${Loading} label="Searching folders" />`
        : html`
          ${data.entries.map((entry) => {
            const why = blockedReason(entry, blocked);
            return html`<button type="button" key=${entry.id} class="picker-result" disabled=${!!why} onClick=${() => step(entry, search)}>
              <${Icon} name="folder" kind="folder" />
              <span class="picker-label">
                <${Name}>${entry.name}<//>
                <span class="picker-path muted"><${Name}>${parentOf(entry.path) || store.info.name}<//></span>
              </span>
              ${why ? html`<span class="picker-note muted">${why}</span>` : html`<${Icon} name="right" />`}
            </button>`;
          })}
          ${!data.entries.length && !data.more && html`<p class="muted" role="status">No matching folders.</p>`}
          ${data.more && html`<p class="muted picker-more" role="status">${data.entries.length === FIND_LIMIT
            ? `Showing the first ${FIND_LIMIT} matches.` : "Search stopped early."} Type more of the name to narrow it down.</p>`}`}
    </div>
    <div class="actions">
      <${Button} onClick=${() => close()}>Cancel<//>
      <${Button} tone="primary" disabled>Move here<//>
    </div>`;
}

/** Each location gets its own load. Its predecessor's rows cannot be clicked while it opens. */
function FolderChoices({ store, at, step, blocked, action, same, close }) {
  const expected = useRef(at.id);
  const list = useRef();
  const input = useRef();
  const [filter, setFilter] = useState("");
  const { data, loading, error, reload } = useLoad(async (signal) => {
    const page = await store.api.folders(at.path, expected.current, signal);
    if (!signal.aborted) expected.current = page.id;
    return page;
  }, []);
  useChanges(store, (changes) => {
    const touches = (path) => path === at.path || at.path.startsWith(path + "/") ||
      path.slice(0, Math.max(0, path.lastIndexOf("/"))) === at.path;
    if (changes.some(({ entry, from }) => entry.kind === "folder" && (touches(entry.path) || from && touches(from)))) reload();
  });
  const folders = loading ? [] : data?.entries ?? [];
  const query = filter.trim().toLowerCase();
  const shown = query ? folders.filter((entry) => entry.name.toLowerCase().includes(query)) : folders;
  const keys = listKeys(list, input, true);
  const currentBlocked = data && blockedReason({ path: at.path, id: data.id }, blocked);
  return html`
    ${(folders.length > 7 || filter) && html`<input ref=${input} type="search" class="folder-filter" placeholder="Filter folders" aria-label="Filter folders"
      value=${filter} onInput=${(event) => setFilter(event.target.value)} onKeyDown=${keys} />`}
    <div class="picker" role="group" aria-label="Subfolders" aria-busy=${loading} ref=${list} onKeyDown=${keys}>
      ${error && html`<${Notice} tone="error" action=${html`<${Button} onClick=${reload}>Try again<//>`}>${cause(error)}<//>`}
      ${loading && html`<${Loading} label="Opening folder" />`}
      ${shown.map((entry) => html`<button type="button" key=${entry.id} disabled=${Boolean(blockedReason(entry, blocked))} onClick=${() => step(entry)}>
        <${Icon} name="folder" kind="folder" /><${Name}>${entry.name}<//><${Icon} name="right" /></button>`)}
      ${!loading && data && !shown.length && html`<p class="muted" role="status">${query ? "No matching folders." : "No subfolders."}</p>`}
    </div>
    ${currentBlocked && html`<p class="muted" role="status">A folder cannot move into itself.</p>`}
    <div class="actions">
      <${Button} onClick=${() => close()}>Cancel<//>
      <${Button} tone="primary" disabled=${same || loading || !data?.id || !!error || !!currentBlocked}
        onClick=${() => close({ path: at.path, id: data.id })}>${action}<//>
    </div>`;
}

function Picker({ store, title, action, not, start, close }) {
  const moving = not.length > 0;
  const [paths, setPaths] = useState(() => new Map(not.filter((entry) => entry.kind === "folder").map((entry) => [entry.id, entry.path])));
  const blocked = useMemo(() => ({ ids: new Set(not.map((entry) => entry.id)), paths: new Set(paths.values()) }), [paths, not]);
  const [at, setAt] = useState({ path: start, id: not[0]?.parent });
  const [finding, setFinding] = useState(false);
  const nav = useRef();
  const toggle = useRef();
  const previous = useRef("");
  const focus = useRef();

  useChanges(store, (changes) => {
    if (!paths.size) return;
    setPaths((old) => {
      let next = old;
      for (const { kind, entry, from } of changes) {
        if (kind !== "move" || entry.kind !== "folder") continue;
        for (const [id, path] of next) {
          if (id !== entry.id && (!from || !path.startsWith(from + "/"))) continue;
          if (next === old) next = new Map(old);
          next.set(id, entry.path + (id === entry.id ? "" : path.slice(from.length)));
        }
      }
      return next;
    });
  });

  useLayoutEffect(() => {
    if (finding) return;
    focus.current?.focus();
    focus.current = null;
    if (moving) nav.current.scrollTop = nav.current.scrollHeight;
  }, [finding, at]);

  const step = ({ path, id }, search) => {
    if (search) previous.current = search;
    focus.current = nav.current;
    setFinding(false);
    setAt({ path, id });
  };
  const browse = () => {
    focus.current = toggle.current;
    setFinding(false);
  };
  const goUp = () => step({ path: parentOf(at.path) });
  const keys = (event) => {
    if (event.isComposing) return;
    if (finding && event.key === "Escape") browse();
    else if ((event.metaKey || event.ctrlKey) && !event.altKey && !event.shiftKey && event.key.toLowerCase() === "k") setFinding(true);
    else if (!finding && at.path && (event.altKey || event.metaKey) && !event.ctrlKey && !event.shiftKey && event.key === "ArrowUp") goUp();
    else return;
    event.preventDefault();
    event.stopPropagation();
  };
  const parts = at.path ? at.path.split("/") : [];
  const crumbs = html`<nav class="crumbs plain" aria-label="Folder" tabindex="-1" ref=${nav}>
    ${[store.info.name, ...parts].map((part, i) => html`
      ${i > 0 && html`<${Icon} name="right" />`}
      ${i === parts.length ? html`<b aria-current="true" title=${visibleName(part)}><${Name}>${part}<//></b>`
        : html`<button type="button" title=${visibleName(part)} onClick=${() => step({ path: parts.slice(0, i).join("/") })}><${Name}>${part}<//></button>`}`)}
  </nav>`;
  const choices = html`<${FolderChoices} key=${`${at.id || ""}\0${at.path}`} store=${store} at=${at} step=${step} blocked=${blocked}
    action=${action} same=${moving && at.path === start} close=${close} />`;
  if (!moving) return html`<h2>${title}</h2>${crumbs}${choices}`;

  // Keep the inspected folder mounted so a search cannot forget its expected ID.
  return html`<div class="move-picker" onKeyDown=${keys}>
    <div class="move-picker-head">
      <h2 title=${title}>${title}</h2>
      <button type="button" class="button quiet move-find-toggle" ref=${toggle} aria-expanded=${finding}
        onClick=${() => finding ? browse() : setFinding(true)}>
        <${Icon} name=${finding ? "back" : "search"} />${finding ? "Browse" : "Find folder"}
      </button>
    </div>
    <div class="move-picker-panel" hidden=${finding}>
      <div class="move-picker-nav">
        <${IconButton} name="up" label="Parent folder" class="move-up" disabled=${!at.path} onClick=${goUp} />
        ${crumbs}
      </div>
      ${choices}
    </div>
    ${finding && html`<div class="move-picker-panel">
      <${FindFolder} store=${store} blocked=${blocked} step=${step} close=${close} previous=${previous.current} />
    </div>`}
  </div>`;
}

/** Walk folders to pick a grant scope. Moves may also find a destination by name or path. */
export function pickFolder(store, { title, action, not = [], start = "" }) {
  return openDialog(({ close }) => html`<${Picker} store=${store} title=${title} action=${action}
    not=${not} start=${start} close=${close} />`, { label: title });
}
