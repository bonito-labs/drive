import Combobox from "../vendor/@github/combobox-nav.js";
import { html, useLayoutEffect, useRef, useState } from "../lib/html.js";
import { visibleName } from "../lib/format.js";
import { foldName } from "../lib/ops.js";
import { appleKeys } from "../lib/shortcuts.js";
import { Icon, IconButton, Name } from "../lib/ui.js";

// Match the labels first, then the names people use to describe them.
const preferenceTerms = [
  ["appearance", "Appearance", "theme themes dark light system mode color colour"],
  ["startup-drive", "Startup drive", "open at startup launch default last used"],
  ["start", "Open to", "startup launch start page files activity"],
  ["search", "Look in", "search location entire drive current folder scope"],
  ["recent", "Show recent items", "history search"],
  ["spacing", "Row spacing", "compact spacious density files list height"],
  ["sort", "Sort by", "sorting order name changed date when size files"],
  ["columns", "Columns", "changed by when size files table"],
  ["foldersFirst", "Folders first", "sorting order files directories"],
  ["preview", "Show preview pane", "files hide side panel"],
  ["widths", "Reset widths", "sidebar list column size layout resize"],
];
const sectionTerms = {
  profile: "display name account device server version role",
  drives: "switch create drive filter startup",
  preferences: "options appearance files startup",
  shortcuts: "keys hotkeys commands undo select rename open save edit trash delete quick look find in text next previous match zoom fit pan image",
  storage: "link bucket s3 supabase aws amazon cloud files disk keys region shared computers sync limit space",
  people: "share sharing invite members roles permissions",
  access: "connect agent device sandbox token folder rules sign out",
  drive: "shared link rename drive",
};

function matching(items, query) {
  const words = foldName(query).split(/\s+/).filter(Boolean);
  const has = (text) => {
    const parts = foldName(text).split(/\s+/);
    return words.every((word) => parts.some((part) => part.startsWith(word)));
  };
  return items.filter((item) => has(`${item.label} ${item.terms}`)).sort((a, b) => has(b.label) - has(a.label));
}

function results(query, personal, shared, scope, managing) {
  const preferences = preferenceTerms.filter(([key]) => key !== "startup-drive" || personal.some(([id]) => id === "drives"))
    .map(([key, label, terms]) => ({ key, label, terms, section: "preferences", group: "Preferences" }));
  const entry = (key, label, group, drive) => ({ key, label, terms: sectionTerms[key], section: key, group, drive });
  const items = [
    ...preferences,
    ...personal.map(([key, , label]) => entry(key, label, "Sections")),
  ];
  if (scope) {
    const group = `Sharing · ${scope.name}`;
    for (const [key, , label] of shared) items.push(entry(key, label, group, managing ? scope.id : undefined));
    items.push(entry("drive", "File links", group, scope.id));
  }
  const groups = new Map();
  for (const item of matching(items, query)) {
    if (!groups.has(item.group)) groups.set(item.group, []);
    groups.get(item.group).push(item);
  }
  return groups;
}

export function SettingsSearch({ field, personal, shared, scope, managing, onPick, children }) {
  const [query, setQuery] = useState("");
  const list = useRef();
  const nav = useRef();
  const searching = Boolean(query.trim());
  const groups = searching && results(query, personal, shared, scope, managing);
  useLayoutEffect(() => {
    const combo = new Combobox(field.current, list.current, {
      tabInsertsSuggestions: false, firstOptionSelectionMode: "selected",
    });
    nav.current = combo;
    return () => combo.destroy();
  }, []);
  useLayoutEffect(() => {
    if (!searching) return;
    list.current.scrollTop = 0;
    nav.current.start();
    return () => nav.current.stop();
  }, [query, scope?.id, personal.length]);

  const clear = () => {
    setQuery("");
    field.current.focus();
  };
  const pick = (item) => {
    setQuery("");
    onPick(item);
  };
  return html`
    <div class="settings-search">
      <${Icon} name="search" />
      <input type="text" aria-label="Search settings" placeholder="Search settings" ref=${field}
        autocomplete="off" spellcheck=${false} value=${query} aria-keyshortcuts=${appleKeys() ? "Meta+K" : "Control+K"}
        onInput=${(event) => setQuery(event.target.value)}
        onKeyDownCapture=${(event) => {
          if (event.isComposing) return event.stopPropagation();
          if (event.key === "Escape" && query) {
            event.preventDefault();
            clear();
          }
        }} />
      ${query && html`<${IconButton} name="close" label="Clear settings search" onClick=${clear} />`}
    </div>
    <div id="settings-results" ref=${list} role="listbox" aria-label="Settings results" hidden=${!searching}>
      ${searching && [...groups].map(([name, items]) => html`<div key=${name} role="group" aria-label=${visibleName(name)}>
        <div class="muted" aria-hidden="true"><${Name}>${name}<//></div>
        ${items.map((item) => html`<div key=${item.key} id=${`setting-${item.key}`} role="option"
          onClick=${() => pick(item)}>${item.label}</div>`)}
      </div>`)}
    </div>
    ${searching && !groups.size && html`<p class="muted" role="status">No matching settings</p>`}
    ${!searching && html`<div class="settings-links">${children}</div>`}`;
}
