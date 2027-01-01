import { html, useEffect, useLayoutEffect, useMemo, useRef, useState } from "../lib/html.js";
import { newKey, openDrive, request } from "../lib/api.js";
import { EntryIcon } from "../lib/entry.js";
import { globForSearch, plural, visibleName } from "../lib/format.js";
import { isConflictCopy } from "../lib/kinds.js";
import { Lines, List, placeOf, setPlace } from "../lib/list.js";
import { Bar, Nav, Split, Title } from "../lib/page.js";
import { placesApart } from "../lib/places-apart.js";
import { useShowInFolder } from "../lib/places.js";
import { RecentlyOpened } from "../lib/recent.js";
import { Link, navigate, place, urlFor } from "../lib/router.js";
import { appleKeys } from "../lib/shortcuts.js";
import { useEntry, useStore } from "../lib/store.js";
import { Button, Empty, Icon, Loading, Name, Notice, cause, openMenu } from "../lib/ui.js";
import { placesOf } from "../lib/words.js";
import { folderOf } from "./activity.js";
import { FileView } from "./file.js";
import { Peek } from "./files.js";

export { placesApart };

const PAUSE = 100;
const NAMES = 200;
const MATCHES = 100;
const BEST = 100;
const LEAD = 16;
const LINE = 200;
const FILTERS = [["all", "All"], ["names", "Names"], ["contents", "Contents"], ["folders", "Folders"]];

function ResultFilters({ value, choices, change, focusResults }) {
  const keys = (event) => {
    if (event.metaKey || event.ctrlKey || event.altKey || event.shiftKey) return;
    if (event.key === "ArrowDown") {
      event.preventDefault();
      focusResults();
      return;
    }
    const at = choices.findIndex(([key]) => key === value);
    const next = { ArrowLeft: at - 1, ArrowRight: at + 1, Home: 0, End: choices.length - 1 }[event.key];
    if (next === undefined) return;
    event.preventDefault();
    const index = (next + choices.length) % choices.length;
    event.currentTarget.children[index].focus();
    change(choices[index][0]);
  };
  return html`<div class="result-filters" role="toolbar" aria-label="Filter results" onKeyDown=${keys}>
    ${choices.map(([key, label, count]) => html`<button type="button" key=${key} aria-label=${label} aria-pressed=${value === key}
      aria-description=${count == null ? undefined : plural(count, "result")}
      tabindex=${value === key ? 0 : -1} onClick=${() => change(key)}>${label}<span>${count}</span></button>`)}
  </div>`;
}

/**
 * Cuts a line around the first match.
 * @param {string} text
 * @param {string} query
 * @returns {[string, string, string]} before, the match, after
 */
export function excerpt(text, query) {
  const { at, length } = placesOf(text, query)[0] ?? { at: 0, length: 0 };
  const match = text.slice(at, at + length);
  let before = text.slice(0, at).trimStart();
  if (before.length > LEAD + 10) before = `…${before.slice(-LEAD).replace(/^[\udc00-\udfff]/, "")}`;
  let after = text.slice(at + match.length);
  const room = Math.max(20, LINE - before.length - match.length);
  if (after.length > room) after = `${after.slice(0, room).replace(/[\ud800-\udbff]$/, "")}…`;
  return [before, match, after];
}

const MARKUP = /\.(svg|html?|xml)$/i;
const MARKDOWN = /\.(md|markdown)$/i;

/** Without the signs of a heading, a list, a table, a link, bold text or markup, unless they are what is searched for. */
export function plainly(text, query, name = "") {
  const words = MARKUP.test(name) ? text.replace(/<[^>]*(>|$)|^[^<]*>/g, " ").trim()
    : MARKDOWN.test(name) ? text.replace(/!?\[([^\]]+)\]\([^)\s]+\)/g, "$1").replace(/\*\*(\S|\S.*?\S)\*\*/g, "$1") : text;
  const plain = words.replace(/^\s*\|(.*)$/, (_, cells) => cells.replace(/\s*\|\s*$/, "").replace(/\s*\|\s*/g, ", ")).replace(/^(?:[\s#>*+-]|\[[ x]\] )+/, "");
  if (plain === text) return text;
  // A word in the cleaned line can still match after the literal query was removed.
  const literal = query.toLowerCase();
  if (plain.toLowerCase().includes(literal)) return plain;
  if (text.toLowerCase().includes(literal)) return text;
  const [cleaned] = placesOf(plain, query);
  if (!cleaned) return text;
  // Only a whole match can span punctuation, including after accent folding.
  const separator = /[^\p{L}\p{N}]/u;
  if (separator.test(query) && !separator.test(plain.slice(cleaned.at, cleaned.at + cleaned.length))) {
    const [original] = placesOf(text, query);
    if (original && separator.test(text.slice(original.at, original.at + original.length))) return text;
  }
  return plain;
}

function Marked({ parts: [before, match, after], snippet = false }) {
  // Leave the space before the match outside the right-aligned excerpt.
  const lead = snippet && match ? before.trimEnd() : "";
  return html`<bdi>${lead && html`<span class="hit-lead"><${Name}>${lead}<//></span>`}${visibleName(before.slice(lead.length))}${match && html`<mark>${visibleName(match)}</mark>`}${visibleName(after)}</bdi>`;
}

function markName(name, query) {
  const text = name.normalize("NFC");
  const [found] = placesOf(text, query);
  return found ? [text.slice(0, found.at), text.slice(found.at, found.at + found.length), text.slice(found.at + found.length)] : [name, "", ""];
}

const fileOf = ({ id, path, rev }, lines) => {
  const name = path.split("/").at(-1);
  return { id, lines, name, hit: { id, rev, path }, entry: { id, path, kind: "file", name } };
};

function together(matches) {
  const files = new Map();
  for (const match of matches) {
    if (!files.has(match.id)) files.set(match.id, []);
    files.get(match.id).push(match);
  }
  return [...files.values()].map((lines) => fileOf(lines[0], lines));
}

/** Files with the words, the best first. Part of a word is no word, so that is looked for letter by letter. */
async function insideFiles(api, query, folder, before, signal) {
  // Operators like := can only match literally. Ranked search needs a word.
  if (!before && /[\p{L}\p{N}]/u.test(query)) {
    const best = await api.search({ query, folder, limit: BEST }, signal).catch((error) => {
      if (error.code === "invalid") return { hits: [], complete: true };
      throw error;
    });
    if (best.hits.length) return { ...best, files: best.hits.map((hit) => fileOf(hit, hit.lines ?? [])) };
    before = { matches: [], unread: best.unread };
  }
  before ??= { matches: [] };
  const page = await api.grep({ pattern: query, folder, literal: true, ignoreCase: true, context: 0, limit: MATCHES, cursor: before.cursor }, signal);
  const matches = [...before.matches, ...page.matches];
  return { ...page, matches, files: together(matches), unread: before.unread, skipped: (before.skipped ?? 0) + (page.skipped ?? 0) };
}

/** The answer to one query. Answers to earlier queries are never shown. */
function useAnswer(query, ask) {
  const [state, setState] = useState({});
  const controller = useRef();
  useEffect(() => {
    if (!query) return;
    controller.current = new AbortController();
    run(undefined, controller.current.signal);
    return () => controller.current.abort();
  }, [query]);
  const run = async (before, signal) => {
    try {
      const data = await ask(query, before, signal);
      if (!signal.aborted) setState({ query, data });
    } catch (error) {
      if (!signal.aborted) setState({ query, error, data: before });
    }
  };
  const current = state.query === query ? state : {};
  return { ...current, more: () => run(current.data, controller.current.signal) };
}

const ELSEWHERE = 5;

/** The other drives that hold something for these words, and how many files each. */
function useElsewhere(query, here) {
  const [state, setState] = useState({});
  useEffect(() => {
    if (!query) return;
    const controller = new AbortController();
    const { signal } = controller;
    const count = async (api) => {
      const ranked = /[\p{L}\p{N}]/u.test(query) ? await api.search({ query, limit: 1 }, signal).catch(() => undefined) : undefined;
      if (ranked?.total) return ranked;
      signal.throwIfAborted();
      const { entries, more } = await api.list({ recursive: true, glob: globForSearch(query), limit: NAMES }, signal);
      return { total: entries.length, more };
    };
    const run = async () => {
      const { drives } = await request("GET", "/v1/drives", { signal });
      const others = drives.filter((drive) => drive.id !== here);
      const found = [];
      // Reserve a place for each lookup, so a late match never displaces a
      // link already on screen. An empty drive gives its place back.
      let slots = ELSEWHERE;
      let next = 0;
      const scan = async () => {
        while (!signal.aborted && slots && next < others.length) {
          const order = next++;
          const { id, name } = others[order];
          slots--;
          const { total, more } = await count(openDrive(id)).catch(() => ({ total: 0 }));
          if (signal.aborted) return;
          if (!total) {
            slots++;
            continue;
          }
          found.push({ order, id, name, total, more });
          found.sort((a, b) => a.order - b.order);
          setState({ query, here, found: [...found] });
        }
      };
      // Leave connections free for the current drive and its preview.
      await Promise.all([scan(), scan(), scan()]);
    };
    setState({ query, here, found: [] });
    run().catch(() => {});
    return () => controller.abort();
  }, [query, here]);
  return state.query === query && state.here === here ? state.found : [];
}

// A preview can open an editor without going through the row. Keep the selection
// with this visit, without writing browser history on every arrow key.
function rememberResult(id, visit) {
  const spot = `search:${place().at}`;
  if (history.state?.results !== spot) history.replaceState({ ...history.state, results: spot }, "");
  else if (!visit && placeOf(spot)?.active === id) return;
  setPlace(spot, { active: id, visit });
}

// Back and a new click can reuse place().at. Give each hit its own visit
// key so only this open drive holds the words, and only in memory.
const hits = new WeakMap();

function rememberHit(store, hit) {
  if (!hit) return;
  if (!hits.has(store)) hits.set(store, new Map());
  const visits = hits.get(store);
  const key = newKey();
  visits.set(key, hit);
  if (visits.size > 32) visits.delete(visits.keys().next().value);
  return key;
}

const sameFile = (hit, entry) => hit && hit.id === entry.id && hit.rev === entry.rev && hit.path === entry.path;

export function findInVisit(store, entry) {
  const hit = hits.get(store)?.get(history.state?.visit);
  return sameFile(hit, entry) ? hit : undefined;
}

// The split preview and the file it opened share only a position, never a DOM range.
function matchFor(store, hit, query) {
  if (!hit) return;
  const previous = hits.get(store)?.get(placeOf(history.state?.results)?.visit);
  return previous?.query === query && sameFile(previous, hit) ? previous : { ...hit, query, position: { current: 0 } };
}

function useResults(typed, rows, filter) {
  const grid = useRef();
  const requested = useRef();
  const back = useRef();
  const previous = useRef({ rows: [] });
  const [picked, setPicked] = useState(() => new Set());
  const wanted = rows.find((row) => picked.has(row.id)) ?? rows.find((row) => row.entry);
  const chosen = useMemo(() => new Set(wanted ? [wanted.id] : []), [wanted?.id]);

  useLayoutEffect(() => {
    requested.current = null;
    back.current = placeOf(history.state?.results)?.active;
    setPicked(new Set(back.current ? [back.current] : []));
  }, [typed]);

  // The search field normally hands the keys straight to the list. It may not exist yet.
  useLayoutEffect(() => {
    if (!typed || rows.length) return;
    const field = document.querySelector(".search input");
    if (!field) return;
    const wait = ({ key }) => { if (key === "Enter" || key === "ArrowDown") requested.current = field; };
    const cancel = () => { requested.current = null; };
    field.addEventListener("keydown", wait);
    field.addEventListener("blur", cancel);
    return () => {
      field.removeEventListener("keydown", wait);
      field.removeEventListener("blur", cancel);
    };
  }, [typed, Boolean(rows.length)]);

  // Names can arrive after the matching lines and push the chosen row out of view.
  useLayoutEffect(() => {
    const before = previous.current;
    previous.current = { rows, filter };
    if (!rows.length) return;
    const focus = document.activeElement;
    if (focus && requested.current === focus) grid.current.focus();
    else if (wanted && picked.has(wanted.id) && (before.filter !== filter || before.rows[rows.indexOf(wanted)]?.id !== wanted.id)) {
      const restore = back.current === wanted.id && (focus === document.body || focus?.matches("main") === true);
      grid.current.reveal(wanted.id, restore);
      back.current = null;
    }
    requested.current = null;
  }, [rows, filter]);
  const pick = (ids) => {
    rememberResult(ids.values().next().value);
    setPicked(ids);
  };
  return { grid, wanted, chosen, pick };
}

export function SearchView({ route }) {
  const store = useStore();
  const scope = route.path || undefined;
  const typed = (route.query.get("q") ?? "").trim();
  const [query, setQuery] = useState("");
  const inside = [...query].length > 1;
  const filters = [...typed].length > 1 ? FILTERS : FILTERS.filter(([id]) => id !== "contents");
  const filter = filters.find(([key]) => key === route.query.get("match"))?.[0] ?? "all";

  useEffect(() => {
    const timer = setTimeout(() => setQuery(typed), PAUSE);
    return () => clearTimeout(timer);
  }, [typed]);
  useEffect(() => { document.title = `Search ${scope || store.info.name} - Bonito Drive`; }, [store.info.name, scope]);

  const names = useAnswer(query, async (text, _, signal) => {
    const { entries, more } = await store.api.listAll({ folder: scope, recursive: true, glob: globForSearch(text), limit: NAMES }, { signal, max: NAMES });
    // A second version of a file comes after the file itself.
    const rank = (entry) => (entry.name.toLocaleLowerCase().startsWith(text.toLocaleLowerCase()) ? 0 : 2) + (entry.copy_of || isConflictCopy(entry.name) ? 1 : 0);
    return { entries: entries.sort((a, b) => rank(a) - rank(b)), more };
  });
  const text = useAnswer(inside ? query : "", (words, before, signal) => insideFiles(store.api, words, scope, before, signal));

  const elsewhere = useElsewhere(!scope && inside && (text.data || text.error) ? query : "", store.info.id);

  // While someone types, the old answer is gone and the new one is not asked for yet.
  const current = query === typed;
  const answers = current && inside ? text.data?.files ?? [] : [];
  const files = answers.filter((file) => file.lines.length);
  const named = current ? names.data?.entries ?? [] : [];
  const found = [...named, ...answers.filter((file) => !file.lines.length && !named.some((entry) => entry.id === file.entry.id)).map((file) => file.entry)];
  const done = current && (names.data || names.error) && (!inside || text.data || text.error);
  const again = html`<${Button} onClick=${() => [names, text].forEach((answer) => answer.error && answer.more())}>Try again<//>`;
  const skipped = current ? text.data?.skipped ?? 0 : 0;
  // Both requests can find the same file. Keep its place among the names
  // and add the matching line there, whichever response arrived first.
  const results = useMemo(() => {
    const content = new Map(files.map((file) => [file.id, file]));
    const byName = found.map((entry) => {
      const file = content.get(entry.id);
      content.delete(entry.id);
      return { ...file, id: entry.id, entry, name: entry.name };
    });
    const groups = byName.length && content.size;
    const result = [];
    if (byName.length && (groups || names.data?.more)) result.push({ id: "names", heading: names.data?.more ? `Names, the first ${NAMES}` : "Names" });
    result.push(...byName);
    if (groups) result.push({ id: "inside", heading: "Inside files" });
    return {
      all: [...result, ...content.values()],
      total: byName.length + content.size,
      names: byName,
      contents: files,
      folders: byName.filter((row) => row.entry.kind === "folder"),
    };
  }, [names.data, text.data, current]);
  const rows = results[filter];
  const count = (key) => key === "all" ? results.total : results[key].length;
  const apart = useMemo(() => placesApart(rows.filter((row) => row.entry).map((row) => row.entry)), [rows]);
  const { grid, wanted, chosen, pick } = useResults(typed, rows, filter);
  const hit = wanted?.hit;
  const match = useMemo(() => matchFor(store, hit, query), [store, hit?.id, hit?.rev, hit?.path, query]);

  // The other drives below take room from the list. What was chosen stays in view.
  useLayoutEffect(() => {
    if (elsewhere.length && wanted) grid.current?.reveal(wanted.id, false);
  }, [elsewhere.length]);

  const folder = (row) => (apart.get(row.entry.path) ?? folderOf(row.entry.path).split("/").at(-1)) || store.info.name;
  const columns = useMemo(() => [
    { id: "name", cell: (row) => {
      const line = filter !== "names" && row.lines?.[0];
      const name = html`<a class="name" tabindex="-1" draggable=${false} href=${urlFor("files", store.info.id, row.entry.path)} title=${visibleName(row.entry.path)}><${Marked} parts=${markName(row.name, query)} /></a>`;
      const under = line ? html`<${Marked} snippet parts=${excerpt(plainly(line.text, query, row.name), query)} />`
        : html`<${Name}>${(apart.get(row.entry.path) ?? folderOf(row.entry.path)) || store.info.name}<//>`;
      const title = line ? html`<span class="hit-title">${name}
        ${line.place && html`<span class="hit-place"><${Name}>${line.place}<//></span>`}
        <span class="hit-folder"><${Name}>${folder(row)}<//></span>
      </span>` : name;
      return html`<${EntryIcon} entry=${row.entry} /><${Lines} under=${under}>${title}<//>`;
    } },
  ], [query, apart, store.info.name, filter]);
  const remember = (row) => {
    const visit = rememberHit(store, row === wanted ? match : matchFor(store, row.hit, query));
    rememberResult(row.id, visit);
    return visit;
  };
  const open = (row, { path } = row.entry) => {
    const visit = remember(row);
    // Reach the entry that was chosen, even after a rename, swap or replacement.
    navigate(urlFor("files", store.info.id, path), { visit, editID: row.id });
  };
  const showInFolder = useShowInFolder(store, wanted?.id);
  const show = (row) => {
    remember(row);
    showInFolder(row.id);
  };
  const menu = ([row], at) => openMenu(at, [
    { label: "Open", icon: "open", keys: appleKeys() ? "↩" : "Enter", onSelect: () => open(row) },
    { label: "Show in folder", icon: "locate", onSelect: () => show(row) },
  ], { label: "Search result" });
  const searchURL = (path, key) => urlFor("search", store.info.id, path, { q: typed, match: key === "all" ? undefined : key });
  const widen = () => navigate(searchURL("", filter), { replace: true });
  const changeFilter = (next) => {
    if (filter === next) return;
    navigate(searchURL(scope, next), { replace: true });
    const selected = results[next].find((row) => row.id === wanted?.id) ?? results[next].find((row) => row.entry);
    if (selected) pick(new Set([selected.id]));
  };
  const edit = () => {
    const field = document.querySelector(".search input");
    field.focus();
    field.select();
  };
  const empty = typed && done && !results.all.length && !names.error && !text.error && (!inside || text.data.complete);
  const filteredOut = done && results.all.length > 0 && !rows.length;
  const noMatch = { names: "No matching names", contents: "No matches inside files", folders: "No matching folders" };
  const failed = done && !results.all.length && [...new Set([names.error, inside && text.error].filter(Boolean).map(cause))].join(" ");
  const partial = names.error || names.data?.more || (inside && (text.error || !text.data?.complete || text.data?.unread || text.data?.total > answers.length));

  const list = html`<section class="results" aria-label="Search results"
      onFocusIn=${(event) => { if (event.target.matches(".list")) pick(chosen); }}>
    <${Bar}><${Nav}>${!scope && html`<${Title}>Search<//>`}<//>
    ${scope && html`<h1 class="offscreen">Search in <${Name}>${scope}<//></h1>`}
    ${scope && html`<button type="button" class="search-folder" aria-label="Search entire drive" title=${`Searching in ${visibleName(scope)}. Search entire drive`}
      onClick=${widen}>
      <${Icon} name="folder" /><${Name}>${scope.split("/").at(-1)}<//><${Icon} name="close" /></button>`}
    ${wanted && html`<${Button} class="show-folder" tone="quiet" aria-label="Show in folder" title="Show in folder" onClick=${() => show(wanted)}>
      <${Icon} name="folder" /><span>Show in folder</span><//>`}
    <//>
    ${!typed && html`<${RecentlyOpened} scope=${scope}><${Empty} icon="search" title="Find a file">${scope
      ? html`Search names and text in <${Name}>${scope}<//> and its subfolders.`
      : "Search file names and text in this drive."}<//><//>`}
    ${typed && (results.all.length > 0 || filter !== "all") && html`<${ResultFilters} value=${filter} choices=${filters.map(([id, label]) => [id, label, done ? count(id) : null])}
      change=${changeFilter} focusResults=${() => rows.length && grid.current?.focus()} />`}
    <p class="offscreen" role="status">${!done ? "" : filter === "all"
      ? `${plural(found.length, "name")}, ${plural(files.length, "file")} with matching text` : plural(rows.length, "result")}</p>
    ${failed && html`<${Empty} role="alert" icon="search" title="The search did not finish" action=${again}>${failed}<//>`}
    ${!failed && current && names.error && html`<${Notice} tone="error" action=${again}>${cause(names.error)}<//>`}
    ${!failed && current && inside && text.error && text.error.message !== names.error?.message && html`<${Notice} tone="error" action=${again}>${cause(text.error)}<//>`}
    ${rows.length > 0 && html`<${List} key=${filter} label="Results" handle=${grid} rows=${rows} columns=${columns} picked=${chosen} onPick=${pick} single tall="always" nameOf=${(row) => row.name} onOpen=${open} onMenu=${menu} />`}
    ${filteredOut && html`<${Empty} icon="search" title=${partial ? "No matches in these results" : noMatch[filter]}
      action=${html`<${Button} onClick=${() => changeFilter("all")}>Show all results<//>`} />`}
    ${typed && !done && html`<${Loading} label=${current && names.data ? "Searching inside files" : "Searching"} />`}
    ${empty && html`<${Empty} icon="search" title=${`Nothing in ${visibleName(scope?.split("/").at(-1) ?? store.info.name)} matches “${visibleName(query)}”`}
        action=${html`${scope && html`<${Button} tone="primary" onClick=${widen}>Search all of <${Name}>${store.info.name}<//><//>`}
          <${Button} tone=${scope ? "quiet" : ""} onClick=${edit}>Edit search<//>`}>
      ${!inside && "Type at least two characters to search inside files."}
    <//>`}
    <div class="search-more">
      ${done && names.data?.more && filter !== "all" && html`<p class="results-note">Only the first ${NAMES} matching names are included.</p>`}
      ${done && current && inside && text.data?.cursor && html`<p class="results-note">Not everything was searched. <${Button} onClick=${text.more}>Search further<//></p>`}
      ${done && current && inside && text.data && !text.data.complete && !text.data.cursor && html`<p class="results-note">Not everything was searched. Type more to narrow it down.</p>`}
      ${done && answers.length > 0 && text.data.total > answers.length && html`<p class="results-note">These are the best ${answers.length} of ${text.data.more ? "more than " : ""}${text.data.total.toLocaleString()} files.</p>`}
      ${done && text.data?.unread > 0 && html`<p class="results-note">${text.data.unread === 1 ? "1 file could" : `${text.data.unread.toLocaleString()} files could`} not be read, so what is in ${text.data.unread === 1 ? "it" : "them"} is missing here.</p>`}
      ${skipped > 0 && html`<p class="results-note">${plural(skipped, "file")}, such as pictures, ${skipped === 1 ? "was" : "were"} searched by name only.</p>`}
      ${done && elsewhere.length > 0 && html`<div class="results-note elsewhere"><h2>In other drives</h2><ul class="short">
        ${elsewhere.map(({ id, name, total, more }) => html`<li key=${id}><${Link} href=${urlFor("search", id, "", { q: typed })}><${Icon} name="drive" /><${Name}>${name}<//><//>
          <span class="muted">${more ? `more than ${total.toLocaleString()} files` : plural(total, "file")}</span></li>`)}</ul></div>`}
    </div>
  </section>`;
  return html`<${Split} list=${list} hideDetail=${!rows.length} detail=${wanted && html`<${Found} key=${wanted.id} row=${wanted} find=${match} onOpen=${(entry) => open(wanted, entry)} />`} />`;
}

/** The file a result is in, at the place the words were found. */
function Found({ row, find, onOpen }) {
  const store = useStore();
  const { entry, error, moved } = useEntry(store, row.entry.path, row.id);
  if (error) return html`<${Bar} /><${Notice} tone="error">${error.message}<//>`;
  if (!entry) return html`<${Bar} />`;
  if (entry.kind === "folder") return html`<${Peek} entry=${entry} onOpen=${onOpen} moved=${moved} />`;
  return html`<${FileView} entry=${entry} find=${sameFile(find, entry) ? find : undefined} onOpen=${() => onOpen(entry)} />`;
}
