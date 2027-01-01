import { useLayoutEffect, useState } from "./html.js";

const KEY = "bonito.preferences";
const SORT = "bonito.sort";
export const appearances = ["System", "Light", "Dark"];
export const spacings = ["Compact", "Spacious"];
export const fileColumns = { who: "Changed by", changed: "When", size: "Size" };

const letters = ["A to Z", "Z to A"];
export const sortOrders = {
  name: letters, changed: ["Newest first", "Oldest first"], size: ["Largest first", "Smallest first"], who: letters,
};

function read(key) {
  try { return JSON.parse(localStorage.getItem(key)); } catch { return null; }
}

// Keep the original sort key so choices made from the column headings carry over.
export function preferences(saved, sort) {
  const by = sort?.by;
  return {
    appearance: appearances.includes(saved?.appearance) ? saved.appearance : "System",
    spacing: spacings.includes(saved?.spacing) ? saved.spacing : "Compact",
    start: saved?.start === "activity" ? "activity" : "files",
    search: saved?.search === "folder" ? "folder" : "drive",
    recent: saved?.recent !== false,
    foldersFirst: saved?.foldersFirst !== false,
    preview: saved?.preview !== false,
    columns: Object.keys(fileColumns).filter((key) => !Array.isArray(saved?.columns) || saved.columns.includes(key)),
    sort: Object.keys(sortOrders).includes(by) ? { by, reversed: sort.reversed === true } : { by: "name", reversed: false },
  };
}

let current = preferences(read(KEY), read(SORT));
let pending = {};
const listeners = new Set();

export function onPreferences(change) {
  listeners.add(change);
  return () => listeners.delete(change);
}

export function usePreference(name) {
  const value = () => name ? current[name] : current;
  const [choice, setChoice] = useState(value);
  useLayoutEffect(() => {
    const update = () => setChoice(value());
    update();
    return onPreferences(update);
  }, [name]);
  return choice;
}

export function choose(name, value) {
  current = { ...current, [name]: value };
  if (name !== "sort") pending[name] = value;
  listeners.forEach((change) => change());
  const { sort, ...settings } = current;
  try {
    if (name === "sort") localStorage.setItem(SORT, JSON.stringify(sort));
    else {
      // Another tab may have changed unrelated settings since this one opened.
      const saved = read(KEY);
      const latest = saved && typeof saved === "object" && !Array.isArray(saved) ? saved : settings;
      localStorage.setItem(KEY, JSON.stringify({ ...latest, ...pending }));
      pending = {};
    }
    return true;
  } catch { return false; }
}

export const startPage = () => current.start;
export const darkAppearance = (systemDark) => current.appearance === "Dark" || (current.appearance === "System" && systemDark);
export const useRowSpacing = () => usePreference("spacing") === "Spacious" ? 8 : 0;

// Dragging a divider only needs to redraw its own pane. A reset reaches all open panes.
const widths = ["bonito.sidebar", "bonito.split", "bonito.columns"];
const resets = new Set();

export function useWidths(key) {
  const [value, setValue] = useState(() => {
    const saved = read(key);
    if (key === "bonito.columns") return saved && typeof saved === "object" && !Array.isArray(saved) ? saved : null;
    return Number.isFinite(saved) && saved > 0 ? saved : null;
  });
  useLayoutEffect(() => {
    const reset = () => setValue(null);
    resets.add(reset);
    return () => resets.delete(reset);
  }, []);
  return [value, (next) => {
    setValue(next);
    try { localStorage.setItem(key, JSON.stringify(next)); } catch { /* private windows may refuse */ }
  }];
}

export function resetWidths() {
  resets.forEach((reset) => reset());
  try {
    for (const key of widths) localStorage.removeItem(key);
    return true;
  } catch { return false; }
}
