import { html, useEffect, useState } from "../lib/html.js";
import { request, serverNow } from "../lib/api.js";
import { visibleName, whenExact } from "../lib/format.js";
import { Bar } from "../lib/page.js";
import { Link, isPlainClick, navigate, urlFor } from "../lib/router.js";
import { useStore } from "../lib/store.js";
import { Actor, Button, Name, describeActor, toast } from "../lib/ui.js";
import { askToEnd } from "./access.js";
import { endsLater } from "./people.js";

/* Who is at work: agents right now, the files they just changed, and who last worked in a folder. */

const EVERY = 3000;
const WORKING = 5 * 60_000;
const MARKED = 15_000;
const ASKED = 200;

const DOING = { read: "reading", changed: "working on", deleted: "deleting" };
const DID = { read: "Read", changed: "Changed", deleted: "Deleted" };

/** @param {{files: {did: string, path: string}[]}} agent @returns {{words: string, file?: any}} what it did last */
export function doing({ files }) {
  const [file] = files;
  return file ? { words: DOING[file.did] ?? "using", file } : { words: "looking around" };
}

/** The same parts as a change summary, keeping the file identity beside its name. */
export function describeWork(row) {
  const { words, file } = doing(row);
  const action = words[0].toUpperCase() + words.slice(1);
  return file ? [`${action} `, { ...file, name: file.path.slice(file.path.lastIndexOf("/") + 1) }] : [action];
}

/**
 * The rows of "Working now", in an order that does not change while they exist.
 * @param {any[]} agents as the server answers them
 * @param {number} now
 * @returns {any[]} each with a key, and `twin` when another row has the same name
 */
export function rowsOf(agents, now, me) {
  const rows = agents.filter((agent) => now - Date.parse(agent.last) <= WORKING).map((agent) => {
    const { name, owner } = describeActor(agent.actor, me);
    const who = `${name}\n${owner}`;
    return { ...agent, who, key: [agent.token || `${who}\n${agent.started}`, agent.draft ?? ""].join("\n") };
  });
  rows.sort((a, b) => Date.parse(a.started) - Date.parse(b.started) || (a.key < b.key ? -1 : a.key > b.key ? 1 : 0));
  return rows.map((row) => ({ ...row, twin: rows.some((other) => other !== row && other.who === row.who) }));
}

const within = (path, folder) => path.startsWith(`${folder}/`);
const moved = (path, from, to) => (within(path, from) ? to + path.slice(from.length) : path);

function ancestors(path, into) {
  for (let at = path.lastIndexOf("/"); at > 0; at = path.lastIndexOf("/", at - 1)) into.add(path.slice(0, at));
}

/** Files an agent changed in the last 15 seconds. */
export function createMarks(now = serverNow) {
  const marks = new Map();
  return {
    apply(changes, me) {
      for (const { kind, entry, from, time, draft } of changes) {
        if (entry.kind === "folder") {
          for (const [id, mark] of marks) {
            if (kind === "delete" && within(mark.path, entry.path)) marks.delete(id);
            else if (kind === "move" && from) mark.path = moved(mark.path, from, entry.path);
          }
          continue;
        }
        const old = marks.get(entry.id);
        if (old) old.path = entry.path;
        const until = Date.parse(time) + MARKED;
        const { agent, name } = describeActor(entry.actor, me);
        if (kind === "delete") marks.delete(entry.id);
        // Accepting a draft is a person's doing, whoever wrote in it.
        else if (agent && !draft && until > now()) marks.set(entry.id, { name, path: entry.path, until });
      }
    },
    /** @returns {{files: Map<string, string>, folders: Map<string, string>, next: number}} names by file id and folder path; next is when one ends */
    look() {
      const files = new Map(), folders = new Map();
      let next = Infinity;
      for (const [id, { name, path, until }] of marks) {
        if (until <= now()) {
          marks.delete(id);
          continue;
        }
        next = Math.min(next, until);
        files.set(id, name);
        const above = new Set();
        ancestors(path, above);
        for (const folder of above) folders.set(folder, name);
      }
      return { files, folders, next };
    },
  };
}

/** Who last changed something in each folder that has been asked about. The change feed keeps it right. */
export function createFolders() {
  const known = new Map();
  const newer = (folder, touch) => {
    if (touch && !(folder.touch?.seq >= touch.seq)) folder.touch = touch;
  };
  return {
    /** @returns {string[]} the ids that still have to be asked about */
    want(entries) {
      const fresh = entries.filter((entry) => !known.has(entry.id));
      for (const { id, path } of fresh) known.set(id, { path, touch: null });
      return fresh.map((entry) => entry.id);
    },
    forget(ids) {
      for (const id of ids) known.delete(id);
    },
    answer(answers) {
      for (const [id, touch] of Object.entries(answers)) if (known.has(id)) newer(known.get(id), touch);
    },
    apply(changes) {
      for (const { kind, entry, from, seq, time } of changes) {
        const above = new Set();
        ancestors(entry.path, above);
        if (from) ancestors(from, above);
        for (const [id, folder] of known) {
          if (entry.kind === "folder") {
            if (id === entry.id) folder.path = entry.path;
            else if (kind === "move" && from) folder.path = moved(folder.path, from, entry.path);
          }
          if (above.has(folder.path)) newer(folder, { seq, time, actor: entry.actor });
        }
      }
    },
    get: (id) => known.get(id)?.touch,
  };
}

/** @returns {{time: string, actor: any}} what a row says about who changed it, and when */
export function lastChange(entry, touch) {
  return touch && touch.seq > entry.rev ? { time: touch.time, actor: touch.actor } : { time: entry.mod_time, actor: entry.actor };
}

const trackers = new WeakMap();

function trackerOf(store) {
  let tracker = trackers.get(store);
  if (tracker) return tracker;
  const marks = createMarks();
  const folders = createFolders();
  const listeners = new Set();
  let timer, unavailable = false;
  const publish = () => {
    clearTimeout(timer);
    tracker.marks = marks.look();
    if (tracker.marks.next < Infinity) timer = setTimeout(publish, Math.max(250, tracker.marks.next - serverNow()));
    tracker.turn++;
    listeners.forEach((listener) => listener(tracker.turn));
  };
  tracker = {
    marks: marks.look(),
    turn: 0,
    folders,
    listeners,
    /** Asks about the folders among these entries that are not known yet. */
    async ask(entries) {
      if (unavailable) return;
      const ids = folders.want(entries.filter((entry) => entry.kind === "folder"));
      for (let at = 0; at < ids.length; at += ASKED) {
        const some = ids.slice(at, at + ASKED);
        const query = new URLSearchParams(some.map((id) => ["folder", id]));
        try {
          folders.answer(await request("GET", `/v1/drives/${encodeURIComponent(store.info.id)}/latest?${query}`));
          publish();
        } catch (error) {
          // A server without this route keeps the list as it is.
          unavailable = error.status === 404 || error.status === 400;
          folders.forget(ids.slice(at));
          return;
        }
      }
    },
  };
  store.onChanges((changes) => {
    folders.apply(changes);
    marks.apply(changes, store.me);
    publish();
  });
  trackers.set(store, tracker);
  return tracker;
}

/** Marks and folder times of the drive, redrawing when they change. */
export function useTracker(store) {
  const tracker = trackerOf(store);
  const [, setTurn] = useState(tracker.turn);
  useEffect(() => {
    tracker.listeners.add(setTurn);
    setTurn(tracker.turn);
    return () => tracker.listeners.delete(setTurn);
  }, [tracker]);
  return tracker;
}

/** Asks the server every few seconds, one request at a time, while the tab shows. */
export function useLive(store) {
  const [live, setLive] = useState({ agents: [], at: 0 });
  useEffect(() => {
    const controller = new AbortController();
    let timer, busy = false;
    const poll = async () => {
      clearTimeout(timer);
      if (busy || controller.signal.aborted || document.visibilityState !== "visible") return;
      busy = true;
      let agents;
      try {
        ({ working: agents } = await request("GET", `/v1/drives/${encodeURIComponent(store.info.id)}/live`, { signal: controller.signal, retries: 0 }));
      } catch {
        // The next one will try again; rows that are too old drop out meanwhile.
      }
      busy = false;
      if (controller.signal.aborted) return;
      setLive((old) => ({ agents: agents ?? old.agents, at: serverNow() }));
      timer = setTimeout(poll, EVERY);
    };
    poll();
    document.addEventListener("visibilitychange", poll);
    return () => {
      controller.abort();
      clearTimeout(timer);
      document.removeEventListener("visibilitychange", poll);
    };
  }, [store]);
  return live;
}

/** Asks first, then ends what this agent may do here. @returns {Promise<boolean>} */
export async function stopAgent(row, me) {
  const name = visibleName(describeActor(row.actor, me).name);
  const sure = await askToEnd(row.token, { title: `Stop ${name}?`, text: `It can no longer read or change anything on this server. What it saved stays.${endsLater(me)}`, action: "Stop" });
  if (sure) toast(`${name} is stopped.`);
  return Boolean(sure);
}

export const clock = (time) => new Date(time).toLocaleTimeString("en-US", { hour: "numeric", minute: "2-digit" });

/** What an agent at work read and changed just now. */
export function WorkingDetail({ row, remember, onStop }) {
  const store = useStore();
  // Recent files span the agent's sessions. Only its latest request names a session.
  const session = !row.draft && row.actor.session;
  return html`<${Bar}><div class="bar-about"><h2 class="bar-title"><${Actor} actor=${row.actor} me=${store.me} full /></h2>
      <p>Working since <time datetime=${row.started} title=${whenExact(row.started)}>${clock(row.started)}</time></p></div>
      ${row.token && html`<${Button} aria-haspopup="dialog" aria-label=${`Stop ${visibleName(describeActor(row.actor, store.me).name)}`} onClick=${onStop}>Stop<//>`}<//>
    <div class="detail-body activity-detail">
      ${session && html`<div class="activity-session">
        <div class="path muted" title=${visibleName(session)}>Latest session <${Name}>${session}<//></div>
        <${Link} href=${urlFor("activity", store.info.id, "", { session })} onClick=${(event) => isPlainClick(event) && remember()}>View saves<//>
      </div>`}
      ${row.draft && html`<p class="said">In the draft <${Link} href=${urlFor("needs", store.info.id)}><${Name}>${row.draft}<//><//></p>`}
      ${session && row.files.length > 0 && html`<h3 class="said">Recent files</h3>`}
      <ul class="short did">${row.files.map((file) => html`<li key=${file.id}><span class="verb">${DID[file.did] ?? "Used"}</span><${WorkingFile} file=${file} draft=${row.draft} store=${store} remember=${remember} /></li>`)}</ul>
    </div>`;
}

function WorkingFile({ file, draft, store, remember }) {
  // There is no page for a file in a draft, and the drive may not have it.
  if (draft) return html`<span class="path"><${Name}>${file.path}<//></span>`;
  // A new tab needs the ID in the link. An ordinary click keeps it with the visit.
  const deleted = file.did === "deleted";
  const href = deleted ? urlFor("trash", store.info.id, "", { item: file.id }) : urlFor("files", store.info.id, file.path, { id: file.id });
  const open = (event) => {
    if (!isPlainClick(event)) return;
    remember();
    if (deleted) return;
    event.preventDefault();
    navigate(urlFor("files", store.info.id, file.path), { editID: file.id });
  };
  return html`<${Link} class="path" href=${href} onClick=${open}><${Name}>${file.path}<//><//>`;
}
