import { html, useEffect, useMemo, useRef, useState } from "../lib/html.js";
import { diffLines } from "../lib/diff.js";
import { EntryIcon, Time } from "../lib/entry.js";
import { plural, visibleName, whenExact } from "../lib/format.js";
import { decodeText, isConflictCopy, kindOf } from "../lib/kinds.js";
import { Lines, List, placeOf, setPlace } from "../lib/list.js";
import { Bar, Modes, Nav, Split, Title } from "../lib/page.js";
import { placesApart } from "../lib/places-apart.js";
import { Link, isPlainClick, navigate, urlFor } from "../lib/router.js";
import { useChanges, useNow, useStore } from "../lib/store.js";
import { Actor, Button, Empty, Icon, Loading, Name, Notice, Select, cause, describeActor, openDialog, toast, toastError, useLoad, useOpening } from "../lib/ui.js";
import { Diff, isProse } from "./file.js";
import { WorkingDetail, clock, describeWork, rowsOf, stopAgent, useLive } from "./working.js";

const PAGE = 200;
const SESSION_PAGE = 1000;
const NEARBY = 30 * 60_000;
const SHOWN = 200;

/** @param {string} path @returns {string} the folder it is in, "" for the top */
export const folderOf = (path) => path.slice(0, Math.max(0, path.lastIndexOf("/")));
const nameOf = (path) => path.slice(path.lastIndexOf("/") + 1);

const nearby = (a, b) => Math.abs(Date.parse(a.oldest) - Date.parse(b.time)) <= NEARBY;

const sameWork = (a, b) => ["user", "label", "kind", "session"].every((key) => (a.actor[key] ?? "") === (b.actor[key] ?? ""))
  && a.undo === b.undo
  && a.draft === b.draft
  && (Boolean(a.actor.session) || nearby(a, b));

const workOf = ({ actor, undo, draft }) => JSON.stringify([actor.user, actor.label, actor.kind, actor.session, undo, draft]);

/** Two agents working at once take turns, and each keeps its own entry. */
const resumes = (group, commit, touched, adjacent) => (adjacent || nearby(group, commit)) && sameWork(group, commit)
  // What somebody else wrote in between must not look like part of this work.
  && commit.changes.every(({ entry }) => !group.ids.has(entry.id) || touched.get(entry.id) === group);

/** History is newest first, even within one commit. Put its operations back in order. */
function commitsOf(changes) {
  const commits = [];
  for (const change of changes) {
    const last = commits.at(-1);
    if (last?.seq === change.seq) last.changes.push(change);
    else commits.push({ seq: change.seq, changes: [change], actor: change.entry.actor, time: change.time, undo: Boolean(change.undo), draft: change.draft ?? "" });
  }
  for (const commit of commits) commit.changes.reverse();
  return commits;
}

function groupOf({ seq, seqs = [seq], changes, actor, time, undo, draft }) {
  // Keep each note at its last occurrence so the latest one titles the group.
  const messages = new Set();
  if (!undo) {
    for (const { message } of changes) {
      if (!message) continue;
      messages.delete(message);
      messages.add(message);
    }
  }
  return {
    key: seqs.at(-1), seqs, changes, actor, time, undo, draft,
    messages: [...messages],
  };
}

/**
 * Gathers commits that belong together into one entry.
 * @param {any[]} changes newest first, as history answers them
 * @returns {{key: number, seqs: number[], changes: any[], actor: any, time: string, undo: boolean, messages: string[]}[]}
 *   newest first, with the changes of each in the order they happened
 */
export function groupChanges(changes) {
  const groups = [], latest = new Map(), touched = new Map();
  let group;
  for (const commit of commitsOf(changes)) {
    const work = workOf(commit);
    const other = latest.get(work);
    if (other && resumes(other, commit, touched, group === other)) {
      group = other;
      group.seqs.push(commit.seq);
      group.changes.unshift(...commit.changes);
      group.oldest = commit.time;
    } else {
      group = { ...commit, seqs: [commit.seq], oldest: commit.time, ids: new Set() };
      groups.push(group);
      latest.set(work, group);
    }
    for (const { entry } of commit.changes) {
      group.ids.add(entry.id);
      touched.set(entry.id, group);
    }
  }
  return groups.map(groupOf);
}

const isNew = (change) => change.kind === "mkdir" || (change.kind === "put" && !change.prev_rev);

function verbOf({ first, last, kinds, from }) {
  if (last.kind === "delete") return "trash";
  if (isNew(first)) return "add";
  if (kinds.has("put")) return "change";
  if (kinds.has("restore")) return "restore";
  if (kinds.has("mkdir")) return "add";
  return folderOf(from) === folderOf(last.entry.path) ? "rename" : "move";
}

/**
 * What happened to each entry of a group, however many commits it took.
 * @param {any[]} changes in the order they happened
 * @returns {{id: string, verb: string, entry: any, from: string, rev?: number}[]}
 */
export function itemsOf(changes) {
  const seen = new Map();
  for (const change of changes) {
    const { id } = change.entry;
    const item = seen.get(id) ?? { first: change, kinds: new Set(), from: "" };
    item.last = change;
    item.kinds.add(change.kind);
    item.from ||= change.from ?? "";
    if ((change.kind === "put" || change.kind === "restore") && change.entry.kind === "file") item.rev = change.entry.rev;
    seen.set(id, item);
  }
  const items = [...seen].map(([id, item]) => ({ id, verb: verbOf(item), entry: item.last.entry, from: item.from, rev: item.rev }));
  // A folder made on the way to a file is not worth telling.
  const filled = new Set();
  for (const { entry } of items) {
    for (let at = folderOf(entry.path); at; at = folderOf(at)) filled.add(at);
  }
  return items.filter(({ verb, entry }) => !(verb === "add" && entry.kind === "folder" && filled.has(entry.path)));
}

function counted(items) {
  const kinds = new Set(items.map((item) => item.entry.kind));
  return plural(items.length, kinds.size > 1 ? "item" : kinds.has("folder") ? "folder" : "file");
}

/** Items renamed or moved along with other work, which the words for the work leave out. */
function movedAlong(items) {
  if (items.every(({ verb }) => verb === "rename" || verb === "move")) return [];
  return items.filter(({ verb, from, entry }) => from && from !== entry.path && verb !== "add");
}

const sameFolder = ({ from, entry }) => folderOf(from) === folderOf(entry.path);

/** "its rename" or "2 moves", for the end of a button. */
function alongText(moved, total) {
  if (!moved.length) return "";
  const word = moved.every(sameFolder) ? "rename" : "move";
  return total === 1 ? `its ${word}` : plural(moved.length, word);
}

const named = (text) => ({ name: text });

function andOthers(items) {
  const rest = items.slice(1);
  if (!rest.length) return [items[0].entry];
  return [items[0].entry, ` and ${counted(rest).replace(" ", " other ")}`];
}

const shared = (items, of) => (items.every((item) => of(item) === of(items[0])) ? of(items[0]) : null);

function sentence(verb, items) {
  const [one] = items;
  const single = items.length === 1;
  const what = single ? [one.entry] : [counted(items)];
  const folder = shared(items, (item) => folderOf(item.entry.path));
  if (verb === "add") {
    const copied = single && isConflictCopy(one.entry.name);
    if (copied) return ["Kept a second version of ", named(copied.original)];
    if (single && one.entry.kind === "folder") return ["Added the folder ", ...what];
    return ["Added ", ...what, ...(folder ? [" to ", named(nameOf(folder))] : [])];
  }
  if (verb === "rename") return single ? ["Renamed ", named(nameOf(one.from)), " to ", ...what] : ["Renamed ", ...what];
  if (verb === "move") {
    return ["Moved ", ...what, ...(folder === null ? [] : folder ? [" to ", named(nameOf(folder))] : [" to the top folder"])];
  }
  if (verb === "trash") return ["Moved ", ...what, " to the trash"];
  return [verb === "restore" ? "Restored " : "Changed ", ...andOthers(items)];
}

/**
 * A group in words. Names are kept apart so they can be shown safely.
 * @param {{changes: any[], undo: boolean}} group
 * @returns {(string|{name: string})[]}
 */
export function describeGroup({ changes, undo }) {
  const items = itemsOf(changes);
  if (undo) return ["Undid changes to ", ...andOthers(items)];
  const verbs = new Set(items.map((item) => item.verb));
  if (verbs.size === 1) return sentence(items[0].verb, items);
  const trashed = items.filter((item) => item.verb === "trash");
  const others = items.filter((item) => item.verb !== "trash");
  // Lead with something that did change, so the sentence holds for the name it gives.
  others.sort((a, b) => Number(b.verb === "change") - Number(a.verb === "change"));
  const rest = others.every((item) => item.verb === others[0].verb) ? sentence(others[0].verb, others) : ["Changed ", ...andOthers(others)];
  if (!trashed.length) return rest;
  const gone = sentence("trash", trashed);
  return [...rest, ", and moved ", ...gone.slice(1)];
}

/** @param {(string|{name: string})[]} parts */
export const textOf = (parts) => parts.map((part) => (typeof part === "string" ? part : visibleName(part.name))).join("");

/** Without the folder something was added to, which a row has no room for. */
const brief = (parts) => (parts[0] === "Added " && parts.at(-2) === " to " ? parts.slice(0, -2) : parts);

/** What was last said about the work. A row and its detail are named after it. */
const noteOf = (group) => group.messages.at(-1);

const Words = ({ parts }) => parts.map((part) => (typeof part === "string" ? part : html`<b><${Name}>${part.name}<//></b>`));

/** Only names appearing in the list count. A move can give one file several paths. */
function activityFolders(rows) {
  const files = rows.flatMap(({ parts = [] }) => parts.filter((part) => part.id));
  const first = new Map(), repeated = new Set();
  for (const { name, id } of files) {
    if (!first.has(name)) first.set(name, id);
    else if (first.get(name) !== id) repeated.add(name);
  }
  return placesApart(files.filter(({ name }) => repeated.has(name)));
}

const within = (path, prefix) => path === prefix || path.startsWith(`${prefix}/`);

/** The file at a path, or the last one that was there. Nothing for a folder. */
async function fileAt(api, path, signal, pinned) {
  const orMissing = (error) => { if (error.code !== "not_found") throw error; };
  if (pinned) {
    // Another file can take this name while the reader is in the full session.
    const current = await api.statID(pinned, signal).catch(orMissing);
    if (current && (current.id !== pinned || current.kind !== "file")) throw new Error("The server returned a different file.");
    return { id: pinned, path: current?.path ?? path };
  }
  let entry = await api.stat(path, signal).catch(orMissing);
  if (!entry) {
    const { changes } = await api.history({ path, limit: 1 }, signal);
    const last = changes.find((change) => change.entry.path === path || change.from === path)?.entry;
    entry = last?.kind === "file" ? await api.statID(last.id, signal).catch(orMissing) ?? last : undefined;
  }
  return entry?.kind === "file" ? { id: entry.id, path: entry.path } : undefined;
}

const reaches = ({ entry, from }, path, file) => (file ? entry.id === file.id : !path || within(entry.path, path) || Boolean(from && within(from, path)));

/** Where a file is after these changes, oldest first. Its own moves and those of its folders count. */
const follow = (file, changes) => file && changes.reduce((at, { entry, from }) => (
  entry.id === at.id ? { ...at, path: entry.path } : from && entry.kind === "folder" && within(at.path, from) ? { ...at, path: entry.path + at.path.slice(from.length) } : at), file);

/** Look up a session across the drive, even when opened from one file's activity. */
function useActivity(store, path, session) {
  const [state, setState] = useState({ changes: [], loading: true, more: false });
  const file = useRef();
  const [turn, setTurn] = useState(0);
  const pending = useRef([]);
  const busy = useRef(new AbortController());
  const includes = (change) => session ? change.entry.actor.session === session : reaches(change, path, file.current);

  const load = async (before) => {
    const { signal } = busy.current;
    setState((old) => ({ ...old, loading: true, error: undefined }));
    try {
      if (!before) {
        const found = path ? await fileAt(store.api, path, signal, history.state?.editID) : undefined;
        if (signal.aborted) return;
        file.current = found;
      }
      const scope = session ? { session } : file.current ? { id: file.current.id } : { path: path || undefined };
      // Show the latest saves quickly, then fill in the session in larger pages.
      const limit = session && before ? SESSION_PAGE : PAGE;
      const page = await store.api.history({ ...scope, before, limit }, signal);
      if (signal.aborted) return;
      if (session && page.more && (!Number.isSafeInteger(page.next) || page.next <= 0 || (before && page.next >= before))) {
        throw new Error("Couldn’t load the rest of this session.");
      }
      const found = session ? page.changes.filter(includes) : page.changes;
      const missed = pending.current?.filter(includes);
      if (pending.current) file.current = follow(file.current, [...pending.current].reverse());
      pending.current = null;
      setState((old) => {
        const changes = before ? [...old.changes, ...found] : found;
        const newest = changes[0]?.seq ?? 0;
        return { changes: [...(missed ?? []).filter((change) => change.seq > newest), ...changes], more: page.more, next: page.next, loading: false, file: file.current };
      });
    } catch (error) {
      if (!signal.aborted) setState((old) => ({ ...old, loading: false, error }));
    }
  };
  useEffect(() => {
    busy.current = new AbortController();
    pending.current = [];
    file.current = undefined;
    load();
    return () => busy.current.abort();
  }, [store, path, session, turn]);

  useChanges(store, (changes) => {
    if (pending.current) {
      const incoming = session ? changes.filter(includes) : [...changes];
      pending.current = [...incoming.reverse(), ...pending.current];
      return;
    }
    const mine = changes.filter(includes).reverse();
    const at = file.current;
    file.current = follow(at, changes);
    if (!mine.length && file.current?.path === at?.path) return;
    setState((old) => {
      const fresh = mine.filter((change) => !old.changes.length || change.seq > old.changes[0].seq);
      return { ...old, changes: [...fresh, ...old.changes], file: file.current };
    });
  });

  return {
    ...state,
    older: () => load(state.next),
    reload: () => (state.more ? load(state.next) : setTurn((n) => n + 1)),
  };
}

const actorKey = (actor, me) => (describeActor(actor, me).agent ? `${actor.user}/${actor.label ?? ""}` : actor.user);

const ALL_AGENTS = "agents";
const isBy = (actor, who, me) => (who === ALL_AGENTS ? describeActor(actor, me).agent : actorKey(actor, me) === who);

/** A file can have more names during a session than its summary shows. */
const matchingPath = ({ entry, from }, query) => [entry.path, from].find((name) => name?.toLowerCase().includes(query));

function matchingPaths(changes, query) {
  const found = new Map();
  for (const change of changes) {
    const path = matchingPath(change, query);
    if (path) found.set(change.entry.id, path);
  }
  return found;
}

/** Follow each entry by ID. A move and edit in one commit are one save, and
 * a new file at the same path starts its own history. Keep the whole commit
 * alongside it so the reader can see what else was saved at the same time. */
function sessionFiles(groups) {
  const files = new Map();
  for (const group of groups) {
    for (const change of group.selected ?? group.changes) {
      const { entry } = change;
      let file = files.get(entry.id);
      if (!file) {
        file = { id: `file/${entry.id}`, entry, saves: [] };
        files.set(entry.id, file);
      }
      if (file.saves.at(-1)?.group !== group) file.saves.push({ group, changes: [] });
      file.saves.at(-1).changes.push(change);
      if (file.saves.length === 1) file.entry = entry;
    }
  }
  return [...files.values()];
}

function filteredFiles(files, query) {
  if (!query) return files;
  const found = [];
  for (const file of files) {
    for (const save of file.saves) {
      const match = save.changes.map((change) => matchingPath(change, query)).find(Boolean);
      if (!match) continue;
      found.push({ ...file, match });
      break;
    }
  }
  return found;
}

const fileColumns = [
  { id: "name", label: "File or folder", cell: ({ entry, match, saves }) => {
    const [latest] = saves;
    const folder = folderOf(entry.path);
    const under = match && match !== entry.path ? html`Was <${Name}>${match}<//>`
      : html`${VERBS[itemsOf(latest.changes)[0].verb]}${folder && html` · <${Name}>${folder}<//>`} · Commit ${latest.group.key}`;
    return html`<${EntryIcon} entry=${entry} /><${Lines} under=${under}>
      <span class="name" title=${visibleName(entry.path)}><${Name}>${entry.name}<//></span><//>`;
  } },
  { id: "saves", label: "Saves", width: 76, end: true, cell: ({ saves }) => plural(saves.length, "save") },
];

function SessionSummary({ session, changes, groups, files, more, loading, error }) {
  const store = useStore();
  const count = files.filter(({ entry }) => entry.kind === "file").length;
  const people = useMemo(() => new Set(changes.map(({ entry }) => entry.actor.user)).size, [changes]);
  const counts = [plural(groups.length, "save"), count && plural(count, "file"), files.length > count && plural(files.length - count, "folder")];
  const progress = error ? "Incomplete" : more ? "Loading more…" : "";
  const summary = !groups.length && (loading || more || error) ? error ? "Incomplete" : "Loading saves…"
    : [...counts, progress].filter(Boolean).join(" · ");
  return html`<div class="activity-session">
    <div>
      <p class="path" title=${visibleName(session)}>Session <b><${Name}>${session}<//></b></p>
      <p class="muted" role="status">${summary}</p>
      ${people > 1 && html`<p>${plural(people, "person", "people")} used this session ID.</p>`}
    </div>
    <${Link} href=${urlFor("activity", store.info.id)}>All activity<//>
  </div>`;
}

const dayFormat = { weekday: "long", day: "numeric", month: "long" };
const thisYear = new Intl.DateTimeFormat(undefined, dayFormat);
const otherYear = new Intl.DateTimeFormat(undefined, { ...dayFormat, year: "numeric" });

/** @returns {string} "Today", "Yesterday", or the date */
export function dayOf(time, now) {
  const day = (value) => { const date = new Date(value); return Date.UTC(date.getFullYear(), date.getMonth(), date.getDate()) / 86_400_000; };
  const ago = day(now) - day(time);
  if (ago <= 0) return "Today";
  if (ago === 1) return "Yesterday";
  const then = new Date(time);
  return (then.getFullYear() === new Date(now).getFullYear() ? thisYear : otherYear).format(then);
}

const localClock = new Intl.DateTimeFormat(undefined, { timeStyle: "short" });

function activityTime({ row: live, time }, now) {
  if (live) return html`<${Time} at=${time} now=${now} />`;
  const exact = whenExact(time);
  return exact && html`<time datetime=${time} title=${exact} aria-label=${exact}>${localClock.format(new Date(time))}</time>`;
}

export function ActivityView({ route }) {
  const session = route.query.get("session");
  // Changing the session must drop the previous selection, filters and pending requests together.
  return session ? html`<${Activity} key=${session} session=${session} route=${route} />` : html`<${DriveActivity} route=${route} />`;
}

function DriveActivity({ route }) {
  const live = useLive(useStore());
  return html`<${Activity} route=${route} live=${live} />`;
}

function Activity({ route, session, live }) {
  const store = useStore();
  const now = useNow();
  const path = session ? "" : route.path;
  const byFile = Boolean(session) && route.query.get("view") === "files";
  const mode = byFile ? "files" : "saves";
  const fileID = session ? route.query.get("file") || undefined : undefined;
  const folder = session && !fileID ? route.query.get("folder") || undefined : undefined;
  const { changes, loading, error, more, next, file, older, reload } = useActivity(store, path, session);
  // Keep author IDs out of shared links, but remember the filter for this visit.
  const who = session ? "" : route.activityWho ?? "";
  const filter = route.query.get("filter") ?? "";
  const query = filter.toLowerCase();
  const filtered = Boolean(query || who || fileID || folder);
  const [livePick, setLivePick] = useState(() => placeOf(history.state?.activityWorking)?.active);
  const grid = useRef();
  const field = useRef();
  const [stopped, setStopped] = useState(() => new Set());
  const groups = useMemo(() => {
    // Session history omits intervening edits by others. Combining saves here
    // would put those edits in the session's diff.
    let entries = session ? commitsOf(changes).map(groupOf) : groupChanges(changes);
    if (fileID || folder) {
      const file = fileID && { id: fileID };
      // Filter which saves and file histories appear. A save always opens in full before Undo.
      entries = entries.map((group) => ({ ...group, selected: group.changes.filter((change) => reaches(change, folder, file)) }))
        .filter((group) => group.selected.length);
    }
    return entries.map((group) => ({ ...group, parts: describeGroup(group) }));
  }, [changes, session, fileID, folder]);
  const files = useMemo(() => session ? sessionFiles(groups) : [], [session, groups]);
  const about = file?.path ?? path;
  const earlier = useMemo(() => (file ? [...new Set(changes.flatMap(({ entry, from }) => [entry.path, from]))].filter((name) => name && name !== about) : []), [changes, file, about]);
  const people = useMemo(() => {
    if (session) return [];
    const found = new Map();
    for (const { actor } of groups) {
      const { name, agent, owner } = describeActor(actor, store.me);
      found.set(actorKey(actor, store.me), agent ? `${name} (for ${owner})` : name);
    }
    return [...found].sort((a, b) => a[1].localeCompare(b[1]));
  }, [groups, session]);
  const working = session || path || query ? [] : rowsOf(live.agents, live.at, store.me).filter((row) => !stopped.has(row.token) && (!who || isBy(row.actor, who, store.me)));
  const rows = useMemo(() => {
    if (byFile) return filteredFiles(files, query);
    const out = working.map((row) => ({ id: `working/${row.key}`, actor: row.actor, time: row.last, row, parts: describeWork(row) }));
    let day = "";
    for (const group of groups) {
      if (who && !isBy(group.actor, who, store.me)) continue;
      let matches = query || group.selected ? matchingPaths(group.selected ?? group.changes, query) : undefined;
      let matched;
      if (matches && !matches.size) {
        if (session || !group.actor.session?.toLowerCase().includes(query)) continue;
        matches = undefined;
        matched = group.actor.session;
      }
      const next = dayOf(group.time, now);
      if (next !== day) out.push({ id: `day/${next}`, heading: day = next });
      let parts = brief(group.parts);
      if (matches) {
        const [id, path] = matches.entries().next().value;
        if (!parts.some((part) => part.id === id && part.path === path)) {
          const name = nameOf(path);
          parts = [{ id, path, name: name.toLowerCase().includes(query) ? name : path }, " · ", ...parts];
        }
      }
      out.push({ id: `group/${group.key}`, seqs: group.seqs, actor: group.actor, time: group.time, group, parts, matches, matched });
    }
    return out;
  }, [groups, byFile, files, who, query, now, JSON.stringify(working)]);
  const folders = useMemo(() => byFile ? null : activityFolders(rows), [rows, byFile]);

  // Loading older changes can move the start of a group. Any commit in it still identifies it.
  const wanted = route.query.get("item");
  const seq = Number(/^group\/([1-9]\d*)$/.exec(wanted)?.[1]);
  const opened = byFile ? rows.find((row) => row.id === wanted)
    : seq ? rows.find((row) => row.seqs?.includes(seq))
    : rows.find((row) => row.row && row.id === (wanted || livePick));
  // A session's counts and file histories need every page, including any empty
  // ones on the way. Path filtering must not stop the scan.
  const seeking = more && (Boolean(session) || seq < changes.at(-1)?.seq);
  // Work that arrives meanwhile must not take the place of what is being read.
  const first = useRef({});
  const asked = JSON.stringify([path, query, who, byFile, fileID, folder]);
  const reading = opened || wanted || (livePick && !live?.at) ? undefined
    : (first.current.asked === asked && rows.find((row) => byFile ? row.id === first.current.id : row.seqs?.includes(first.current.seq)))
      || rows.find((row) => row.group || row.saves);
  first.current = { asked, seq: reading?.seqs?.[0], id: reading?.id };
  const shown = opened ?? reading;
  useEffect(() => {
    if (seeking && !loading && !error) older();
  }, [seeking, loading, error, next]);
  useEffect(() => {
    if (opened) grid.current?.reveal(opened.id, false);
  }, [opened?.id]);

  const address = (item, value = filter, view = mode) =>
    urlFor("activity", store.info.id, path, { session, view: view === "files" ? view : undefined, item, filter: value, file: fileID, folder });
  const typed = shown?.matched ? "" : filter;
  const scope = !session && (path || typed) && { file: file?.id, folder: file ? undefined : path, filter: typed };
  const editID = path ? file?.id ?? history.state?.editID : undefined;
  // A new change can arrive while away. Remember even the default preview for Back.
  const remember = () => {
    // A live key can contain a token ID. Keep it in memory, scoped to this visit.
    const activityWorking = shown?.row ? `working:${history.state.at}` : undefined;
    if (activityWorking) setPlace(activityWorking, { active: shown.id });
    history.replaceState({ ...history.state, activityWho: who, activityWorking, editID }, "", wanted || !shown || shown.row ? route.url : address(shown.id));
  };
  const pick = (id, value = filter, author = who) => {
    const workingID = id?.startsWith("working/") ? id : undefined;
    setLivePick(workingID);
    navigate(address(workingID ? undefined : id, value), { replace: true, editID, activityWho: author });
  };
  const clear = () => {
    pick(undefined, "", "");
    field.current.focus();
  };
  const chosen = useMemo(() => new Set(shown ? [shown.id] : []), [shown?.id]);

  // Carry the file being read across views.
  const switchView = (view) => {
    if (view === mode) return;
    let item;
    if (shown?.saves) {
      const save = shown.saves.find(({ changes }) => !query || changes.some((change) => matchingPath(change, query)));
      if (save) item = `group/${save.group.key}`;
    } else if (shown?.group) {
      const id = shown.matches?.keys().next().value ?? itemsOf(shown.group.changes)[0].id;
      item = `file/${id}`;
    }
    navigate(address(item, filter, view), { replace: true });
  };

  useEffect(() => {
    document.title = `${session ? `Session ${visibleName(session)}` : "Activity"} - ${store.info.name} - Bonito Drive`;
  }, [store.info.name, session]);

  const columns = useMemo(() => [
    { id: "name", label: "", cell: ({ row, group, actor, parts, matched }) => {
      const entry = parts.find((part) => folders.has(part.path));
      const folder = entry && html`<span class="event-where" title=${visibleName(entry.path)}>· <${Name}>${folders.get(entry.path) || `${store.info.name}/`}<//></span>`;
      const who = html`<${Actor} actor=${actor} me=${store.me} />`;
      if (row) {
        const under = html`<span class="event-what"><${Words} parts=${parts} /></span> ${folder}${row.twin && html`<span class="event-where">· since ${clock(row.started)}</span>`}`;
        return html`<i class="live" /><${Lines} under=${under}><span class="name">${who}</span><//>`;
      }
      const file = parts.find((part) => part.name);
      const icon = file ? html`<${EntryIcon} entry=${file} />` : html`<${Icon} name=${parts.length === 3 && parts[2] === " to the trash" ? "trash" : "other"} />`;
      const note = noteOf(group);
      const plain = parts[0] === "Changed ";
      const under = html`${session && html`<span class="event-commit">Commit ${group.key} ·</span> `}${who}${" "}
        ${note && html`<span class="event-what" title=${textOf(parts)}>· ${plain && html`<span class="offscreen">Changed </span>`}<${Words} parts=${plain ? parts.slice(1) : parts} /></span> `}${folder}${matched && html`<span class="event-where" title=${visibleName(matched)}>· Session <${Name}>${matched}<//></span>`}`;
      return html`${icon}<${Lines} under=${under}><span class="name" title=${note ? visibleName(note) : textOf(parts)}>${note ? html`<${Name}>${note}<//>` : html`<${Words} parts=${parts} />`}</span><//>`;
    } },
    { id: "time", label: "", width: 62, end: true, cell: (item) => activityTime(item, now) },
  ], [now, folders, session]);

  // Every loaded save was checked. Only one outside them can still have this ID.
  const elsewhere = !session && query && (more || path);
  const place = session ? `session:${store.info.id}:${JSON.stringify([session, byFile, fileID, folder])}` : `activity:${store.info.id}:${path}`;
  const nothing = !filtered && !rows.length && !more && !loading && !seeking && !error;
  const list = html`<${Bar} class="activity-bar"><${Nav}><${Title}>Activity<//><//>
      ${!nothing && html`<div class="activity-filters">
        <input ref=${field} type="search" class="filter" aria-label=${session ? "Filter by path" : "Filter by path or session"} title=${session ? "Filter by file or folder" : "Filter by file, folder or session ID"} placeholder=${session ? "Find file" : "File or session"} autocomplete="off" spellcheck=${false}
          value=${filter} onInput=${(event) => pick(undefined, event.currentTarget.value)}
          onKeyDown=${(event) => {
            if (event.isComposing) return;
            if (event.key === "Escape" && filter) { event.preventDefault(); pick(undefined, ""); }
            if (event.key === "ArrowDown" && rows.length) { event.preventDefault(); grid.current.focus(); }
          }} />
        ${session ? html`<${Modes} label="Browse session by" modes=${[["saves", "Saves"], ["files", "Files"]]} value=${mode} onChange=${switchView} />`
          : html`<${Select} aria-label="Show changes by" value=${who} onChange=${(event) => pick(undefined, filter, event.target.value)}>
          <option value="">Everyone</option>
          ${(who === ALL_AGENTS || groups.some(({ actor }) => describeActor(actor, store.me).agent)) && html`<option value=${ALL_AGENTS}>All agents</option>`}
          ${who && who !== ALL_AGENTS && !people.some(([key]) => key === who) && html`<option value=${who}>Selected author</option>`}
          ${people.map(([key, label]) => html`<option key=${key} value=${key}>${visibleName(label)}</option>`)}
        <//>`}
      </div>`}
    <//>
    ${session && html`<${SessionSummary} session=${session} changes=${changes} groups=${groups} files=${files} more=${more} loading=${loading} error=${error} />`}
    ${(fileID || folder) && html`<${Notice} action=${html`<${Link} href=${urlFor("activity", store.info.id, "", { session })} onClick=${(event) => isPlainClick(event) && remember()}>View full session<//>`}>
      Saves touching <b><${Name}>${folder || files[0]?.entry.path || fileID}<//></b>. Each save opens in full.<//>`}
    ${path && html`<${Notice} action=${html`<${Link} href=${urlFor("activity", store.info.id)}>Show everything<//>`}>Only <b><${Name}>${about}<//></b>${earlier.length > 0 && html`, earlier <${Name}>${earlier[0]}<//>${earlier.length > 1 && ` and ${plural(earlier.length - 1, "other name")}`}`}<//>`}
    ${error && html`<${Notice} tone="error" action=${html`<${Button} onClick=${reload}>Try again<//>`}>${cause(error)}<//>`}
    ${rows.length ? html`<${List} key=${place} label="Activity" rows=${rows} columns=${byFile ? fileColumns : columns} picked=${chosen} single steady sections=${!byFile} tall="always" openOnClick=${Boolean(query)} class="activity" handle=${grid} onPick=${([id]) => pick(id)}
        nameOf=${(item) => byFile ? item.entry.name : item.group ? noteOf(item.group) ?? textOf(item.parts) : ""} place=${place}
        onOpen=${(item) => pick(item.id)} onEnd=${() => more && !filtered && !seeking && !loading && !error && older()} />`
      : loading || (seeking && !error) ? html`<${Loading} label="Loading activity" />`
      : !error && html`<${Empty} icon=${filtered ? "search" : "activity"} title=${filtered ? (more ? "No matches in loaded changes" : "No matching changes") : session ? "No saves in this session" : "No activity yet"}
          action=${(query || who) && html`${elsewhere && html`<${Link} class="button" href=${urlFor("activity", store.info.id, "", { session: filter })} onClick=${(event) => isPlainClick(event) && remember()}>Open as session ID<//>`}
            <${Button} onClick=${clear}>Clear filters<//>`}>${nothing && !session && !path && "Changes to the files in this drive show up here."}<//>`}
    ${!session && filtered && more && !error && html`<div class="select-bar"><span class="muted" role="status">${plural(changes.length, "change")} loaded</span>
      <${Button} busy=${loading || seeking} onClick=${older}>Show older<//></div>`}`;
  const detail = shown?.row ? html`<${WorkingDetail} row=${shown.row} remember=${remember}
      onStop=${async () => (await stopAgent(shown.row, store.me)) && setStopped((old) => new Set(old).add(shown.row.token))} />`
    : shown?.saves ? html`<${SessionFile} key=${shown.id} file=${shown} remember=${remember} more=${more} />`
    : shown ? html`<${GroupDetail} key=${shown.group.changes[0].seq} group=${shown.group} matches=${shown.matches} scope=${scope} remember=${remember} inSession=${Boolean(session)} />`
    : !wanted || error ? html`<${Bar} />`
    : loading || seeking ? html`<${Bar} /><${Loading} label="Finding the change" />`
    : html`<${Bar} /><${Empty} icon="activity" title="This change is unavailable">Choose another change from the list.<//>`;
  return html`<${Split} list=${list} detail=${detail} hideDetail=${!wanted && !rows.length && !loading && !seeking} />`;
}

const VERBS = { add: "Added", change: "Changed", rename: "Renamed", move: "Moved", trash: "Deleted", restore: "Restored" };
const OPENED = 3;

/** A file is a way into its saves. Undo still belongs to a whole save, so
 * show all its other files before offering it. */
function SessionFile({ file, remember, more }) {
  const store = useStore();
  const now = useNow();
  const [limit, setLimit] = useState(SHOWN);
  const { entry, saves } = file;
  // Keep new saves from moving an open comparison or starting more reads.
  const [latest, setLatest] = useState(saves[0].group.key);
  const newer = saves.findIndex(({ group }) => group.key === latest);
  const opening = useOpening(latest);
  return html`<${Bar} class="activity-bar"><div class="bar-about">
      <h2 class="bar-title" title=${visibleName(entry.name)}><${Name}>${entry.name}<//></h2>
      <p>${plural(saves.length, "save")}${more && " loaded"} · <${Name}>${entry.path}<//></p></div><//>
    <div class=${`detail-body activity-detail ${opening ? "opening" : ""}`}>
      ${newer > 0 && html`<button type="button" class="link change-note" onClick=${() => setLatest(saves[0].group.key)}>Show ${plural(newer, "new save")}</button>`}
      ${saves.slice(newer, newer + limit).map(({ group, changes }, i) => {
        const [item] = itemsOf(changes);
        const href = urlFor("activity", store.info.id, "", { session: group.actor.session, item: `group/${group.key}` });
        // A gap in drive-wide commit numbers alone says nothing about this file.
        const before = changes[0].prev_rev;
        const between = before > saves[newer + i + 1]?.group.key && before < group.key;
        const leave = (event) => isPlainClick(event) && remember();
        return html`<div key=${group.key} class="session-save">
          <div class="activity-session">
            <div><${Actor} actor=${group.actor} me=${store.me} full /> · <${Time} at=${group.time} now=${now} />
              ${group.undo && " · Undo"}${group.draft && html` · From <${Name}>${group.draft}<//>`}
            </div>
            <${Link} href=${href} onClick=${leave}>View commit ${group.key}<//>
          </div>
          ${group.messages.map((message) => html`<p class="session-message"><${Name}>${message}<//></p>`)}
          <${Item} item=${item} changes=${changes} first=${i < OPENED} remember=${remember} inSession />
          ${between && html`<p class="session-between muted">Another change came between these saves. <${Link}
            href=${urlFor("activity", store.info.id, "", { item: `group/${before}` })} onClick=${leave}>See commit ${before} in Activity<//></p>`}
        </div>`;
      })}
      ${saves.length > newer + limit && html`<button type="button" class="link change-note" onClick=${() => setLimit(limit + SHOWN)}>Show earlier saves</button>`}
    </div>`;
}

/** One piece of work: what was said about it, each file with what changed in it, and the way to take it back. */
function GroupDetail({ group, matches, scope, remember, inSession }) {
  const store = useStore();
  const now = useNow();
  const [limit, setLimit] = useState(SHOWN);
  const { parts } = group;
  const { session } = group.actor;
  const { name } = describeActor(group.actor, store.me);
  const title = session ? `Undo what ${visibleName(name)} did` : name === "You" ? "Undo your change" : `Undo ${visibleName(name)}’s change`;
  const items = itemsOf(group.changes);
  if (matches) items.sort((a, b) => Number(matches.has(b.id)) - Number(matches.has(a.id)));
  const folder = shared(items, (item) => folderOf(item.entry.path));
  const verb = shared(items, (item) => item.verb);
  const opening = useOpening();
  const together = items.length > 1 && !group.draft && !group.undo && folder !== null && verb !== null && !items.some((item) => item.from);
  const where = folder && html`${verb === "add" ? " to " : " in "}<${Name}>${folder}<//>`;
  const moved = group.undo ? [] : movedAlong(items);
  const along = alongText(moved, items.length);
  // Keep only the latest comparison for each file in this entry.
  const seen = useRef(new Map()).current;
  const note = noteOf(group);
  const sessionLink = session && !inSession && html` · <${Link} class="link" title=${visibleName(session)} href=${urlFor("activity", store.info.id, "", { session })}
    onClick=${(event) => isPlainClick(event) && remember()}><span class="offscreen">View full session </span><${Name}>${session}<//><//>`;
  return html`<${Bar} class=${inSession ? "activity-bar session-bar" : "activity-bar"}><div class="bar-about"><h2 class="bar-title" title=${note ? visibleName(note) : together ? undefined : textOf(parts)}>${note ? html`<${Name}>${note}<//>` : together ? html`${VERBS[verb]} ${counted(items)}${where}` : html`<${Words} parts=${parts} />`}</h2>
      <p title=${together && folder ? visibleName(folder) : undefined}>${inSession && `Commit ${group.key} · `}<${Actor} actor=${group.actor} me=${store.me} full /> · <${Time} at=${group.time} now=${now} />${group.draft && html`, from the draft <${Name}>${group.draft}<//>`}
        ${note && together && html` · ${VERBS[verb]} ${counted(items)}${where}`}${sessionLink}</p></div>
      ${store.info.write && html`<${Button} aria-label=${`${title}: ${textOf(parts)}${along && `, with ${along}`}`}
        onClick=${() => showUndo(store, group, { about: moved.length > 0 && html`<${AlsoMoved} moved=${moved} />` })}>Undo ${counted(items)}${along && ` and ${along}`}…<//>`}<//>
    <div class=${`detail-body activity-detail ${opening ? "opening" : ""}`} key=${matches && items[0].id}>
      ${session && scope && html`<p class="session-message">
        <${Link} href=${urlFor("activity", store.info.id, "", { session, ...scope })} onClick=${(event) => isPlainClick(event) && remember()}>
          ${scope.file ? "View this file in the session" : scope.folder ? "View this folder in the session" : "View matching saves in the session"}<//>
      </p>`}
      ${group.messages.slice(0, -1).map((message) => html`<p class="said"><${Name}>${message}<//></p>`)}
      ${store.info.write && group.seqs.length > 1 && html`<${Saves} group=${group} seen=${seen} />`}
      ${items.slice(0, limit).map((item, i) => html`<${Item} key=${item.id} item=${item} changes=${group.changes} together=${together} first=${i < OPENED} remember=${remember} seen=${seen} inSession=${inSession} />`)}
      ${items.length > limit && html`<button type="button" class="link change-note" onClick=${() => setLimit(limit + SHOWN)}>Show more (${items.length - limit} left)</button>`}
    </div>`;
}

/** One entry can hold several saves, such as a rename and then an edit. Each can be taken back alone. */
function Saves({ group, seen }) {
  const store = useStore();
  const now = useNow();
  const [limit, setLimit] = useState(SHOWN);
  const saves = new Map();
  for (const change of group.changes) {
    if (!saves.has(change.seq)) saves.set(change.seq, []);
    saves.get(change.seq).push(change);
  }
  return html`<details class="change saves"><summary>Undo a single save</summary>
    ${saves.size > limit && html`<button type="button" class="link" onClick=${() => setLimit(limit + SHOWN)}>Show earlier saves</button>`}
    <ul>${[...saves].slice(-limit).map(([seq, changes]) => {
      const items = itemsOf(changes);
      const along = group.undo ? "" : alongText(movedAlong(items), items.length);
      const parts = [...describeGroup({ changes, undo: group.undo }), ...(along ? [`, with ${along}`] : [])];
      return html`<li key=${seq} class="link-row"><span><${Words} parts=${parts} /> <span class="muted">· Commit ${seq} · <${Time} at=${changes[0].time} now=${now} /></span></span>
        <button type="button" class="link" aria-label=${`Undo only: ${textOf(parts)}, commit ${seq}`} onClick=${() => showUndo(store, group, {
          seq, about: html`<${Saved} group=${group} changes=${changes} seen=${seen} store=${store} />`,
        })}>Undo…</button></li>`;
    })}
  </ul></details>`;
}

function AlsoMoved({ moved }) {
  const [one] = moved;
  const word = moved.every(sameFolder) ? "rename" : "move";
  if (moved.length > 1) return html`<p>This also covers ${plural(moved.length, word)}.</p>`;
  return html`<p>This also covers the ${word} from <b><${Name}>${one.from}<//></b> to <b><${Name}>${one.entry.path}<//></b>.</p>`;
}

/** A group's comparison can stand in for a save only if the other changes were moves. */
function Saved({ group, changes, seen, store }) {
  const first = changes[0];
  const items = itemsOf(changes);
  const texts = items.filter((item) => comparable(item) && item.rev).slice(0, OPENED);
  return html`<div class="saved">
    <h3>Commit ${first.seq} · <${Actor} actor=${group.actor} me=${store.me} full /> · <${Time} at=${first.time} now=${Date.now()} /></h3>
    <ul>${changes.slice(0, SHOWN).map((change) => html`<li><${Words} parts=${describeGroup({ changes: [change], undo: group.undo })} /></li>`)}</ul>
    ${texts.map(({ entry, id, rev }) => {
      const all = group.changes.filter((change) => change.entry.id === id);
      const loaded = seen.get(id);
      const reusable = loaded?.rev === rev && loaded.before === all[0].prev_rev
        && all.filter((change) => change.kind !== "move").length === 1;
      const start = changes.find((change) => change.entry.id === id);
      return html`<p class="muted">Original edit${items.length > 1 && html` to <${Name}>${entry.name}<//>`}</p>
        ${reusable ? html`<${Comparison} data=${loaded} words=${isProse(entry)} />`
          : html`<${ItemDiff} api=${store.api} start=${start} rev=${rev} words=${isProse(entry)} />`}`;
    })}
  </div>`;
}

const comparable = ({ entry, verb }) => entry.kind === "file" && verb !== "trash" && !["image", "pdf", "audio", "video", "archive"].includes(kindOf(entry));

function Item({ item, changes, together, first, remember, seen, inSession }) {
  const store = useStore();
  const { entry, verb, from, rev, id } = item;
  const start = changes.find((change) => change.entry.id === id);
  const moved = inSession && from && from !== entry.path;
  const can = comparable(item) && Boolean(rev);
  const [open, setOpen] = useState(first && can);
  return html`<section class="change" aria-label=${`${VERBS[verb]} ${visibleName(entry.path)}`}>
    <div class="change-head">
      ${can ? html`<button type="button" class="change-toggle" aria-expanded=${open} aria-label=${`What changed in ${visibleName(entry.name)}${inSession ? `, commit ${changes[0].seq}` : ""}`} onClick=${() => setOpen(!open)}><${Icon} name=${open ? "down" : "right"} /></button>` : html`<span class="change-toggle"></span>`}
      <${EntryIcon} entry=${entry} />
      <${FileLink} item=${item} store=${store} remember=${remember} />
      ${!together && html`<span class="muted path">${moved ? "" : verb === "rename" ? html`was <${Name}>${nameOf(from)}<//>` : verb === "move" ? html`was in <${Name}>${folderOf(from) || store.info.name}<//>`
        : html`<${Name}>${folderOf(entry.path)}<//>`}</span>
        <span class="change-word muted">${VERBS[verb]}</span>`}
    </div>
    ${moved && html`<p class="session-message muted"><${Name}>${from}<//> → <${Name}>${entry.path}<//></p>`}
    ${open && html`<div class="change-body"><${ItemDiff} api=${store.api} start=${start} rev=${rev} words=${isProse(entry)} seen=${seen} /></div>`}
  </section>`;
}

const LIMIT = 512 << 10;

// A restore can replace live content or bring a deleted file back. A deletion
// has a revision but no readable manifest. Follow its exact predecessor by ID.
async function beforeRestore(api, id, before, signal) {
  const { changes, more, next } = await api.history({ id, before: before + 1, limit: 2 }, signal);
  const previous = changes[0];
  if (previous?.entry.id !== id || previous.entry.rev !== before || previous.seq !== before) return;
  if (!previous.entry.deleted) return before;
  // A move and a deletion in the same commit can fill the entire first page.
  let last = changes.find((change) => change.seq < before);
  if (!last && more && next === before) {
    [last] = (await api.history({ id, before, limit: 1 }, signal)).changes;
  }
  if (last?.entry.id !== id || last.entry.deleted || last.seq !== last.entry.rev) return;
  if (last.seq === previous.prev_rev && last.seq < before) return last.seq;
}

function Comparison({ data, words }) {
  if (data.unavailable) return html`<p class="muted">The previous version is unavailable.</p>`;
  if (!data.rows) return html`<p class="muted">Open the file to see it.</p>`;
  if (data.restored && data.rows.every((row) => row.kind === "same")) {
    return html`<p class="muted">The text matches the version before deletion.</p>`;
  }
  return html`${data.restored && html`<p class="muted">Compared with the version before deletion.</p>`}
    <${Diff} rows=${data.rows} words=${words} />`;
}

function ItemDiff({ api, start, rev, words, seen }) {
  const { entry: { id }, prev_rev: before, kind } = start;
  const { data, error } = useLoad(async (signal) => {
    const from = kind === "restore" && before ? await beforeRestore(api, id, before, signal) : before;
    if (before && !from) return { unavailable: true };
    const read = async (at) => {
      if (!at) return "";
      const { bytes, truncated, entry } = await api.readRevision(id, at, { maxBytes: LIMIT, signal });
      if (entry && (entry.id !== id || entry.rev !== at)) throw new Error("The server returned a different version.");
      return truncated ? null : decodeText(bytes);
    };
    const [a, b] = await Promise.all([read(from), read(rev)]);
    if (a === null || b === null) return {};
    const result = { before, rev, rows: diffLines(a, b), restored: from !== before };
    if (!signal.aborted) seen?.set(id, result);
    return result;
  }, [id, kind, before, rev]);
  if (error) return html`<p class="field-error" role="alert">${error.message}</p>`;
  if (!data) return html`<${Loading} label="Comparing" />`;
  return html`<${Comparison} data=${data} words=${words} />`;
}

/** A link to the version a change made, wherever the file is by now. */
function FileLink({ item, store, remember }) {
  const { entry, verb, rev, id } = item;
  const trash = (rev) => urlFor("trash", store.info.id, "", { item: id, rev });
  const v = entry.kind === "file" ? rev : undefined;
  const go = async (event) => {
    if (!isPlainClick(event)) return;
    remember();
    if (verb === "trash") return;
    event.preventDefault();
    const link = event.currentTarget;
    const here = location.href;
    const active = () => link.isConnected && location.href === here && !document.querySelector('dialog[open], [role="menu"]');
    try {
      const current = await store.api.statID(id);
      if (!active()) return;
      if (current.id !== id) throw new Error("The server returned a different file.");
      if (current.deleted) navigate(trash(current.rev));
      else navigate(urlFor("files", store.info.id, current.path, { v }), { editID: id });
    } catch (error) {
      if (!active()) return;
      if (error.code === "not_found") navigate(trash());
      else toastError(error);
    }
  };
  // A copied version link or a new tab has no access to this visit's history state.
  const href = verb === "trash" ? trash(entry.rev) : urlFor("files", store.info.id, entry.path, { v, id: v ? id : undefined });
  return html`<${Link} href=${href} onClick=${go}><${Name}>${entry.name}<//><//>`;
}

const undoneText = (result) => (result.left.length ? `Undone. ${plural(result.left.length, "file")} left as ${result.left.length === 1 ? "it is" : "they are"}.` : "Undone.");

const toTrash = ({ action, text }) => action ? action === "deleted" : /goes to the trash/.test(text);

/** Shows what an undo would do, then does it. */
function showUndo(store, group, { seq, about }) {
  const { session } = group.actor;
  const change = { session, seqs: seq ? [seq] : [...group.seqs].reverse() };
  const entries = new Map(group.changes.map(({ entry }) => [entry.id, entry]));
  const { name } = describeActor(group.actor, store.me);
  const owner = name === "You" ? "your" : `${visibleName(name)}’s`;
  return openDialog(({ close }) => {
    useEffect(() => {
      const leave = () => close();
      addEventListener("popstate", leave);
      return () => removeEventListener("popstate", leave);
    }, [close]);
    const [whole, setWhole] = useState(false);
    const scope = useRef(change);
    const { data, error, loading, reload, setData } = useLoad(() => store.api.undo({ ...scope.current, dry_run: true, review: "" }), [whole]);
    // One change of an agent is often a small part of its session. Say how much all of it is before offering it.
    const all = useLoad(async () => (session && data && !whole ? store.api.undo({ session, dry_run: true, review: "" }) : undefined), [Boolean(data), whole]);
    const wider = !whole && Boolean(all.data?.done?.length) && all.data.seqs?.some((seq) => !change.seqs.includes(seq));
    const back = (all.data?.done ?? []).flatMap(({ path, text }) => {
      const from = /goes back here from (.+)\.$/.exec(text)?.[1];
      return from ? [{ from, entry: { path } }] : [];
    });
    const [busy, setBusy] = useState(false);
    const [failed, setFailed] = useState("");
    const nothing = data && (!data.done?.length);
    const incomplete = session && data && !nothing && !data.seqs?.length;
    const problem = incomplete ? "The preview is missing the session’s commit numbers." : error?.message;
    const refresh = Boolean(failed && data?.review);
    const ready = data && !nothing && !problem && !refresh;

    const retry = () => {
      setFailed("");
      setData(undefined);
      reload();
    };

    const run = async () => {
      setBusy(true);
      setFailed("");
      try {
        // Keep the original commits even when refreshing a changed preview.
        if (!scope.current.seqs) scope.current = { session, seqs: data.seqs };
        const result = await store.api.undo({ ...scope.current, review: data.review });
        const commits = result.commits ?? [];
        close(result);
        toast(!commits.length ? "Nothing was changed." : undoneText({ left: result.left ?? [] }), commits.length ? {
          action: "Undo",
          onAction: () => store.api.undo({ seqs: commits }).then((back) => toast(back.left?.length ? `Brought back. ${plural(back.left.length, "file")} could not be.` : "Brought back."), toastError),
        } : {});
      } catch (failure) {
        setFailed(failure.message);
        setBusy(false);
      }
    };

    const restore = (data?.done ?? []).filter((step) => !toTrash(step));
    const trash = (data?.done ?? []).filter(toTrash);
    const justTrash = ready && !restore.length && !data.left?.length;
    const kind = entries.get(trash[0]?.id)?.kind ?? "item";
    const title = whole ? `Undo ${owner} session?` : seq ? "Undo one save?" : `Undo ${owner} change?`;
    return html`<h2 class="undo-title">${title}</h2>
      ${!whole && about}
      ${justTrash && html`<p>Move ${trash.length === 1 ? `this ${kind}` : plural(trash.length, "item")} to Trash.</p>`}
      ${ready && (whole || data.scope) && html`<p>${whole ? `Undo ${plural(data.done.length, "item")} from this session. ` : ""}
        ${data.scope && html`<${Name}>${data.scope}<//>`}</p>`}
      ${problem && html`<p class="field-error" role="alert">${problem}</p>`}
      ${loading && !data && html`<${Loading} label="Preparing preview" />`}
      ${nothing && html`<p>${data.left?.length ? "Undo cannot do this safely. Nothing will change." : "There is nothing to undo."}</p>`}
      ${data && !refresh && html`<div class="undo-lists">
        <${Steps} entries=${entries} title="Will be put back" steps=${restore} />
        <${Steps} entries=${entries} title="Will go to the trash" heading=${justTrash ? "" : "Move to Trash"} steps=${trash} />
        <${Steps} entries=${entries} title="Will be left alone" heading="Unchanged" steps=${data.left ?? []} />
      </div>`}
      ${failed && html`<p class="field-error" role="alert">${failed}</p>`}
      <div class="actions">
        ${(wider || whole) && html`<button type="button" class="link aside" disabled=${busy} onClick=${() => {
          scope.current = whole ? change : { session };
          setFailed("");
          setData(undefined);
          setWhole(!whole);
        }}>${whole ? "Only this change" : `Review session (${all.data.done.length})${back.length ? ` and ${alongText(back, all.data.done.length)}` : ""}`}</button>`}
        <${Button} onClick=${() => close()}>${nothing || problem ? "Close" : "Cancel"}<//>
        ${(problem || refresh) && html`<${Button} busy=${loading} onClick=${retry}>${refresh ? "Refresh preview" : "Try again"}<//>`}
        ${ready && html`<${Button} tone="primary" busy=${busy} onClick=${run}>${whole ? `Undo ${plural(data.done.length, "item")}` : "Undo"}<//>`}
      </div>`;
  }, { label: `Undo ${owner} changes`, wide: true });
}

// Only the ordinary deletion repeats the summary. Keep shared-file warnings and older servers' explanations.
const showDetail = (step) => !toTrash(step) || step.shared_create || step.text !== "It was not there before, so it goes to the trash.";

function Steps({ entries, title, heading = title, steps }) {
  if (!steps.length) return null;
  return html`${heading && html`<h3>${heading}</h3>`}
    ${steps.slice(SHOWN * 5).some((step) => step.shared_create) && html`<p>Another save also requested at least one file omitted below. Undo moves it to the trash for everyone.</p>`}
    <ul class="undo-steps" tabindex="0" aria-label=${title}>
      ${steps.slice(0, SHOWN * 5).map((step) => html`<li>
        <${EntryIcon} entry=${entries.get(step.id) ?? { name: nameOf(step.path) }} />
        <div><b>${folderOf(step.path) && html`<span><${Name}>${folderOf(step.path)}<//>/</span>`}<${Name}>${nameOf(step.path)}<//></b>
          ${showDetail(step) && html`<span><${Name}>${step.text}<//></span>`}</div>
      </li>`)}
      ${steps.length > SHOWN * 5 && html`<li class="muted">and ${plural(steps.length - SHOWN * 5, "more", "more")}</li>`}
    </ul>`;
}
