import { createContext, html, useContext, useEffect, useLayoutEffect, useRef, useState } from "./html.js";
import { account, openDrive, serverNow } from "./api.js";
import { follow } from "./live.js";
import { applyChanges } from "./ops.js";
import { Uploader } from "./upload.js";
import { plural } from "./format.js";
import { Button, Name, openDialog, updateUndos } from "./ui.js";

const RECENT_DRIVES = 8;
const RECENT_FOLDERS = 20;

/** A temporary error loading drives can replace the page, but must not end a sign-in. */
export class DriveSession {
  constructor(update, onSwitch) {
    this.update = update;
    this.onSwitch = onSwitch;
    this.turn = 0;
  }

  async load({ background = false, notified = false } = {}) {
    const previous = this.uploads;
    if (background && !previous) return [];
    const turn = ++this.turn;
    // A focus check that overtakes a full reload must finish that reload too.
    this.reloading ||= !background;
    const verify = this.reloading || notified || previous.checking || previous.hasUploads;
    if (previous && verify) previous.checking = true;

    // Start both reads together, but never let a slow or failed listing delay sign-out.
    const listing = account.drives().then((drives) => ({ drives }), (error) => ({ error }));
    try {
      const me = verify ? await account.me() : null;
      if (turn !== this.turn) return [];
      if (verify && (!me?.user?.id || !me.token?.id)) throw new Error("Could not check who is signed in. Try again.");
      const owner = me && `${me.user.id}/${me.token.id}`;
      if (previous && verify && owner !== previous.owner) {
        previous.close();
        this.uploads = new AccountUploads(owner);
        this.reloading = true;
        this.onSwitch();
        this.update({ loading: true });
      }
      const { drives, error } = await listing;
      if (turn !== this.turn) return [];
      if (error) throw error;
      this.uploads ??= new AccountUploads(owner);
      this.uploads.resume(drives);
      this.update(this.reloading ? { me, drives } : (old) => ({ ...old, drives }));
      this.reloading = false;
      return drives;
    } catch (error) {
      if (turn !== this.turn) return [];
      if (error.code === "unauthorized") {
        this.close();
        this.update({ signedOut: true });
      } else if (this.reloading) this.update({ error });
      return [];
    }
  }

  close() {
    this.turn++;
    this.reloading = false;
    this.uploads?.close();
    this.uploads = null;
  }
}

/** What the server says is wrong with its cloud storage, or "". */
export function useNotice(me) {
  const [notice, setNotice] = useState(me.server?.notice ?? "");
  useEffect(() => {
    setNotice(me.server?.notice ?? "");
    if (!me.server?.shared) return;
    let ended = false;
    const check = async (look) => {
      if (document.visibilityState !== "visible") return;
      const now = await account.me(look).catch(() => null); // the drives say when the server is gone
      if (now && !ended) setNotice(now.server.notice ?? "");
    };
    const look = () => check(1);
    look();
    const timer = setInterval(check, 15_000);
    addEventListener("focus", look);
    return () => {
      ended = true;
      clearInterval(timer);
      removeEventListener("focus", look);
    };
  }, [me]);
  return notice;
}

/** Belongs to one sign-in. A drive's live view can close while its uploads continue. */
export class AccountUploads {
  constructor(owner) {
    this.owner = owner;
    this.waiters = new Set();
    this.drives = new Map();
    this.active = null;
  }

  get hasUploads() {
    return [...this.drives.values()].some((uploader) => uploader.batches.length > 0);
  }

  resume(drives) {
    const present = new Set(drives.map((drive) => drive.id));
    for (const [id, uploader] of this.drives) {
      if (present.has(id)) continue;
      uploader.close();
      this.drives.delete(id);
    }
    this.checking = false;
    this.wake();
  }

  wake() {
    for (const resume of this.waiters) resume();
  }

  wait(signal) {
    signal.throwIfAborted();
    return new Promise((resolve) => {
      const resume = () => {
        this.waiters.delete(resume);
        signal.removeEventListener("abort", resume);
        resolve();
      };
      this.waiters.add(resume);
      signal.addEventListener("abort", resume);
    });
  }

  async ready(signal) {
    while (this.checking) await this.wait(signal);
    signal.throwIfAborted();
  }

  forDrive(api) {
    const id = api.id;
    const uploader = this.drives.get(id) ?? new Uploader(api, {
      beforeSend: (signal) => this.ready(signal),
      onChange: (batches) => { if (batches.length) this.prune(); },
      onExists: async (items, signal) => {
        // Never ask about replacing a file over a different drive.
        for (;;) {
          await this.ready(signal);
          if (this.active?.id !== id) {
            await this.wait(signal);
            continue;
          }
          const answer = await askAboutExisting(items, this.active, signal);
          if (answer !== "later") return answer;
        }
      },
    });
    this.drives.delete(id);
    this.drives.set(id, uploader);
    return uploader;
  }

  activate(id, name) {
    const view = { id, name };
    this.active = view;
    this.wake();
    this.prune();
    return () => {
      if (this.active === view) this.active = null;
      view.leave?.();
    };
  }

  prune() {
    if (this.drives.size <= RECENT_DRIVES) return;
    const idle = [...this.drives].filter(([id, uploader]) => id !== this.active?.id && uploader.batches.every((batch) => batch.status === "done"));
    for (const [id, uploader] of idle.slice(0, -RECENT_DRIVES)) {
      this.drives.delete(id);
      uploader.close();
    }
  }

  close() {
    for (const uploader of this.drives.values()) uploader.close();
    this.drives.clear();
  }
}

/** One open drive: its API, the newest seq the page has seen, and everyone listening for changes. */
export class Store {
  /** @param {object} info DriveInfo @param {object} me Me @param {AccountUploads} uploads */
  constructor(info, me, uploads) {
    this.info = info;
    this.me = me;
    this.api = openDrive(info.id);
    this.seq = info.seq;
    this.state = "live";
    this.watchers = new Set();
    this.stateWatchers = new Set();
    this.holdWatchers = new Set();
    /** Entries a list has shown, so that opening one does not have to ask what it is. */
    this.seen = new Map();
    /** Folders that were open a moment ago, kept up to date, so that going back shows them at once. */
    this.folders = new Map();
    this.onChanges((changes) => {
      for (const [path, entries] of this.folders) {
        const next = applyChanges(entries, path, changes);
        if (next.reload || next.gone || next.movedTo !== undefined) this.folders.delete(path);
        else this.folders.set(path, next.entries);
      }
    });
    this.uploads = uploads.forDrive(this.api);
  }

  remember(path, entries) {
    this.folders.delete(path);
    this.folders.set(path, entries);
    if (this.folders.size > RECENT_FOLDERS) this.folders.delete(this.folders.keys().next().value);
  }

  /** @param {() => void} [onClosed] called once if the drive cannot be read any more @returns {() => void} stop */
  start(onClosed) {
    return follow(this.api, this.seq, {
      onClosed,
      onChanges: (changes, seq) => {
        this.seq = seq;
        updateUndos(this.info.id, changes);
        for (const watcher of [...this.watchers]) watcher(changes, seq);
      },
      onHolds: () => { for (const watcher of [...this.holdWatchers]) watcher(); },
      onState: (state) => {
        this.state = state;
        for (const watcher of [...this.stateWatchers]) watcher(state);
      },
    });
  }

  /** @param {(changes: object[], seq: number) => void} watcher @returns {() => void} */
  onChanges(watcher) {
    this.watchers.add(watcher);
    return () => this.watchers.delete(watcher);
  }

  /** Hears that something began or stopped waiting for a person. */
  onHolds(watcher) {
    this.holdWatchers.add(watcher);
    return () => this.holdWatchers.delete(watcher);
  }

  onState(watcher) {
    this.stateWatchers.add(watcher);
    return () => this.stateWatchers.delete(watcher);
  }
}

function askAboutExisting(items, view, signal) {
  const [first] = items;
  const title = items.length === 1 ? "That file is already here" : `${plural(items.length, "file")} are already here`;
  return openDialog(({ close }) => {
    useLayoutEffect(() => {
      const leave = () => close("later");
      view.leave = leave;
      signal.addEventListener("abort", leave);
      return () => {
        signal.removeEventListener("abort", leave);
        delete view.leave;
      };
    }, []);
    return html`
      <h2>${title}</h2>
      <p>${items.length === 1
        ? html`<b><${Name}>${first.name}<//></b> has the same name as a file in this folder`
        : html`<b><${Name}>${first.name}<//></b> and ${plural(items.length - 1, "other")} have the same names as files in this folder`}
        ${" "}on <${Name}>${view.name}<//>. If you replace, the older version stays in the history.</p>
      <div class="actions">
        <${Button} onClick=${() => close("skip")}>Skip<//>
        <${Button} onClick=${() => close("keep")}>Keep both<//>
        <${Button} tone="primary" autofocus onClick=${() => close("replace")}>Replace<//>
      </div>`;
  }, { label: title }).then((answer) => answer ?? "skip");
}

const Context = createContext(/** @type {Store|null} */ (null));
export const StoreProvider = Context.Provider;
/** @returns {Store} */
export const useStore = () => useContext(Context);

/** Calls the newest `watcher` for each page of changes while mounted. */
export function useChanges(store, watcher) {
  const latest = useRef(watcher);
  latest.current = watcher;
  // A change delivered between drawing a dialog and the first paint is not replayed.
  useLayoutEffect(() => store.onChanges((changes, seq) => latest.current(changes, seq)), [store]);
}

/** The time, renewed so that "4 min ago" stays true. */
export function useNow(every = 30_000) {
  const [now, setNow] = useState(serverNow);
  useEffect(() => {
    const timer = setInterval(() => setNow(serverNow()), every);
    return () => clearInterval(timer);
  }, [every]);
  return now;
}

// A listing is read by path. A folder chosen by ID may have moved between
// looking it up and reading any page of its children.
class FolderChanged extends Error {
  constructor() { super("This folder changed while it was opening. Try again."); }
}

export function checkParent(entries, id) {
  if (id && entries.some((entry) => entry.parent !== id)) throw new FolderChanged();
}

/**
 * The entries of a folder, kept up to date.
 * @param {Store} store
 * @param {string} path
 * @param {string} [id]
 * @param {(error: Error|null, signal: AbortSignal) => Promise<boolean>} [moved]
 * @returns {{entries: Map<string, object>, listed?: number, loading: boolean, error?: Error, gone: boolean, movedTo: string|null, reload: () => void}}
 */
export function useFolder(store, path, id, moved) {
  const cached = store.folders.get(path);
  const usable = cached && (!id || !cached.size || cached.values().next().value.parent === id);
  const blank = { path, id, entries: usable ? cached : new Map(), loading: true, gone: false, movedTo: null };
  const [state, setState] = useState(blank);
  const [turn, setTurn] = useState(0);
  const reload = () => setTurn((n) => n + 1);

  useLayoutEffect(() => {
    const controller = new AbortController();
    let entries = new Map();
    let at = path;
    let missed = [];
    let listing = true;
    let listed;
    let complete = false;
    let gone = false;
    const show = (extra) => controller.signal.aborted || setState((old) => ({ ...old, ...extra }));
    setState((old) => (old.path === path && old.id === id ? { ...old, loading: true, error: undefined } : blank));

    const apply = (changes) => {
      const next = applyChanges(entries, at, changes);
      if (next.reload) return reload();
      entries = next.entries;
      gone = Boolean(next.gone);
      if (next.movedTo !== undefined) at = next.movedTo;
      show({ entries, gone, movedTo: next.movedTo ?? null });
    };
    const stop = store.onChanges((changes) => {
      if (listing) missed.push(...changes);
      else apply(changes);
    });
    store.api.listAll({ folder: path }, {
      signal: controller.signal,
      onPage: (page, _, snapshot) => {
        checkParent(page, id);
        listed = snapshot?.seq;
        const first = entries.size === 0 && !usable;
        for (const entry of page) entries.set(entry.id, entry);
        if (first) show({ path, entries: new Map(entries), listed });
      },
    }).then(async () => {
      if (!entries.size && moved && await moved(null, controller.signal)) return;
      listing = false;
      complete = true;
      show({ path, entries: new Map(entries), listed, loading: false, gone: false });
      // The listing may already hold some of these. Replaying them in order ends in the same place.
      if (missed.length) apply(missed);
      missed = [];
    }, async (error) => {
      if (moved && await moved(error, controller.signal)) return;
      if (controller.signal.aborted) return;
      show({ loading: false, error });
      // What stays on screen still has to follow the drive.
      const kept = state.path === path && state.id === id ? state.entries : blank.entries;
      if (error.code === "not_found" || !(kept.size || entries.size)) return;
      if (kept.size) entries = new Map(kept);
      listing = false;
      if (missed.length) apply(missed);
    });
    return () => {
      controller.abort();
      stop();
      if (complete && !gone && at === path) store.remember(path, entries);
    };
  }, [store, path, id, turn]);

  return { ...(state.path === path && state.id === id ? state : blank), reload };
}

/**
 * The entry at a path, followed through edits, renames and deletes.
 * @param {Store} store
 * @param {string} path
 * @param {string} [editID] the file of a draft or a search result, even after another rename
 * @returns {{entry?: object, loading: boolean, error?: Error, setEntry: (entry: object) => void, reload: () => void, moved?: (error: Error|null, signal: AbortSignal) => Promise<boolean>}}
 */
export function useEntry(store, path, editID) {
  const [state, setState] = useState(() => {
    const entry = store.seen.get(path);
    // Folder contents are read by path. Resolve a chosen folder before listing it.
    return entry && (!editID || (entry.id === editID && entry.kind === "file")) ? { path, entry, loading: false } : { path, loading: true };
  });
  const [turn, setTurn] = useState(0);
  const now = useRef(state);
  now.current = state;
  const reload = () => setTurn((n) => n + 1);

  useEffect(() => {
    const known = store.seen.get(path);
    store.seen.delete(path);
    if (now.current.entry?.path === path && turn === 0) {
      if (!known) return;
    } else setState({ path, loading: true });
    // A draft or a search result belongs to its file even if the path changed again.
    const controller = new AbortController();
    const { signal } = controller;
    const read = editID ? store.api.statID(editID, signal) : store.api.stat(path, signal);
    read.then(
      (entry) => signal.aborted || setState((old) => (old.entry?.id === entry.id && old.entry.rev > entry.rev ? old : { path, entry, loading: false })),
      (error) => signal.aborted || setState({ path, error, loading: false }),
    );
    return () => controller.abort();
  }, [store, path, turn, editID]);

  useChanges(store, (changes) => {
    const { entry, error } = now.current;
    if (error?.code === "not_found" && changes.some((change) => change.entry.path === path)) return reload();
    if (!entry) return;
    let next = entry;
    for (const { kind, entry: changed, from } of changes) {
      if (changed.id === next.id) next = changed;
      else if (kind === "move" && from && next.path.startsWith(`${from}/`)) next = { ...next, path: changed.path + next.path.slice(from.length) };
      else if (kind === "delete" && next.path.startsWith(`${changed.path}/`)) next = { ...next, deleted: true };
      else if (kind === "restore" && next.deleted && next.path.startsWith(`${changed.path}/`)) return reload();
    }
    if (next !== entry) setState((old) => ({ ...old, entry: next }));
  });

  // A missing, empty or replaced listing cannot confirm its parent. Follow
  // the chosen ID only if it really moved, so a persistent error stops here.
  const moved = async (error, signal) => {
    if (signal.aborted || (error && !(error instanceof FolderChanged) && error.code !== "not_found")) return false;
    const entry = await store.api.statID(editID, signal).catch(() => null);
    if (signal.aborted || !entry || entry.deleted || entry.path === state.entry.path) return false;
    setState((old) => old.entry?.id === entry.id && old.entry.path === state.entry.path ? { ...old, entry } : old);
    return true;
  };
  return { ...state, reload, moved: editID && state.entry?.kind === "folder" ? moved : undefined, setEntry: (entry) => setState((old) => ({ ...old, entry })) };
}
