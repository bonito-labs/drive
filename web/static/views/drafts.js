import { html, useEffect, useLayoutEffect, useMemo, useRef, useState } from "../lib/html.js";
import { newKey, openDrive, request } from "../lib/api.js";
import { counts, diffLines, diffNotes, foldSame } from "../lib/diff.js";
import { plural, size, visibleName } from "../lib/format.js";
import { decodeText, kindOf } from "../lib/kinds.js";
import { follow } from "../lib/live.js";
import { useSharedNeeds } from "../lib/needs.js";
import { EntryIcon, LastChange } from "../lib/entry.js";
import { Bar } from "../lib/page.js";
import { navigate, urlFor } from "../lib/router.js";
import { useChanges, useNow, useStore } from "../lib/store.js";
import { Button, Empty, Icon, Loading, Name, Notice, cause, openDialog, toast, toastError, useOpening } from "../lib/ui.js";
import { LinkWarnings, Paste } from "./people.js";
import { folderOf } from "./activity.js";
import { compareDrafts } from "./comparison.js";
import { Diff, isProse } from "./file.js";

const ASK_EVERY = 5000;
const SETTLE = 500;
const PAGE = 100;
const OPEN_LINES = 200;
const OPEN_MOST = 20;
const TEXT_LIMIT = 512 << 10;
const IMAGE_LIMIT = 20_000_000;
const RETRIES = 4;
const IMAGE_TYPES = { png: "png", jpg: "jpeg", jpeg: "jpeg", gif: "gif", webp: "webp", avif: "avif", bmp: "bmp", ico: "x-icon" };

/* What is chosen. null is everything that can be accepted, so that 2,000 changes cost nothing. */

const acceptable = (changes) => changes.filter((change) => !change.conflict).map((change) => change.entry.id);

/** @param {object[]} changes @param {Set<string>|null} chosen @returns {Set<string>} */
export function chosenIds(changes, chosen) {
  return new Set(acceptable(changes).filter((id) => !chosen || chosen.has(id)));
}

/** @returns {Set<string>|null} */
export function toggleOne(changes, chosen, id) {
  const next = chosenIds(changes, chosen);
  if (!next.delete(id)) next.add(id);
  // Rechecking the last file is an explicit choice. Keep its checkbox and leave future files out.
  return changes.length > 1 && next.size === acceptable(changes).length ? null : next;
}

/** @returns {{count: number, total: number, every: boolean, some: boolean, label: string, button: string}} */
export function tally(changes, chosen) {
  const count = chosenIds(changes, chosen).size;
  const total = changes.length;
  const possible = acceptable(changes).length;
  const all = total === 1 ? "Accept change" : "Accept all";
  return {
    count, total,
    every: count > 0 && count === possible,
    some: count > 0 && count < possible,
    label: count === total ? plural(total, "change") : `${count.toLocaleString("en-US")} of ${total.toLocaleString("en-US")} chosen`,
    button: count === total && total ? all : `Accept ${count.toLocaleString("en-US")}`,
  };
}

function without(changes, chosen, ids) {
  const next = chosenIds(changes, chosen);
  for (const id of ids) next.delete(id);
  return next;
}

/** The request without its key. Without `only` the server takes everything. */
export function acceptBody(review, chosen) {
  const only = chosenIds(review.changed, chosen);
  const { seq, base, opening } = review;
  return { seq, base, ...(opening ? { opening } : {}), ...(only.size === review.changed.length ? {} : { only: [...only] }) };
}

// A second click after a lost answer must ask for the result of the same write.
function retryKey(pending, body) {
  const same = JSON.stringify(body);
  if (pending.current?.same !== same) pending.current = { same, key: newKey() };
  return pending.current.key;
}

const versionOf = ({ kind, entry, was, conflict, reason, files }) =>
  JSON.stringify([kind, entry.id, entry.path, entry.rev, was?.path, was?.rev, conflict?.rev, reason, files ?? 0]);

// Even Choose all applies only to the versions shown. Resolving a conflict chooses one exact result.
export function mergeChoice(chosen, before, after, resolved) {
  const expected = new Set();
  for (const one of before) {
    if (!one.conflict && (!chosen || chosen.has(one.entry.id))) expected.add(versionOf(one));
  }
  if (resolved) expected.add(versionOf(resolved));
  const picked = new Set();
  for (const one of after) {
    if (!one.conflict && expected.has(versionOf(one))) picked.add(one.entry.id);
  }
  return !chosen && picked.size === acceptable(after).length ? null : picked;
}

/** Equal when the same draft is still open and the page would look the same. */
export const signature = (review) => (review.opening ?? "") + "\n" + review.changed.map(versionOf).join("\n");

/** @returns {"New"|"Changed"|"Moved"|"Deleted"|"Put back"} */
export function wordOf({ kind, was }) {
  if (kind === "mkdir" || (kind === "put" && !was)) return "New";
  return { put: "Changed", move: "Moved", delete: "Deleted", restore: "Put back" }[kind] ?? "Changed";
}

/* The list of drafts. */

const asked = new WeakMap();
const memory = (store) => asked.get(store) ?? asked.set(store, { at: 0, choices: new Map() }).get(store);
const forget = (store) => { memory(store).at = 0; };

export function useDrafts(store) {
  const [state, setState] = useState(() => ({ drafts: memory(store).drafts }));
  const now = useRef();
  useEffect(() => {
    let timer = 0, asks = 0, controller;
    const ask = async () => {
      clearTimeout(timer);
      timer = 0;
      const turn = ++asks;
      controller?.abort();
      controller = new AbortController();
      const known = memory(store);
      known.at = Date.now();
      try {
        const { drafts } = await request("GET", `/v1/drives/${encodeURIComponent(store.info.id)}/drafts`, { signal: controller.signal });
        if (turn !== asks) return;
        setState({ drafts: known.drafts = drafts ?? [] });
      } catch (error) {
        if (turn === asks) setState((old) => ({ ...old, error }));
      }
    };
    const schedule = (delay) => {
      clearTimeout(timer);
      timer = setTimeout(ask, Math.max(0, memory(store).at + delay - Date.now()));
    };
    const soon = () => { if (!timer) schedule(ASK_EVERY); };
    const changed = () => schedule(SETTLE);
    now.current = ask;
    soon();
    addEventListener("focus", soon);
    const stop = store.onChanges(soon);
    // A review request changes no file. The parent drive signals it with the other waiting work.
    const waiting = store.onHolds(changed);
    let offline = store.state !== "live";
    const reconnect = store.onState((state) => {
      if (offline && state === "live") changed();
      offline = state !== "live";
    });
    const visible = () => { if (document.visibilityState === "visible") changed(); };
    document.addEventListener("visibilitychange", visible);
    return () => {
      asks = Infinity;
      controller?.abort();
      clearTimeout(timer);
      removeEventListener("focus", soon);
      document.removeEventListener("visibilitychange", visible);
      stop();
      waiting();
      reconnect();
    };
  }, [store, store.info.write]);
  return { ...state, reload: () => now.current?.() };
}

/** Those that wait for a person. */
export const waitingDrafts = (drafts) => drafts.filter((draft) => !draft.dropped && draft.changes > 0);

// Your agent can ask you, even though its work carries your user id.
export const myDraft = (draft, me) => draft.creator.kind === "device" && draft.creator.user === me.user.id;

/** Sends a drop or a reopen. A second send finds nothing to do, which the list can tell apart from a failure. */
export async function settle(store, draft, action, dropped) {
  try {
    await request("POST", `/v1/drives/${encodeURIComponent(draft)}/${action}`, { retries: RETRIES });
  } catch (error) {
    if (error.code !== "not_found") throw error;
    const { drafts } = await request("GET", `/v1/drives/${encodeURIComponent(store.info.id)}/drafts`);
    const found = drafts?.find((one) => one.id === draft);
    if (!found || Boolean(found.dropped) !== dropped) throw error;
  }
  forget(store);
}

/* The review of one draft. */

const encoded = (id) => `/v1/drives/${encodeURIComponent(id)}`;

/** The review as it is now. One who may write first brings in what the drive did. */
async function fetchReview(id, write, signal) {
  const review = await request("GET", `${encoded(id)}/review`, { signal });
  if (!write || !(review.behind > 0)) return { review };
  try {
    return { review: await request("POST", `${encoded(id)}/update`, { signal }) };
  } catch (error) {
    if (error.name === "AbortError") throw error;
    return { review, problem: error };
  }
}

function shareReview(drive, id, name) {
  const link = new URL(urlFor("needs", drive, `draft/${id}`), location.origin).href;
  const label = "Share review";
  return openDialog(({ close }) => html`
    <h2>${label}</h2>
    <p>Anyone who already has access to <strong><${Name}>${name}<//></strong> can open the latest draft. Your filters and selections stay private.</p>
    <${Paste} text=${link} label="Review link" focus />
    <${LinkWarnings} link=${link} />
    <div class="actions"><${Button} onClick=${() => close()}>Done<//></div>
  `, { label });
}

/** @param {{id: string, summary?: object, resting: boolean, reload: function, onDone: () => void}} props */
export function Review({ id, summary, resting, reload, onDone }) {
  const store = useStore();
  const alternatives = useSharedNeeds().drafts.filter((draft) => draft.id !== id);
  const now = useNow();
  const { write } = store.info;
  const draft = useMemo(() => openDrive(id), [id]);
  const [state, setState] = useState({});
  const [newer, setNewer] = useState(null);
  const [chosen, setChosen] = useState(null);
  const [left, setLeft] = useState([]);
  const [toggled, setToggled] = useState(() => new Map());
  const [sizes, setSizes] = useState(() => new Map());
  const [limit, setLimit] = useState(PAGE);
  const [filter, setFilter] = useState("");
  const [toolsOpen, setToolsOpen] = useState(false);
  const toolsButton = useRef();
  const search = useRef();
  useLayoutEffect(() => {
    if (toolsOpen) search.current?.focus();
  }, [toolsOpen]);
  const [reviewed, setReviewed] = useState(() => new Set());
  const list = useRef();
  const jump = useRef(null);
  useLayoutEffect(() => {
    if (jump.current === null) return;
    const row = list.current?.children[jump.current];
    jump.current = null;
    row?.querySelector(".change-toggle").focus({ preventScroll: true });
    row?.scrollIntoView({ block: "start" });
  });
  const [busy, setBusy] = useState("");
  const section = useRef();
  // An answer can disable or remove the control that gave it.
  const held = useRef(null);
  const hold = () => {
    const control = document.activeElement;
    held.current = section.current?.contains(control)
      ? { control, index: [...list.current?.children ?? []].indexOf(control.closest(".change")) } : null;
  };
  useLayoutEffect(() => {
    if (busy || !held.current) return;
    const { control, index } = held.current;
    held.current = null;
    if (document.activeElement !== control && !document.activeElement.matches("body, main")) return;
    const next = control.isConnected && !control.disabled ? control : list.current?.children[index]?.querySelector(".change-toggle") ?? section.current;
    next?.focus({ preventScroll: true });
  });
  const { review, problem, error, gone } = state;
  const latestReview = useRef({});
  latestReview.current.review = review;
  const working = useRef(null);
  const alive = useRef(true);
  const pending = useRef(null);
  const resolution = useRef(null);
  const timer = useRef(0);
  const asks = useRef(0);

  // Returning to this review in the same open drive can restore a partial selection.
  const choices = memory(store).choices;
  useLayoutEffect(() => {
    if (!review || !write) return;
    if (chosen === null) choices.delete(id);
    else choices.set(id, { shown: signature(review), chosen });
  }, [review, write, chosen, id, choices]);

  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
      clearTimeout(timer.current);
    };
  }, []);

  const show = ({ review: next, problem: trouble }, partial = state.partial) => {
    // A conflict resolution or a partial acceptance can also bring back a reopened draft.
    const last = latestReview.current;
    if ("opening" in last && last.opening !== next.opening) {
      setChosen(new Set());
      setReviewed(new Set());
      setLeft([]);
    } else if (partial) {
      // A later edit can reuse even the ID of the file just accepted.
      const same = next.opening === partial.opening && next.seq === partial.seq && next.base === partial.base && !next.behind;
      const remaining = same ? partial.left : [];
      setLeft(remaining);
      setChosen((old) => chosenIds(remaining, old));
    }
    asks.current++; // Ignore checks of the review this one replaces.
    latestReview.current = { review: next, opening: next.opening };
    setState({ review: next, problem: trouble });
    setNewer(null);
  };
  const failed = (failure) => alive.current && setState((old) => (failure.code === "not_found" ? { gone: true } : { ...old, error: failure }));
  const readLatest = (apply) => {
    const ask = ++asks.current;
    fetchReview(id, write).then((answer) => {
      if (alive.current && ask === asks.current) apply(answer);
    }, (failure) => ask === asks.current && failed(failure));
  };
  const load = () => {
    if (working.current) return;
    // Retrying a failed refresh still has a review to compare, even if the retry also fails.
    const { partial, retry = review } = state;
    setState({ partial, retry });
    readLatest((answer) => {
      if (answer.review.drive !== store.info.id) return navigate(urlFor("needs", answer.review.drive, `draft/${id}`), { replace: true });
      const previous = choices.get(id);
      if (!partial && retry) {
        setChosen((old) => mergeChoice(old, retry.changed, answer.review.changed));
      } else if (!partial && previous) {
        const same = previous.shown === signature(answer.review);
        setChosen(same ? previous.chosen : new Set());
      }
      show(answer);
    });
  };
  useEffect(load, [id]);

  // Something moved. The same page takes the new numbers quietly; another page is only offered.
  const check = async (offer = false) => {
    if (!alive.current || !latestReview.current.review) return;
    if (working.current) return poke(); // The action may still bring back an older review.
    const ask = ++asks.current;
    try {
      const answer = await fetchReview(id, write);
      if (working.current) await working.current;
      const shown = latestReview.current.review;
      if (!alive.current || !shown || ask !== asks.current) return;
      if (offer || signature(answer.review) !== signature(shown)) setNewer(answer);
      else show(answer);
    } catch (failure) {
      if (failure.code === "not_found" && !working.current && ask === asks.current) failed(failure);
    }
  };
  const latest = useRef();
  latest.current = check;
  const poke = () => {
    clearTimeout(timer.current);
    timer.current = setTimeout(() => latest.current(), SETTLE);
  };
  useChanges(store, (changes) => {
    // One who only reads cannot bring the drive in, so only a change to what is shown counts.
    if (!write) {
      const shown = new Set(latestReview.current.review?.changed.map((change) => change.entry.id));
      if (changes.some((change) => shown.has(change.entry.id))) setNewer((old) => old ?? { review: latestReview.current.review, reread: true });
      return;
    }
    poke();
  });
  // An unrequested draft can advance without changing anything on the parent drive.
  useEffect(() => {
    if (summary && review && (summary.seq < review.seq || (summary.round ?? 0) < (review.round ?? 0))) reload();
    // A new edit before the accept reply can keep this very review open in Needs you.
    if (state.finished && summary?.seq > review?.seq) poke();
  }, [summary?.seq, summary?.round, review?.seq, review?.round, state.finished]);
  const loaded = Boolean(review);
  const opening = useOpening(loaded);
  // An automatically opened review is briefly inert. Do not take focus back from someone who tabbed away.
  const automatic = useRef(resting);
  useLayoutEffect(() => {
    if (!loaded || resting) return;
    const focus = document.activeElement;
    if (focus?.matches("body, main") || (!automatic.current && focus?.matches("nav a[aria-current=page]"))) {
      section.current?.focus({ preventScroll: true });
    }
  }, [loaded, resting]);
  useEffect(() => {
    if (!loaded) return;
    return follow(draft, latestReview.current.review.seq, { onChanges: poke, onClosed: () => !working.current && failed({ code: "not_found" }) });
  }, [draft, loaded]);

  const bar = html`<${Bar} />`;
  if (gone) return html`${bar}<${Empty} title="This draft is not here">It was discarded, or it covers more than you may see.<//>`;
  if (!review) {
    if (error) return html`${bar}<${Empty} icon="text" title="This draft did not open" action=${html`<${Button} onClick=${load}>Try again<//>`}>${cause(error)}<//>`;
    return html`${bar}<${Loading} label="Opening the draft" />`;
  }

  const changes = review.changed;
  const query = filter.toLowerCase();
  const short = changes.length > 1 && changes.length <= PAGE;
  const tools = changes.length > PAGE || (short && toolsOpen) || Boolean(query);
  const matches = query ? changes.filter(({ entry, was }) =>
    entry.path.toLowerCase().includes(query) || was?.path.toLowerCase().includes(query)) : changes;
  const changeFilter = (value) => {
    setFilter(value);
    setLimit(PAGE);
    list.current?.parentElement.scrollTo(0, 0);
  };
  const next = (after = -1) => {
    for (let offset = 1; offset <= matches.length; offset++) {
      const index = (after + offset) % matches.length;
      const change = matches[index];
      if (index === after || reviewed.has(versionOf(change))) continue;
      jump.current = index;
      if (index >= limit) setLimit(Math.ceil((index + 1) / PAGE) * PAGE);
      setToggled((old) => new Map(old).set(change.entry.id, true));
      break;
    }
  };
  const picked = chosenIds(changes, chosen);
  const sum = tally(changes, chosen);
  const implicit = chosen === null && sum.total === 1 && sum.count === 1 && !query && !newer && !problem && !left.length && !changes[0].reason;
  const deleted = changes.filter(({ kind, entry }) => kind === "delete" && (!write || picked.has(entry.id)));
  const deletions = deleted.some(({ files }) => files)
    ? `deletes ${plural(deleted.reduce((n, { entry, files }) => n + (entry.kind === "folder" ? files ?? 0 : 1), 0), "file")}`
    : deleted.length > 0 && plural(deleted.length, "deletion");
  const reasons = new Map(left.map((change) => [change.entry.id, change.reason]));

  const openNew = (next) => {
    hold();
    if (!state.partial) {
      setChosen((old) => state.finished ? new Set() : mergeChoice(old, changes, next.review.changed));
      setLeft([]);
    }
    show(next);
  };
  const showNew = () => newer.reread ? readLatest(openNew) : openNew(newer);

  /** Reads the review after an action has changed it. Reads and offers from before the action are stale. */
  const reread = async (read, partial) => {
    asks.current++;
    setNewer(null);
    try {
      return await read();
    } catch (failure) {
      if (alive.current) {
        if (partial) {
          setLeft(partial.left);
          setChosen((old) => chosenIds(partial.left, old));
        }
        setState((old) => ({ ...old, problem: failure, partial }));
        poke();
      }
      throw failure;
    }
  };

  /** One action at a time, also for two clicks before the page has redrawn. */
  const act = async (name, work) => {
    if (working.current) return;
    hold();
    setBusy(name);
    let stale = false;
    working.current = work().catch((failure) => {
      if (failure.code === "stale") stale = true;
      else toastError(failure);
    });
    await working.current;
    working.current = null;
    if (!alive.current) return;
    setBusy("");
    if (stale) latest.current(true);
  };

  const leaveReview = (more = false) => {
    asks.current++;
    clearTimeout(timer.current);
    if (more) poke();
    onDone();
  };

  const ask = () => act("ask", async () => {
    const { seq, round } = review;
    await request("POST", `${encoded(id)}/ask`, { body: { seq, round }, retries: RETRIES });
    await reload();
  });

  const accept = () => act("accept", async () => {
    const body = acceptBody(review, chosen);
    const key = retryKey(pending, body);
    const done = await request("POST", `${encoded(id)}/accept`, { body: { key, ...body }, retries: RETRIES });
    pending.current = null;
    forget(store);
    if (done.accepted) {
      toast(`${plural(done.accepted, "change")} accepted.`, done.seq ? {
        action: "Undo",
        onAction: () => store.api.undo({ seqs: [done.seq] }).then((back) => {
          forget(store);
          toast(back.left?.length ? `Undone. ${plural(back.left.length, "file")} left as ${back.left.length === 1 ? "it is" : "they are"}.` : "Undone.");
        }, toastError),
      } : {});
    }
    if (!alive.current) return;
    if (!done.left.length) {
      const more = done.accepted !== review.changed.length;
      if (more) {
        // Accepted IDs can already refer to new edits by the time the answer arrives.
        setChosen((old) => without(changes, old, picked));
        // Accept can now be disabled. Keep keyboard focus on a remaining change.
        if (held.current) held.current.index = changes.findIndex(({ entry }) => !picked.has(entry.id));
      } else {
        choices.delete(id);
        setState((old) => ({ ...old, finished: true }));
      }
      return leaveReview(more);
    }
    const partial = { opening: review.opening, seq: review.seq, base: done.seq ?? review.base, left: done.left };
    const answer = await reread(() => fetchReview(id, write), partial);
    if (alive.current) show(answer, partial);
  });

  const drop = () => act("drop", async () => {
    await settle(store, id, "drop", true);
    toast("Discarded.", {
      action: "Undo",
      onAction: () => settle(store, id, "reopen", false).then(() => { onDone(); navigate(urlFor("needs", store.info.id, `draft/${id}`)); }, toastError),
    });
    if (alive.current) leaveReview();
  });

  const resolve = (change, side) => act(change.entry.id, async () => {
    const { entry, conflict } = change;
    const ops = [{ kind: "delete", id: conflict.id, path: conflict.path, base: conflict.rev }];
    if (side === "drive") {
      const manifest = await draft.manifest(conflict.id, conflict.rev);
      ops.unshift({
        kind: "put", id: entry.id, path: entry.path, base: entry.rev,
        content: { size: manifest.entry.size, blocks: manifest.blocks }, ...(manifest.entry.exec ? { exec: true } : {}),
      });
    }
    const copy = side === "drive" && otherCopy(change);
    const message = copy ? `Used the ${copy} of ${entry.name}` : `Used the ${side}'s ${entry.name}`;
    const key = retryKey(resolution, [review.opening, message, ops]);
    const done = await draft.commit(ops, { message, key });
    resolution.current = null;
    const answer = await reread(async () => ({ review: await request("POST", `${encoded(id)}/update`) }));
    forget(store);
    if (!alive.current) return;
    setLeft((old) => old.filter((one) => one.entry.id !== entry.id));
    const rev = side === "drive" ? done.results[0].entry.rev : entry.rev;
    const resolved = { kind: change.kind, entry: { ...entry, rev }, was: change.was };
    setChosen((old) => mergeChoice(old, changes, answer.review.changed, resolved));
    show(answer, null);
  });

  // The first ones open one after another until a screen or two is full.
  const first = new Set();
  for (let i = 0, lines = 0; i < Math.min(matches.length, OPEN_MOST) && lines < OPEN_LINES; i++) {
    first.add(matches[i].entry.id);
    const found = sizes.get(versionOf(matches[i]));
    if (!found) break;
    lines += found.lines;
  }
  const measured = (key, found) => setSizes((old) => new Map(old).set(key, found));

  const current = write && !newer && summary && summary.seq === review.seq && summary.round === review.round;
  const asked = current && summary.asked;
  const count = html`<span role="status">${write ? sum.label : plural(changes.length, "change")}</span>
    ${deletions && html`<span><span class="dot">· </span>${deletions}</span>`}`;
  const reopened = newer && newer.review.opening !== review.opening;
  const choice = write && html`
    <${Button} title="Discard the whole draft" busy=${busy === "drop"} disabled=${Boolean(busy || query)} onClick=${drop}>Discard<//>
    <${Button} tone="primary" busy=${busy === "accept"} disabled=${Boolean(busy || query || reopened) || !sum.count} onClick=${accept}>${sum.button}<//>`;

  return html`<section class="review" ref=${section} tabindex="-1" aria-label=${`Review of ${visibleName(review.name)}`}>
    <${Bar} class="review-bar"><div class="bar-about"><h2 class="bar-title"><${Name}>${review.name}<//></h2>
        <p role=${asked ? "status" : undefined}><${LastChange} actor=${asked?.by ?? review.creator} time=${asked?.time ?? review.worked}
          me=${store.me} now=${now} verb=${asked ? "asked for a review" : "wrote it"} /></p></div>
      ${changes.length > 0 && html`<${Button} tone="quiet" onClick=${() => shareReview(store.info.id, id, review.name)}>Share review<//>`}
      ${choice && html`<div class="review-actions">${choice}</div>`}<//>
    ${changes.length > 0 && html`<div class="review-tools">
      ${write && changes.length > 1 ? html`<label class="choose-all"><input type="checkbox" aria-label="Choose all" checked=${sum.every} indeterminate=${sum.some}
          disabled=${Boolean(query) || !acceptable(changes).length} onChange=${() => setChosen(sum.every ? new Set() : null)} />${count}</label>`
        : html`<div class="choose-all">${count}</div>`}
      ${alternatives.length > 0 && html`<${Button} tone="quiet" disabled=${Boolean(busy)}
        onClick=${() => compareDrafts(store, id, alternatives, Change, () => { if (alive.current) load(); })}>Compare drafts<//>`}
      ${current && !asked && myDraft(review, store.me) && html`<${Button} tone="quiet" busy=${busy === "ask"} disabled=${Boolean(busy || query)} onClick=${ask}
        title="Ask other editors and owners to review the whole draft">Ask for review${sum.count < sum.total && sum.total > 1 && ` of all ${sum.total}`}<//>`}
      ${query && write && html`<span class="muted review-hint">Clear the filter to accept or discard.</span>`}
      ${short && html`<button type="button" class="icon-button review-toggle" title="Review tools" aria-label="Review tools" ref=${toolsButton}
        aria-expanded=${tools} disabled=${Boolean(query)} onClick=${() => setToolsOpen(!toolsOpen)}><${Icon} name="more" /></button>`}
    </div>`}
    ${tools && html`<div class="review-tools">
      <input class="filter" ref=${search} type="search" placeholder="Filter by path" aria-label="Filter by path" value=${filter}
        onInput=${(event) => changeFilter(event.currentTarget.value)}
        onKeyDown=${(event) => {
          if (event.isComposing) return;
          if (event.key === "Enter") { event.preventDefault(); next(); }
          if (event.key === "Escape" && (query || short)) {
            event.preventDefault();
            event.stopPropagation();
            if (query) changeFilter("");
            else {
              setToolsOpen(false);
              toolsButton.current.focus();
            }
          }
        }} />
      ${query && html`<span role="status">${plural(matches.length, "match", "matches")}</span>
        <${Button} tone="quiet" onClick=${() => { changeFilter(""); search.current.focus(); }}>Clear filter<//>`}
      ${!query && html`<${Button} tone="quiet" disabled=${matches.every((change) => reviewed.has(versionOf(change)))} onClick=${() => next()}>Next unreviewed<//>`}
    </div>`}
    ${newer && html`<${Notice} tone="warn" action=${html`<${Button} onClick=${showNew}>Show the new one<//>`}>This draft changed.<//>`}
    <div class="detail-body">
    ${problem && html`<${Notice} tone="error" action=${html`<${Button} disabled=${Boolean(busy)} onClick=${load}>Try again<//>`}>${cause(problem)}<//>`}
    ${left.length > 0 && html`<${Notice} tone="warn">${left.length === 1 ? "1 change was" : `${left.length.toLocaleString("en-US")} changes were`} not accepted.
      <ul class="left">${left.slice(0, PAGE).map((change) => html`<li key=${change.entry.id}><b><${Name}>${change.entry.path}<//></b>: <${Name}>${change.reason}<//></li>`)}
      ${left.length > PAGE && html`<li>and ${plural(left.length - PAGE, "more", "more")}</li>`}</ul><//>`}
    ${!changes.length ? html`<${Empty} title="Nothing differs from the drive" />`
      : !matches.length ? html`<${Empty} title="No matching changes" />`
      : html`<div class=${`changes ${opening ? "opening" : ""}`} ref=${list}>${matches.slice(0, limit).map((change, index) => {
          const key = versionOf(change);
          const { entry } = change;
          return html`<${Change} key=${`${review.opening ?? ""}\n${key}`} change=${change} draft=${draft} found=${sizes.get(key)} reason=${change.reason ?? reasons.get(entry.id)}
            reviewed=${reviewed.has(key)} onReview=${tools && changes.length > 1 && (() => {
              const marked = new Set(reviewed);
              if (!marked.delete(key)) {
                marked.add(key);
                next(index);
              }
              setReviewed(marked);
            })}
            open=${toggled.get(entry.id) ?? (first.has(entry.id) || Boolean(change.conflict))} picked=${picked.has(entry.id)} write=${write} busy=${busy}
            onToggle=${(value) => setToggled((old) => new Map(old).set(entry.id, value))}
            onPick=${write && !implicit && (() => setChosen((old) => toggleOne(changes, old, entry.id)))}
            onSize=${(found) => measured(key, found)} onResolve=${(side) => resolve(change, side)} />`;
        })}</div>`}
    ${matches.length > limit && html`<div class="log-older"><${Button} onClick=${() => setLimit(limit + PAGE)}>Show more<//></div>`}
    </div>
  </section>`;
}

const imageType = (entry) => IMAGE_TYPES[entry.name.slice(entry.name.lastIndexOf(".") + 1).toLowerCase()];

/** How one change can be shown. */
function shapeOf({ entry, was, conflict, kind }) {
  if (entry.kind === "folder" || (kind === "move" && !conflict)) return "none";
  if (imageType(entry) && kindOf(entry) === "image") return Math.max(entry.size, was?.size ?? 0) <= IMAGE_LIMIT ? "image" : "other";
  return ["pdf", "audio", "video", "archive"].includes(kindOf(entry)) ? "other" : "text";
}

/** The conflict file is editable in the draft. Compare it to the drive at review, not to the draft's file. */
function otherCopy({ conflict, was }) {
  if (!conflict) return "";
  if (!was) return "saved copy";
  return conflict.cid !== was.cid || Boolean(conflict.exec) !== Boolean(was.exec) ? "edited copy" : "";
}

function runsNote({ kind, entry, was, conflict }, copy) {
  if (kind === "delete") return "";
  const before = Boolean(was?.exec);
  if (!conflict) {
    if (Boolean(entry.exec) === before) return "";
    return entry.exec ? "It can be run as a program." : "It can no longer be run as a program.";
  }
  if (Boolean(entry.exec) === before && Boolean(conflict.exec) === before) return "";
  const runnable = [];
  if (entry.exec) runnable.push("the draft's version");
  if (copy && conflict.exec) runnable.push(`the ${copy}`);
  if (before) runnable.push("the reviewed drive version");
  return `Only ${runnable.join(" and ")} can be run as a program.`;
}

function Change({ change, draft, found, reason, reviewed, onReview, open: isOpen, picked, write, busy, onToggle, onPick, onSize, onResolve }) {
  const store = useStore();
  const { entry, was, conflict } = change;
  const word = wordOf(change);
  const copy = otherCopy(change);
  const runs = runsNote(change, copy);
  const folder = folderOf(entry.path);
  return html`<section class=${`change ${write ? "" : "look"}`} aria-label=${`${word} ${visibleName(entry.path)}`}>
    <div class="change-head">
      ${onPick && html`<label class="choose-one"><input type="checkbox" aria-label=${`Choose ${visibleName(entry.path)}`} checked=${picked} disabled=${Boolean(conflict)} onChange=${onPick} /></label>`}
      <button type="button" class="change-toggle" aria-expanded=${isOpen} onClick=${() => onToggle(!isOpen)}>
        <${Icon} name=${isOpen ? "down" : "right"} />
        <span class="change-word">${word}</span>
        <${EntryIcon} entry=${entry} />
        <span class="change-name"><span class="change-file"><b><${Name}>${entry.name}<//></b>${entry.kind === "folder" && "/"}</span> ${folder && html`<span class="muted" title=${visibleName(folder)}><${Name}>${folder}<//></span>`}</span>
        <span class="change-counts">${change.files ? plural(change.files, "file") : found?.added !== undefined && html`<span class="plus">+${found.added}</span> <span class="minus">−${found.removed}</span>`}</span>
      </button>
    </div>
    ${isOpen && html`<div class="change-body">
      ${reason && html`<div class="change-reason" role="note"><p><${Name}>${reason}<//></p>
        ${conflict && write && html`<div class="change-choices">
          <${Button} disabled=${Boolean(busy)} onClick=${() => onResolve("draft")}>Use the draft's<//>
          <${Button} disabled=${Boolean(busy)} onClick=${() => onResolve("drive")}>${copy ? `Use ${copy}` : "Use the drive's"}<//>
        </div>`}</div>`}
      ${was && was.path !== entry.path && change.kind !== "delete" && html`<p class="change-note">Moved from <${Name}>${was.path}<//></p>`}
      ${runs && html`<p class="change-note">${runs}</p>`}
      <${Content} change=${change} draft=${draft} store=${store} onSize=${onSize} />
      ${onReview && found && html`<div class="change-note"><button type="button" class="link" aria-pressed=${reviewed} onClick=${onReview}>
        ${reviewed ? "Reviewed · Undo" : "Mark reviewed"}</button></div>`}
    </div>`}
  </section>`;
}

/** The two sides of a change: what goes and what comes. */
function sidesOf(change, draft, store) {
  const from = (api, entry) => entry && { api, entry };
  if (change.conflict) return [from(draft, change.conflict), from(draft, change.entry)];
  if (change.kind === "delete") return [from(store.api, change.was ?? change.entry), null];
  return [from(store.api, change.was), from(draft, change.entry)];
}

async function bytesOf(side, maxBytes, signal) {
  if (!side?.entry.size) return new Uint8Array();
  return (await side.api.readRevision(side.entry.id, side.entry.rev, { maxBytes, signal })).bytes;
}

function Content({ change, draft, store, onSize }) {
  const shape = shapeOf(change);
  const sides = sidesOf(change, draft, store);
  const [state, setState] = useState({});
  const [turn, setTurn] = useState(0);
  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    (async () => {
      if (shape === "none") return { lines: 1 };
      if (shape === "other") return { lines: 2 };
      if (shape === "image") {
        const blobs = await Promise.all(sides.map(async (side) => side && new Blob([await bytesOf(side, IMAGE_LIMIT, signal)], { type: `image/${imageType(side.entry)}` })));
        return { blobs, lines: 12 };
      }
      const texts = await Promise.all(sides.map(async (side) => decodeText((await bytesOf(side, TEXT_LIMIT, signal)).subarray(0, TEXT_LIMIT))));
      if (texts.includes(null)) return { binary: true, lines: 2 };
      const rows = diffLines(...texts);
      const cut = sides.some((side) => side?.entry.size > TEXT_LIMIT);
      return {
        rows, notes: !cut && sides[0] && sides[1] ? diffNotes(...texts) : [], cut,
        lines: foldSame(rows).length + 1, ...counts(rows),
      };
    })().then((data) => {
      if (signal.aborted) return;
      setState({ data });
      onSize({ lines: data.lines, ...(data.cut ? {} : { added: data.added, removed: data.removed }) });
    }, (error) => signal.aborted || setState({ error }));
    return () => controller.abort();
  }, [turn]);

  const { data, error } = state;
  if (error) return html`<${Notice} tone="error" action=${html`<${Button} onClick=${() => { setState({}); setTurn((n) => n + 1); }}>Try again<//>`}>${cause(error)}<//>`;
  if (!data) return html`<div class="change-wait"><${Loading} label="Opening" /></div>`;
  if (shape === "none") {
    if (change.kind === "move") return null;
    return html`<p class="change-note">${change.kind === "delete" ? change.files ? `The folder is deleted with ${plural(change.files, "file")} in it.` : "The folder is deleted." : "A folder."}</p>`;
  }
  const [before, after] = sides;
  const copy = otherCopy(change);
  const label = copy ? copy[0].toUpperCase() + copy.slice(1) : "The drive's";
  if (data.blobs) {
    return html`<div class="change-images">
      ${before && html`<${Picture} blob=${data.blobs[0]} label=${change.conflict ? label : "Before"} entry=${before.entry} />`}
      ${after && html`<${Picture} blob=${data.blobs[1]} label=${change.conflict ? "The draft's" : before ? "After" : "New"} entry=${after.entry} />`}
    </div>`;
  }
  if (!data.rows) {
    return html`<p class="change-note">${before && after ? `${change.conflict ? label : "Was"} ${size(before.entry.size)}, ${change.conflict ? "the draft's" : "now"} ${size(after.entry.size)}.`
      : `${after ? "A new file of" : "A file of"} ${size((after ?? before).entry.size)}.`} It is not text, so it is not shown here.</p>`;
  }
  return html`
    ${change.conflict && html`<p class="change-note"><b>−</b> ${copy || "the drive's"} <b class="change-gap">+</b> the draft's</p>`}
    ${data.notes.map((note) => html`<p class="change-note">${note}</p>`)}
    ${data.cut && html`<p class="change-note">Only the start of the file is compared.</p>`}
    ${!data.rows.length ? html`<p class="change-note">The file is empty.</p>`
      : data.added || data.removed ? html`<${Diff} rows=${data.rows} words=${isProse(change.entry)} />` : html`<p class="change-note">${data.cut ? "That part is the same. What is after it is not shown here." : "The text is the same."}</p>`}`;
}

/** An image from its bytes, since the address of a path may mean another version by now. */
function Picture({ blob, label, entry }) {
  const [url, setURL] = useState("");
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    const made = URL.createObjectURL(blob);
    setURL(made);
    return () => URL.revokeObjectURL(made);
  }, [blob]);
  return html`<figure>
    ${failed ? html`<p class="muted">This picture did not open.</p>` : url && html`<img src=${url} alt=${`${label}: ${visibleName(entry.name)}`} onError=${() => setFailed(true)} />`}
    <figcaption>${label}, ${size(entry.size)}</figcaption>
  </figure>`;
}
