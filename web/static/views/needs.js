import { html, useEffect, useMemo, useRef, useState } from "../lib/html.js";
import { manyDrives } from "../lib/account.js";
import { onSigningOut, openDrive, request } from "../lib/api.js";
import { plural, visibleName } from "../lib/format.js";
import { EntryIcon, LastChange, Time } from "../lib/entry.js";
import { readHeld } from "../lib/held.js";
import { useHolds } from "../lib/holds.js";
import { Lines, List } from "../lib/list.js";
import { useSharedNeeds } from "../lib/needs.js";
import { Bar, Nav, Split, Title, tell } from "../lib/page.js";
import { navigate, urlFor } from "../lib/router.js";
import { readSeparate, reminders, reviewed, separateIDs } from "../lib/separate.js";
import { useChanges, useNow, useStore } from "../lib/store.js";
import { Actor, Button, Empty, Icon, Loading, Name, Notice, cause, toast, toastError, useLoad } from "../lib/ui.js";
import { folderOf } from "./activity.js";
import { Diff, isProse } from "./file.js";
import { ConflictDetail, SeparateDetail, readCopies, useCopies } from "./conflicts.js";
import { Review, myDraft, settle as settleDraft, useDrafts, waitingDrafts } from "./drafts.js";
import { SteeringDetail, steeringTitle, useSteering } from "./steering.js";

/* Everything that waits for a person: large deletes, drafts to accept, and files with two versions. And files that agents follow, when others changed them. */

export function useNeeds(store, route) {
  const [local] = useState(() => reminders(store.me.user.id, store.info.id));
  const [pairs, setPairs] = useState(local.paths);
  const opened = route.view === "needs" && separateIDs(route.path) ? route.path : "";
  useEffect(() => {
    if (opened) setPairs(local.update(opened, true));
  }, [opened]);
  const dismiss = (path, files, seq) => {
    const answer = reviewed(store.info.id, path, files, seq);
    setPairs(local.update(path, false));
    tell({ reviewed: answer });
  };
  const { holds, answering, settle } = useHolds(store);
  const { drafts: all, reload, error: draftError } = useDrafts(store);
  const { copies, loading: checkingCopies, error: copyError, reload: retryCopies } = useCopies(store);
  const steering = useSteering(store);
  const drafts = useMemo(() => waitingDrafts(all ?? []), [all]);
  const dropped = useMemo(() => (all ?? []).filter((draft) => draft.dropped), [all]);
  const count = pairs.length + (store.info.write ? holds.length + drafts.length + copies.length : 0) + (steering.news.changes.length ? 1 : 0);
  return useMemo(() => ({ pairs, dismiss, holds, answering, drafts, draftError, dropped, copies, checkingCopies, copyError, retryCopies, steering, count, settle, reload, ready: Boolean(all) }),
    [pairs, holds, answering, drafts, draftError, dropped, copies, checkingCopies, copyError, steering.news, count, all]);
}

const ELSEWHERE = 60_000;

/**
 * How many things wait in each of the other drives, so that a quiet drive does not hide a busy one.
 * @returns {Map<string, number>} by the id of the drive
 */
export function useNeedsElsewhere(drives, here, user) {
  const [counts, setCounts] = useState(() => new Map());
  const [retry, setRetry] = useState(0);
  const copies = useRef(new Map()).current;
  const poll = drives.length > 1 && !manyDrives(drives);
  useEffect(() => {
    if (!poll) return;
    let busy = false;
    const controller = new AbortController();
    const { signal } = controller;
    const get = (path) => request("GET", path, { signal });
    const count = async ({ id, seq }) => {
      const base = `/v1/drives/${encodeURIComponent(id)}`;
      const [{ holds }, { drafts }] = await Promise.all([get(`${base}/holds`), get(`${base}/drafts`)]);
      if (copies.get(id)?.seq !== seq) copies.set(id, { seq, count: (await readCopies(openDrive(id), signal)).length });
      return (holds ?? []).length + waitingDrafts(drafts ?? []).length + copies.get(id).count;
    };
    const check = async () => {
      if (busy || signal.aborted || document.visibilityState !== "visible") return;
      busy = true;
      // One after the other: the page that was just opened comes first.
      const list = await get("/v1/drives").then((answer) => answer.drives, () => []);
      if (signal.aborted) return;
      for (const drive of list.filter(({ id }) => id !== here)) {
        const local = reminders(user, drive.id).paths.length;
        const waiting = drive.write ? await count(drive).then((n) => n + local, () => undefined) : local;
        if (signal.aborted) return;
        if (waiting !== undefined) setCounts((old) => (old.get(drive.id) === waiting ? old : new Map(old).set(drive.id, waiting)));
      }
      busy = false;
    };
    const first = setTimeout(check, 500);
    const timer = setInterval(check, ELSEWHERE);
    addEventListener("focus", check);
    const stop = onSigningOut((pending) => {
      if (pending) controller.abort();
      else setRetry((n) => n + 1);
    });
    return () => {
      stop();
      controller.abort();
      clearTimeout(first);
      clearInterval(timer);
      removeEventListener("focus", check);
    };
  }, [poll, here, user, retry]);
  return counts;
}

/** What opens by itself after an answer takes no clicks this long. The second half of a double click would answer it too. */
const REST = 600;

// Only the outcomes seen during this visit, separate from the waiting count.
function Decisions({ items, compact }) {
  const store = useStore();
  const list = html`<ol class="decisions" aria-label="Recent decisions">
    ${items.map(({ id, subject, actor, commits, outcome }) => html`<li key=${id}>
      <strong><${Name}>${subject}<//></strong>
      <p class="muted"><${Actor} actor=${actor} me=${store.me} full />${commits > 1 ? ` · ${plural(commits, "commit")}`
        : heldSession(actor) && html` · <${Name}>${heldSession(actor)}<//>`}</p>
      <p>${outcome}</p>
    </li>`)}
  </ol>`;
  if (compact) return html`<details class="past-decisions"><summary>Recent decisions</summary>${list}</details>`;
  return html`<${Bar}><h2 class="bar-title">Recent decisions</h2><//>${list}`;
}

export function NeedsView({ route }) {
  const store = useStore();
  const now = useNow();
  const needs = useSharedNeeds();
  const { holds, drafts, dropped, copies, steering, pairs } = needs;
  const page = useRef(false);
  useEffect(() => { page.current = true; return () => { page.current = false; }; }, []);
  const [decisions, setDecisions] = useState([]);
  const { data: saved, reload: refresh, loading: refreshing } = useLoad(async (signal) => new Map(await Promise.all(pairs.map(async (path) => {
    try {
      return [path, { files: await readSeparate(store.api, path, signal) }];
    } catch (error) {
      return [path, { error }];
    }
  }))), [pairs]);
  useChanges(store, (changes) => {
    if (pairs.some((path) => changes.some(({ entry }) => separateIDs(path).includes(entry.id) || entry.kind === "folder"))) refresh();
  });
  const rows = useMemo(() => {
    const requests = [], other = [];
    for (const draft of drafts) {
      const asked = store.info.write && !myDraft(draft, store.me) && draft.asked;
      (asked ? requests : other).push({ id: `draft/${draft.id}`, icon: "text", name: draft.name, note: plural(draft.changes, "change"),
        actor: asked?.by ?? draft.creator, time: asked?.time ?? draft.worked, draft });
    }
    const newest = (a, b) => Date.parse(b.time) - Date.parse(a.time);
    const waiting = [
      ...holds.map((hold) => ({ id: `hold/${hold.id}`, icon: hold.reason === "rule" ? "text" : "trash", name: titleOf(hold, ""), note: hold.message, actor: hold.actor, time: hold.created, hold,
        twin: holds.some((other) => other !== hold && other.message === hold.message) })),
      ...other,
      ...pairs.map((id) => {
        const pair = saved?.get(id);
        const [original, other] = pair?.files ?? [];
        const entry = other ?? original;
        return { id, pair, icon: "versions", name: [other?.path, original?.path].filter(Boolean).join(" and ") || "Two files",
          note: "saved separately", actor: entry?.actor, time: entry?.mod_time };
      }),
      ...copies.map((copy) => ({ id: `conflict/${copy.id}`, entry: copy, name: copy.name.replace(/ \(conflict .*\)(?=(\.[^.]*)?$)/, ""), note: "two versions", actor: copy.actor, time: copy.mod_time })),
      ...steering.news.changes.slice(0, 1).map(({ entry, time }) => ({ id: "steering", entry, name: steeringTitle(steering.news), note: "agents follow this", actor: entry.actor, time })),
    ];
    return [
      ...(requests.length ? [{ id: "requests", heading: "Review requested" }, ...requests.sort(newest)] : []),
      ...(requests.length && waiting.length ? [{ id: "other", heading: "Also waiting" }] : []),
      ...waiting.sort(newest),
      ...(dropped.length ? [{ id: "dropped", heading: "Discarded drafts" }] : []),
      ...dropped.map((draft) => ({ id: `draft/${draft.id}`, icon: "text", name: draft.name, actor: draft.creator, time: draft.dropped, dropped: draft })),
    ];
  }, [pairs, saved, holds, drafts, copies, dropped, steering.news, store.info.write]);
  // An address of an earlier version has only the id of a draft.
  const asked = route.path && route.path !== "steering" && !route.path.includes("/") ? `draft/${route.path}` : route.path;
  // The first one opens by itself, and stays when a newer one comes: a click must not land on what was not there before.
  const opened = useRef("");
  const waits = (row) => !row.id.startsWith("separate/") && !row.dropped && row.heading === undefined;
  const active = rows.find((row) => row.id === asked)
    ?? (asked ? undefined : rows.find((row) => row.id === opened.current && waits(row)) ?? rows.find(waits));
  const next = useRef("");
  if (!asked && active && opened.current && active.id !== opened.current) next.current = active.id;
  opened.current = active?.id ?? "";
  const [, wake] = useState(0);
  useEffect(() => {
    if (!next.current) return;
    const timer = setTimeout(() => { next.current = ""; wake((n) => n + 1); }, REST);
    return () => clearTimeout(timer);
  }, [active?.id]);
  const picked = useMemo(() => new Set(active ? [active.id] : []), [active?.id]);

  useEffect(() => { document.title = `Needs you - ${store.info.name} - Bonito Drive`; }, [store.info.name]);

  const go = (id) => navigate(urlFor("needs", store.info.id, id), { replace: true });
  const done = () => go("");
  const answered = (receipt) => {
    if (!page.current || !store.info.write) return;
    setDecisions((old) => [receipt, ...old.slice(0, 19)]);
    toast(html`<strong class="decision-subject" title=${visibleName(receipt.subject)}><${Name}>${receipt.subject}<//></strong>${receipt.outcome}`);
    // A slow reply belongs to the request that sent it. Leave another selection alone.
    if (!history.state?.settings && location.pathname === urlFor("needs", store.info.id, `hold/${receipt.id}`)) done();
  };
  const columns = useMemo(() => [
    { id: "name", label: "", cell: (row) => {
      const session = row.hold && heldSession(row.actor);
      const said = [
        row.actor && html`<${Actor} actor=${row.actor} me=${store.me} />`,
        row.note && html`<span title=${visibleName(row.note)}><${Name}>${row.note}<//></span>`,
        row.hold?.commits > 1 ? plural(row.hold.commits, "commit") : session && html`Session <${Name}>${session}<//>`,
      ].filter(Boolean);
      // Two requests can say the same. Then the session comes first, where it is never cut off.
      if (session && row.twin) said.unshift(said.pop());
      return html`${row.entry ? html`<${EntryIcon} entry=${row.entry} />` : html`<${Icon} name=${row.icon} />`}
        <${Lines} under=${html`<span>${said.map((part, i) => html`${i > 0 && " · "}${part}`)}</span>`}><span class="name" title=${visibleName(row.name)}><${Name}>${row.name}<//></span><//>`;
    } },
    { id: "time", label: "", width: 76, min: 320, end: true, cell: (row) => row.time && html`<${Time} at=${row.time} now=${now} short />` },
  ], [now]);

  const checking = needs.copyError
    ? html`<${Notice} tone="error" action=${html`<${Button} onClick=${needs.retryCopies}>Try again<//>`}>${cause(needs.copyError)}<//>`
    : needs.checkingCopies && html`<${Loading} label="Checking versions" />`;
  const empty = checking ? !asked && checking : needs.ready && html`<${Empty} icon="check" title="Nothing needs you">Requests to review, large deletes and second versions of a file show up here.<//>`;
  const recent = store.info.write && decisions.length > 0;
  const showRecent = recent && !active && !asked;
  const list = html`<${Bar}><${Nav}><${Title}>Needs you<//><//><//>
    ${!rows.length ? empty
      : html`<${List} label="Needs you" rows=${rows} columns=${columns} picked=${picked} single tall="always" class="activity waiting" nameOf=${(row) => row.name}
          onPick=${([id]) => id && go(id)} onOpen=${(row) => go(row.id)} />`}
    ${recent && !showRecent && html`<${Decisions} items=${decisions} compact />`}`;
  const [type, id] = (active?.id ?? asked).split("/");
  const resting = Boolean(active) && next.current === active.id;
  const detail = active?.dropped ? html`<${Dropped} key=${id} draft=${active.dropped} onDone=${() => { needs.reload(); go(`draft/${id}`); }} />`
    : type === "separate" && active ? html`<${SeparateDetail} key=${active.id} path=${active.id} pair=${active.pair}
        refresh=${refresh} refreshing=${refreshing} cancel=${done} dismiss=${(files, seq) => { needs.dismiss(active.id, files, seq); done(); }} />`
    : type === "separate" ? html`<${Bar} />${separateIDs(asked) ? html`<${Loading} />` : html`<${Empty} title="This link needs two different files" />`}`
    : type === "hold" && active ? html`<${HoldDetail} key=${id} hold=${active.hold} attempt=${needs.answering.get(id)} settle=${needs.settle} onDone=${answered} />`
    : type === "conflict" && active ? html`<${ConflictDetail} key=${id} copy=${active.entry} />`
    : type === "steering" && active ? html`<${SteeringDetail} steering=${steering} onDone=${done} />`
    : type === "draft" && id ? html`<${Review} key=${id} id=${id} resting=${resting} summary=${active?.draft} reload=${needs.reload} onDone=${() => { needs.reload(); done(); }} />`
    : type === "conflict" && checking ? html`<${Bar} />${checking}`
    : showRecent ? html`<${Decisions} items=${decisions} />`
    : html`<${Bar} />${asked && needs.ready && html`<${Empty} title="This is settled" />`}`;
  return html`<${Split} list=${list} detail=${html`<div class="needs-detail" inert=${resting}>${detail}</div>`}
    hideDetail=${needs.ready && !checking && !rows.length && !asked && !recent} />`;
}

/** What a rule stopped, without folders that are only on the way to another one. */
const changed = (hold) => hold.paths.filter((path) => !hold.paths.some((other) => other.startsWith(`${path}/`)));

function titleOf(hold, verb = "Change ") {
  if (hold.reason !== "rule") return hold.files ? `Delete ${plural(hold.files, "file")}` : "Review request";
  const [first] = changed(hold);
  const more = (hold.files || changed(hold).length) - 1;
  return `${verb}${first ? visibleName(first.split("/").at(-1)) : plural(hold.files, "file")}${first && more > 0 ? ` and ${more.toLocaleString("en-US")} more` : ""}`;
}

/** The folder all of them are in, so that it is said once. */
function commonFolder(paths) {
  let folder = folderOf(paths[0] ?? "");
  while (folder && !paths.every((path) => path.startsWith(`${folder}/`))) folder = folderOf(folder);
  return folder;
}

const DELETE_PAGE = 50;
const FOLDER_PREVIEW = 5;

/** Rank the largest folders without sorting the whole list. */
function largestFolders(counts, names) {
  const top = [];
  for (const path of names.keys()) {
    const files = counts.get(path);
    if (top.length === FOLDER_PREVIEW && files <= top.at(-1).files) continue;
    top.push({ path, files });
    top.sort((a, b) => b.files - a.files);
    if (top.length > FOLDER_PREVIEW) top.pop();
  }
  return { count: names.size, top };
}

/** A filter searches only listed paths. Without it, the server can count files beyond the path limit. */
function DeletePaths({ paths, total, folders, showFolderCounts }) {
  const [filter, setFilter] = useState("");
  const [start, setStart] = useState(0);
  const query = filter.toLowerCase();
  const limited = paths.length < total;
  const summary = limited && !query && folders;
  const counts = useMemo(() => {
    if (summary || !showFolderCounts) return;
    const folders = new Map();
    for (const path of paths) {
      const folder = folderOf(path);
      folders.set(folder, (folders.get(folder) ?? 0) + 1);
    }
    return folders;
  }, [paths, summary, showFolderCounts]);
  const matches = useMemo(() => query ? paths.filter((path) => path.toLowerCase().includes(query)) : paths, [paths, query]);
  const fileCount = (n) => plural(n, limited ? "listed file" : "file");
  const { count, top } = useMemo(() => {
    if (!showFolderCounts) return { count: 0, top: [] };
    return summary || largestFolders(counts, query ? new Set(matches.map(folderOf)) : counts);
  }, [showFolderCounts, summary, query, matches, counts]);
  const folderFiles = summary ? total : paths.length;
  const inFolder = (n) => summary ? plural(n, "file") : fileCount(n);
  const others = count - top.length;
  const rest = folderFiles - top.reduce((n, folder) => n + folder.files, 0);
  const end = Math.min(start + DELETE_PAGE, matches.length);
  const change = (value) => {
    setFilter(value);
    setStart(0);
  };
  const status = !matches.length ? "No matches in the listed paths."
    : query && matches.length <= DELETE_PAGE ? `${plural(matches.length, "match", "matches")}.`
    : `Showing ${(start + 1).toLocaleString("en-US")}–${end.toLocaleString("en-US")} of ${query ? plural(matches.length, "match", "matches") : fileCount(matches.length)}.`;

  return html`${limited && html`<${Notice} tone="warn">Only ${paths.length.toLocaleString("en-US")} of ${total.toLocaleString("en-US")} paths are available.<//>`}
    <div class="review-tools">
      <input class="filter" type="search" placeholder="Search file paths" aria-label="Search file paths" value=${filter}
        autocomplete="off" spellcheck=${false} onInput=${(event) => change(event.currentTarget.value)}
        onKeyDown=${(event) => {
          if (event.key !== "Escape" || !filter || event.isComposing) return;
          event.preventDefault();
          event.stopPropagation();
          change("");
        }} />
      ${query && matches.length <= DELETE_PAGE ? html`<${Button} tone="quiet" onClick=${() => change("")}>Clear filter<//>`
        : html`<div class="change-choices"><${Button} tone="quiet" disabled=${!start} onClick=${() => setStart(start - DELETE_PAGE)}>Previous<//>
          <${Button} tone="quiet" disabled=${end === matches.length} onClick=${() => setStart(end)}>Next<//></div>`}
    </div>
    ${count > 0 && html`<div class="said">
      ${!query && (limited || others > 0) && html`<p><strong>${inFolder(folderFiles)} in ${plural(count, "folder")}</strong></p>`}
      <ul aria-label="Folders">
        ${top.map(({ path, files }) => html`<li key=${path} class="change-choices">
          <${EntryIcon} entry=${{ kind: "folder" }} /><span><${Name}>${path || "Top folder"}<//> <span class="muted">· ${inFolder(files)}</span></span></li>`)}
        ${others > 0 && html`<li class="muted">${query ? `and ${plural(others, "more folder")}` : `${inFolder(rest)} in ${plural(others, "other folder")}`}</li>`}
      </ul>
    </div>`}
    <p class="said muted" role="status">${status}</p>
    <ul class="said" aria-label="What would be deleted">
      ${matches.slice(start, end).map((path, i) => html`<li class="link-row" key=${start + i}><span title=${visibleName(path)}><${Name}>${path}<//></span></li>`)}
    </ul>`;
}

const FOLDER_PAGE = 50;

/** A removed folder includes its subtree. A parent that stays can still lose a child. */
function DeletedFolders({ roots, more, files, complete, reused, restore }) {
  const [all, setAll] = useState(false);
  const counts = useMemo(() => {
    const counts = new Map(roots.map((root) => [root, 0]));
    if (!complete) return counts;
    for (const path of files) {
      for (let folder = folderOf(path); folder; folder = folderOf(folder)) {
        if (counts.has(folder)) counts.set(folder, counts.get(folder) + 1);
      }
    }
    return counts;
  }, [roots, files, complete]);
  const rest = all ? 0 : Math.max(0, roots.length - FOLDER_PAGE);
  return html`${more && html`<${Notice} tone="warn">More folders would go than the ${roots.length.toLocaleString("en-US")} listed here.<//>`}
    <p class="said">${reused ? "Each folder goes to the trash with everything in it. Each folder path is listed once. Different folders can share a path."
      : roots.length === 1 && !more ? "This folder goes to the trash with everything in it." : "These folders go to the trash with everything in them."}</p>
    ${restore}
    <ul class="said held-roots" aria-label="Going to the trash">
      ${roots.slice(0, roots.length - rest).map((path) => html`<li class="change-choices" key=${path}><${EntryIcon} entry=${{ kind: "folder" }} />
        <span title=${visibleName(path)}><${Name}>${path}<//>${complete && html` <span class="muted">· ${counts.get(path) ? plural(counts.get(path), "file") : "No files"}</span>`}</span></li>`)}
      ${rest > 0 && html`<li><button type="button" class="link" onClick=${() => setAll(true)}>Show ${plural(rest, "more folder")}</button></li>`}
    </ul>`;
}

function decisionLabels(hold, { skipped, byRule, extra, folders, large, kept }) {
  if (skipped) return ["Close request", byRule || !kept ? "Refuse" : "Keep the files"];
  if (byRule) return ["Allow", "Refuse"];
  if (extra) return ["Allow all", "Refuse all"];
  if (folders) return [`Delete ${folders}`, `Keep the ${folders}`];
  if (large) return [`Delete all ${hold.files.toLocaleString("en-US")}`, "Keep the files"];
  return [hold.files ? "Delete them" : "Allow", "Keep the files"];
}

function decisionMessage({ applied, stale, kept }, { approve, byRule, extra, empty, folders, closing }) {
  if (!approve) {
    if (byRule || extra || closing) return "Refused. Nothing was changed.";
    return folders ? "Nothing was changed." : "The files are kept.";
  }
  if (stale && !applied) return "Closed. Nothing was changed.";
  if (stale) return `Skipped ${plural(stale, "commit")} because the files changed.`;
  if (byRule) return kept ? `Allowed. Kept ${plural(kept, "file")} that changed.` : "Allowed.";
  if (extra && !empty) return "Deleted. The other changes were allowed.";
  if (folders) return folders === "folder" ? "Folder moved to the trash. No files were deleted." : "Folders moved to the trash. No files were deleted.";
  if (extra) return "Allowed. No files were deleted.";
  return empty ? "No files were deleted." : "Deleted. Restore from Trash if needed.";
}

const MAX_ORDERED_OPS = 50;
const HELD_CHANGED = "This changed while you were looking. Look at it again.";

// Session names come from the writer. Omit recognizable Bonito credentials.
function heldSession(actor) {
  const value = actor?.session;
  return typeof value === "string" && value.trim() && !/bon_|bcp_|bearer\s/i.test(value) ? value : "";
}

// The server lists distinct commits. Identical requests can share one answer
// even when only the first request's session is available.
function holdSources(hold, commits = []) {
  const count = Math.max(hold.commits ?? 0, commits.length);
  const first = hold.actor?.session ? hold.actor : commits[0]?.actor;
  const sessions = new Set([heldSession(first)]);
  for (let i = 1; i < commits.length; i++) sessions.add(heldSession(commits[i].actor));
  const partial = sessions.delete("") || count > commits.length;
  return { sessions: [...sessions], count, partial };
}

function HoldSessions({ sessions, count, partial }) {
  if (!sessions.length && count <= 1) return null;
  if (count <= 1) return html`<p class="said held-about">Session <${Name}>${sessions[0]}<//> (first request). Identical requests share one decision.</p>`;
  return html`<div class="said held-about"><p>One decision covers ${plural(count, "commit")}.</p>
    ${sessions.slice(0, 5).map((session) => html`<p>Session <${Name}>${session}<//></p>`)}
    ${sessions.length > 5 && html`<p class="muted">Showing 5 of ${plural(sessions.length, "session")}.</p>`}
    ${partial && sessions.length > 0 && html`<p class="muted">Some commits have no session shown.</p>`}</div>`;
}

/** A change may be allowed only once all of it is on the page. Refusing it is always possible. */
function HoldDetail({ hold: waiting, attempt, settle, onDone }) {
  const store = useStore();
  const now = useNow();
  const { busy, failure, turn = 0 } = attempt ?? {};
  const error = failure?.code === "stale" ? HELD_CHANGED : failure?.message;
  const byRule = waiting.reason === "rule";
  const { data, error: unread, loading, reload } = useLoad(async (signal) => {
    const { hold, commits, mark, would, goes = [], folders, deleted_folders: roots = [], deleted_folders_truncated: moreRoots } = await store.api.held(waiting.id, signal);
    if (hold?.id !== waiting.id) throw new Error("The server returned a preview for a different request.");
    const skipped = would?.applied === 0 && would.stale > 0;
    // A file deleted separately can have a path under the folder without going to the trash with it.
    const showFolderCounts = !roots.length || would?.files === 0 ||
      (commits.length === 1 && commits[0].ops.filter((op) => op.kind === "delete").length === 1);
    // Moving a parent can also put another folder at a deleted child path.
    const reused = roots.length > 0 && commits.some((c) => !c.stale && c.ops.some((op, i) => {
      if (op.kind !== "move" || c.outcomes?.[i] === "unchanged") return false;
      const to = op.to.normalize();
      return roots.some((path) => path === to || path.startsWith(to + "/"));
    }));
    const [commit] = commits;
    const incomplete = moreRoots || goes.length !== would?.files;
    const ordered = !byRule && reused && !incomplete && commits.length === 1 &&
      commit.ops.length <= MAX_ORDERED_OPS && commit.outcomes?.length === commit.ops.length;
    const review = await readHeld(store.api, skipped ? [] : commits, { deletes: byRule, ordered, roots, goes, incomplete, signal });
    return { hold, turn, mark, would, goes, folders, roots, moreRoots, showFolderCounts, skipped, reused, ordered,
      sources: holdSources(hold, commits), ...review };
  }, [waiting.id, turn]);
  const hold = data?.hold ?? waiting;
  const onlyNew = data?.changes.length > 0 && data.changes.every(({ word }) => word.startsWith("New"));
  const onlyDeletes = data?.changes.length > 0 && data.changes.every(({ word }) => word === "Deleted");
  const partlyKept = data?.changes.some(({ word }) => word === "Folder stays");
  // A single folder operation may delete many files. Large deletes already count them in the title.
  const deletions = byRule ? data?.would?.files ?? 0 : 0;
  const extra = !byRule && data?.changes.length > 0;
  const otherChanges = useRef();
  const summary = extra && data.reused && !data.ordered;
  const current = !loading && data?.turn === turn;
  const large = !byRule && hold.files > 0 && (waiting.files > 500 || hold.files > 500 || (data?.would && data.goes.length < hold.files));
  const empty = !byRule && data?.would && !hold.files;
  const kept = data?.would?.kept ?? 0;
  const allKept = empty && waiting.files === kept;
  // More commits can join the request while the earlier preview is still on screen.
  const requested = !byRule && !allKept && waiting.commits === hold.commits && waiting.files !== hold.files
    ? `The request covered ${plural(waiting.files, "file")}.` : "";
  const reason = !kept ? "" : large || empty || requested
    ? `${allKept && kept > 1 ? "All " : ""}${plural(kept, "file")} will be kept because ${kept === 1 ? "it changed or was" : "they changed or were"} added later.`
    : `Not deleted, as they changed or came there since: ${plural(kept, "file")}`;
  const explanation = [requested, reason].filter(Boolean).join(" ");
  const skipped = current && data.skipped;
  const hasFolders = current && data.would && data.roots.length > 0;
  const folders = empty && hasFolders ? (data.roots.length === 1 && !data.moreRoots && !data.reused ? "folder" : "folders") : "";
  const verb = skipped || partlyKept ? "Review " : onlyNew ? "Add " : onlyDeletes ? "Delete " : undefined;
  const title = folders && !extra ? (folders === "folder" ? "Delete the folder" : "Delete folders") : titleOf(hold, verb);
  const decide = async (approve) => {
    const result = await settle(waiting.id, approve, approve ? data.mark : undefined);
    if (!result) return;
    const outcome = decisionMessage(result, { approve, byRule, extra, empty, folders, closing: skipped && !kept });
    const paths = byRule ? changed(hold) : [];
    const subject = paths.length === 1 && hold.files <= 1 ? paths[0] : title;
    onDone({ id: waiting.id, subject, actor: hold.actor, commits: hold.commits, outcome });
  };
  const [all, setAll] = useState(false);
  const listed = (all && data?.goes) || hold.paths || [];
  const rest = hold.files - listed.length;
  const folder = !large && commonFolder(data?.goes.length ? data.goes : listed);
  const inside = hasFolders && data.roots.length === 1 && data.roots[0] === folder;
  const restore = !byRule && data?.would && !empty && html`<p class="said held-about">You can restore ${hold.files === 1 ? "this file" : "these files"} from Trash.</p>`;
  const [approve, refuse] = decisionLabels(hold, { skipped, byRule, extra, folders, large, kept });
  const choice = html`<${Button} disabled=${Boolean(busy)} busy=${busy === "no"} onClick=${() => decide(false)}>${refuse}<//>
    ${data?.whole !== false && !unread && html`<${Button} tone=${byRule && !deletions && !onlyDeletes ? "primary" : "danger"}
      disabled=${Boolean(busy) || !current || !data.mark || !data.would} busy=${busy === "yes"} onClick=${() => decide(true)}>${approve}<//>`}`;
  return html`<${Bar} class="review-bar held-request"><div class="bar-about"><h2 class="bar-title" title=${title}>${title}</h2>
      <p><${LastChange} actor=${hold.actor} time=${hold.created} me=${store.me} now=${now} verb="asked" />
        ${deletions > 0 && html` · <strong>${plural(deletions, data.reused ? "file deletion" : "deletion")}</strong>`}</p></div>
      <div class="review-actions">${choice}</div><//>
    ${busy && html`<div class="change-note muted" role="status">Sending decision…</div>`}
    ${error && html`<${Notice} tone="error">${error}<//>`}
    ${current && (large || empty || extra || explanation) && html`<div class="change-note">
      ${(large || empty) && html`<p>${empty ? "No files will be deleted." : `Your choice applies to all ${plural(hold.files, "file")}.`}</p>`}
      ${extra && html`<button type="button" class="link" onClick=${() => otherChanges.current.focus()}>${data.ordered ? "Review changes in order" : summary ? "Review other changes" : `Review ${plural(data.changes.length, "other change")}`}</button>`}
      ${explanation && html`<p class="muted">${explanation}</p>`}
    </div>`}
    <div class="detail-body held-preview">
      ${unread && html`<${Notice} tone="error" action=${html`<${Button} onClick=${reload}>Try again<//>`}>${cause(unread)}<//>`}
      ${data?.whole === false && html`<${Notice} tone="warn">Not all of this can be shown here, so it cannot be allowed here. Look at it and decide in a terminal: <code>bonito approve ${hold.id}</code><//>`}
      ${current && data.skipped && html`<${Notice} tone="warn">Approving this request would change nothing. The drive can no longer apply it.<//>`}
      ${!byRule && current && !data.skipped && data.would?.stale > 0 && html`<${Notice} tone="warn">The drive will skip ${plural(data.would.stale, "commit")} because the files changed.<//>`}
      ${hold.message && html`<p class="said request-message"><${Name}>${hold.message}<//></p>`}
      <${HoldSessions} ...${current ? data.sources : holdSources(hold)} />
      ${!hasFolders && restore}
      ${byRule && html`<p class="said held-about">${hold.rule ? html`Rule “<${Name}>${hold.rule.name || hold.rule.id}<//>”` : "A drive rule requires approval."}</p>`}
      ${hasFolders && html`<${DeletedFolders} restore=${restore} roots=${data.roots} reused=${data.reused} more=${data.moreRoots} files=${data.goes} complete=${data.showFolderCounts && data.goes.length === data.would?.files} />`}
      ${large && current && html`<${DeletePaths} paths=${data.goes} total=${hold.files} folders=${data.folders} showFolderCounts=${data.showFolderCounts} />`}
      ${byRule && current && (partlyKept || hasFolders) && deletions > 0 && html`<p class="said">These files will be deleted.${partlyKept ? " The folder stays." : ""}</p>
        <${DeletePaths} paths=${data.goes} total=${deletions} showFolderCounts=${data.showFolderCounts} />`}
      ${!byRule && !large && !empty && html`${folder && !inside && html`<p class="said muted">In <${Name}>${folder}<//></p>`}
      <ul class=${`short held-files ${inside ? "inside" : ""}`} aria-label="What would be deleted">
        ${listed.map((path, i) => html`<li key=${i}><${EntryIcon} entry=${{ kind: "file", name: path.split("/").at(-1) }} /><span class="path" title=${visibleName(path)}><${Name}>${folder ? path.slice(folder.length + 1) : path}<//></span></li>`)}
        ${rest > 0 && html`<li>${all || !data?.would ? html`<span class="muted">and ${plural(rest, "more", "more")}</span>` : html`<button type="button" class="link" onClick=${() => setAll(true)}>Show ${plural(rest, "more", "more")}</button>`}</li>`}
      </ul>`}
      ${extra && html`<h3 class="held-title" ref=${otherChanges} tabindex="-1">${data.ordered ? "Changes in order" : "It also makes these changes"}</h3>`}
      ${summary && html`<p class="said">Deletions can happen between these changes. A moved folder may itself go to the trash.</p>`}
      ${current ? data.changes.map((change, i) => html`<${HeldChange} key=${i} change=${change} />`) : !unread && html`<${Loading} label="Opening the change" />`}
    </div>`;
}

function HeldChange({ change }) {
  const { word, path, was, kind, runs, note, notes = [], rows, inside = [] } = change;
  if (kind === "deletion") return html`<section class="change" aria-label=${word}>
    <div class="change-head"><${Icon} name="trash" /><span>${word === "Deleted" ? "An item from the list above" : "The item itself stays unchanged"}</span>
      <span class="change-word muted">${word}</span></div></section>`;
  const name = path.split("/").at(-1);
  const folder = folderOf(path);
  return html`<section class="change" aria-label=${`${word} ${visibleName(path)}`}>
    <div class="change-head"><${EntryIcon} entry=${{ kind, name }} /><span><${Name}>${name}<//>
      ${folder && html`<span class="muted held-folder"><${Name}>${folder}<//></span>`}
      ${was && html`<span class="muted held-folder">was <${Name}>${was}<//></span>`}</span>
      <span class="change-word muted">${word}</span></div>
    ${(runs || note || notes.length > 0 || rows || inside.length > 0) && html`<div class="change-body">
      ${runs && html`<p class="change-note">It can be run as a program.</p>`}
      ${note && html`<p class="muted">${note}</p>`}
      ${notes.map((one) => html`<p class="muted">${one}</p>`)}
      ${inside.length > 0 && html`<ul class="short">${inside.map((one) => html`<li key=${one}><${EntryIcon} entry=${{ kind: "file", name: one.split("/").at(-1) }} /><span class="path"><${Name}>${one}<//></span></li>`)}</ul>`}
      ${rows?.length > 0 && html`<${Diff} rows=${rows} words=${isProse({ kind: "file", name })} />`}
    </div>`}
  </section>`;
}

function Dropped({ draft, onDone }) {
  const store = useStore();
  const now = useNow();
  const [busy, setBusy] = useState(false);
  const bringBack = async () => {
    setBusy(true);
    try {
      await settleDraft(store, draft.id, "reopen", false);
      toast("Brought back.");
      onDone();
    } catch (error) {
      toastError(error);
    }
    setBusy(false);
  };
  return html`<${Bar} class="review-bar"><div class="bar-about"><h2 class="bar-title"><${Name}>${draft.name}<//></h2>
      <p>Discarded <${Time} at=${draft.dropped} now=${now} /></p></div>
    ${store.info.write && html`<div class="review-actions"><${Button} busy=${busy} aria-label=${`Bring back ${visibleName(draft.name)}`} onClick=${bringBack}>Bring back<//></div>`}<//>`;
}
