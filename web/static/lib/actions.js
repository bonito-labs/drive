import { html, useEffect, useLayoutEffect, useRef, useState } from "./html.js";
import { serverNow, serverReach } from "./api.js";
import { checkName, commitBatches, freeName, mkdir, move, putText, rename, restoreDeleted, trash } from "./ops.js";
import { onThisComputer } from "./clients.js";
import { lostOnClose, tabOnly, useDraft } from "./draft.js";
import { midSentence, plural, shareReferences, size, visibleName, when } from "./format.js";
import { pickFolder } from "./folder-picker.js";
import { navigate, urlFor } from "./router.js";
import { appleKeys } from "./shortcuts.js";
import { useChanges } from "./store.js";
import { Button, Loading, Name, Select, ask, copyText, openDialog, reason, toast, toastError, undoable, useLoad } from "./ui.js";

export { pickFolder };

/* What a person can do to entries, the same from a row, a menu, the keyboard or an open file. */

const MANY = 20;

const nameOf = (entries) => (entries.length === 1 ? entries[0].name : plural(entries.length, "item"));

const howMany = (done, all) => (done === all.length ? nameOf(all) : `${done.toLocaleString("en-US")} of ${plural(all.length, "item")}`);

/** Says what a large change did, also when it stopped halfway, and offers to take back what it did. */
function report({ results, error }, { entries, did, why = reason(error), undo, undone, undoError = reason, deletedFrom }) {
  if (!results.length) return toast(why, { tone: "error" });
  const message = (what) => `${did(what)}${error ? ` ${why}` : ""}`;
  const pending = deletedFrom && new Map(results.map(({ entry }) => [entry.id, entry]));
  toast(message(howMany(results.length, entries)), {
    tone: error ? "error" : undefined,
    action: "Undo",
    onChanges: deletedFrom && ((drive, changes) => {
      if (drive !== deletedFrom) return;
      const before = pending.size;
      for (const { entry } of changes) {
        const deleted = pending.get(entry.id);
        if (deleted && entry.rev > deleted.rev) pending.delete(entry.id);
      }
      if (pending.size !== before) return pending.size ? message(nameOf([...pending.values()])) : null;
    }),
    onAction: async () => {
      const left = pending ? [...pending.values()] : results.map(({ entry }) => entry);
      const back = await undo(left);
      if (!back.error) toast(undone(left));
      else toast(`${back.results.length ? `Only ${howMany(back.results.length, left)} went back. ` : ""}${undoError(back.error)}`, { tone: "error" });
    },
  });
}

export async function trashEntries(store, entries) {
  const folders = entries.filter((entry) => entry.kind === "folder");
  if (folders.length || entries.length > MANY) {
    const sure = await ask({
      title: `Move ${nameOf(entries)} to the trash?`,
      text: `${folders.length ? "Everything inside goes with it" : "They disappear"} for everyone in this drive. You can put ${entries.length > 1 ? "them" : "it"} back from the trash.`,
      action: "Move to trash", danger: true,
    });
    if (!sure) return false;
  }
  const outcome = await commitBatches(store.api, entries.map((entry) => trash(entry, store.seq)), { meant: true });
  const { results, error } = outcome;
  report(outcome, {
    entries,
    did: (what) => `Moved ${what} to the trash.`,
    why: error?.code !== "stale" ? undefined : results.length ? "Recent changes kept the remaining items in place."
      : "Nothing was deleted. Review the latest changes and try again.",
    deletedFrom: store.info.id,
    undo: (left) => commitBatches(store.api, left.map((entry) => restoreDeleted(entry))),
    undone: (left) => `Put ${nameOf(left)} back.`,
  });
  return !error;
}

/** Gives an entry another name. Throws what to tell the person when that cannot be. */
export async function renameTo(store, entry, name) {
  if (name === entry.name) return entry;
  const wrong = checkName(name);
  if (wrong) throw new Error(wrong);
  const before = entry.name;
  for (let tries = 0; ; tries++) {
    try {
      const [{ entry: after }] = (await store.api.commit([rename(entry, name)])).results;
      undoable(() => store.api.commit([rename(after, before)]).then(() => toast(`Named ${visibleName(before)} again.`), toastError));
      return after;
    } catch (error) {
      const { current } = error;
      if (error.code === "exists") throw new Error("There is already something with that name.");
      if (error.code !== "stale" || !current || current.id !== entry.id || tries > 4) throw error;
      if (current.deleted) throw new Error("Someone moved this to the trash just now.");
      if (current.parent !== entry.parent) throw new Error("Someone moved this to another folder. Open it there to rename it.");
      if (current.name !== entry.name) {
        const warning = new Error(`Someone just renamed this to ${visibleName(current.name)}. Rename it again to use your name.`);
        throw Object.assign(warning, { renamed: current });
      }
      entry = current;
    }
  }
}

/** For a file that is open. In a list the name is changed in place. */
export function renameEntry(store, entry) {
  const dot = entry.kind === "file" ? entry.name.lastIndexOf(".") : -1;
  return ask({
    title: entry.kind === "folder" ? "Rename folder" : "Rename file",
    input: { label: "Name", value: entry.name, select: dot > 0 ? dot : undefined, check: checkName },
    action: "Rename",
    run: async (name) => {
      try {
        return await renameTo(store, entry, name);
      } catch (error) {
        if (error.renamed) entry = error.renamed;
        throw error;
      }
    },
  });
}

/** Undo must not take what was put in the folder since. */
async function removeNewFolder(store, id) {
  const folder = await store.api.statID(id);
  if (folder.deleted) return;
  const { entries, snapshot } = await store.api.list({ folder: folder.path, limit: 1 });
  if (entries.length) throw new Error(`${visibleName(folder.name)} is no longer empty, so it stays.`);
  await store.api.commit([trash(folder, snapshot.seq)]);
}

/** Makes a folder under a free name. The list then lets the person type over it. */
export async function newFolder(store, folder, taken) {
  const name = freeName("New folder", taken);
  try {
    const [{ entry }] = (await store.api.commit([mkdir(folder ? `${folder}/${name}` : name)])).results;
    undoable(() => removeNewFolder(store, entry.id).then(() => toast("The new folder is gone again."), toastError));
    return entry;
  } catch (error) {
    toastError(error);
    return null;
  }
}

/** Asks for a name and makes an empty file, with ".md" when the name has no extension. */
export function newNote(store, folder, taken) {
  const suggested = freeName("Untitled.md", taken);
  const full = (name) => (name === "" || name.includes(".") ? name : `${name}.md`);
  return ask({
    title: "New note",
    input: { label: "Name", value: suggested, select: suggested.length - 3, check: (name) => checkName(full(name)) },
    action: "Create note",
    run: async (name) => {
      const path = folder ? `${folder}/${full(name)}` : full(name);
      const taken = new Error("There is already a file with that name.");
      try {
        const [{ outcome, entry }] = (await store.api.commit([putText(path, 0, "")])).results;
        if (outcome === "unchanged") throw taken;
        return entry;
      } catch (error) {
        throw error.code === "stale" || error.code === "exists" ? taken : error;
      }
    },
  });
}

/** An item conflict has a current entry. A replaced destination has none. */
function moveError(error) {
  if (error?.code === "stale" && !error.current) return visibleName(error.message);
  if (error?.code === "exists") return `${visibleName(error.current?.name ?? "Something with that name")} is already in that folder. Rename one of them first.`;
  return reason(error);
}

/** @param {string} folder path of the destination */
export async function moveEntries(store, entries, folder, folderID) {
  const moving = entries.filter((entry) => entry.path !== (folder ? `${folder}/${entry.name}` : entry.name));
  if (!moving.length) return;
  const back = moving.map((entry) => ({ to: entry.path, folder: entry.parent }));
  const ops = moving.map((entry) => ({ ...move(entry, folder), folder: folderID }));
  const outcome = await commitBatches(store.api, ops, { renew: samePlace });
  const { error } = outcome;
  report(outcome, {
    entries: moving,
    did: (what) => `Moved ${what} to ${folder ? visibleName(folder.split("/").at(-1)) : visibleName(store.info.name)}.`,
    why: moveError(error),
    undoError: moveError,
    undo: (left) => commitBatches(store.api, left.map((entry, i) => ({ kind: "move", id: entry.id, path: entry.path, base: entry.rev, ...back[i] })), { renew: samePlace }),
    undone: () => "Moved back.",
  });
}

// New content does not stand in the way of a move. Another name or place does.
const samePlace = (op, current) => (current && !current.deleted && current.path === op.path ? { ...op, base: current.rev } : null);

const DAY = 86_400;
const LASTS = [[3600, "1 hour"], [DAY, "1 day"], [7 * DAY, "7 days"]];

const linkScope = (link) => link.rev ? `Version ${link.rev} only` : "Includes future edits";

function LinkRow({ link, reference, above, multiple, busy, stop }) {
  const creator = link.by?.name || "Someone";
  const until = new Date(link.expires).toLocaleString("en-US", { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" }).replaceAll(" ", "\u00a0");
  return html`<li class="link-row">
    <span><${Name}>${creator}<//> <code>${reference}</code> · ${linkScope(link)}<br />
      <span class="muted">${above ? "The link above works\u00a0until" : `Made ${midSentence(when(link.created))} · Ends`} ${until}</span></span>
    <${Button} disabled=${busy} aria-label=${multiple ? `Stop link ${reference} by ${visibleName(creator)}` : "Stop link"} onClick=${() => stop(link)}>Stop link<//>
  </li>`;
}

/** Makes a link to one file for someone who is not in the drive, and shows those it already has. */
export function linkTo(store, entry, { version, manage = false } = {}) {
  // Capture at review. A save while this dialog is open must not change the selection.
  const { id, rev, name, size: bytes } = version ?? entry;
  const historical = Boolean(version);
  const title = `${manage ? "Links for" : "Share"} ${visibleName(name)}`;
  return openDialog(({ close }) => {
    const [lasts, setLasts] = useState(DAY);
    const [busy, setBusy] = useState(false);
    const [state, show] = useState({ links: [], loading: true });
    const { links, made, failed, copied, ended } = state;
    const reference = shareReferences(links);
    const form = useRef();
    const address = useRef();
    const latest = useRef(0);
    const [error, setError] = useState("");
    const draft = useDraft(store, entry);
    const reach = useLoad(async (signal) => !manage && store.me.user.admin && serverReach(signal), [store]);
    const reconnecting = reach.data === "relay-pending";
    const here = made ? onThisComputer(made.url) : reach.data === "local" || reach.data === "relay-off";
    const [live, setLive] = useState(false);
    const [changed, setChanged] = useState(false);
    const [empty, setEmpty] = useState(entry.size === 0);
    useChanges(store, (changes) => {
      for (const change of changes) if (change.entry.id === id) {
        setEmpty(change.entry.size === 0);
        if (change.entry.rev > rev && !change.entry.deleted) setChanged(true);
      }
    });
    const display = (list, target, copied) => {
      const active = list.filter((link) => Date.parse(link.expires) > serverNow());
      if (target && !active.some((link) => link.id === target.id)) return show({ links: active, ended: shareReferences(active)(target.id) });
      show({ links: active, made: target, copied, ended: target ? undefined : ended });
    };
    // A late focus check must not bring back a stopped link, or copy after
    // the person closed the dialog. Only the creation response has the URL.
    const refresh = async (target = made, copy = false) => {
      const turn = ++latest.current;
      const current = () => form.current?.isConnected && turn === latest.current;
      show((old) => ({ ...old, copied: undefined }));
      let active;
      try {
        // A trashed file may still have links listed until they expire.
        if (target) {
          const file = await store.api.statID(entry.id);
          if (file.deleted) throw new Error("This file is in the trash.");
        }
        if (!current()) return;
        active = (await store.api.links()).filter((link) => link.drive === store.info.id && link.entry === entry.id)
          .sort((a, b) => Date.parse(b.created) - Date.parse(a.created));
      } catch {
        if (current()) show({ links: [], made: target, failed: true });
        return;
      }
      if (!current()) return;
      let result;
      if (copy && active.some((link) => link.id === target.id && Date.parse(link.expires) > serverNow())) {
        result = await copyText(target.url).catch(() => false);
      }
      if (current()) display(active, target, result);
    };
    useLayoutEffect(() => { refresh(); }, []);
    useLayoutEffect(() => {
      if (busy) return;
      const wake = () => { if (document.visibilityState === "visible") refresh(); };
      addEventListener("focus", wake);
      addEventListener("online", wake);
      document.addEventListener("visibilitychange", wake);
      return () => {
        removeEventListener("focus", wake);
        removeEventListener("online", wake);
        document.removeEventListener("visibilitychange", wake);
      };
    }, [busy, made, ended]);
    useLayoutEffect(() => {
      if (busy || !links.length) return;
      const next = links.reduce((time, link) => Math.min(time, Date.parse(link.expires)), Infinity);
      const timer = setTimeout(() => display(links, made), Math.max(0, next - serverNow()) + 1);
      return () => clearTimeout(timer);
    }, [busy, links]);
    useLayoutEffect(() => {
      if (copied !== false) return;
      address.current.focus();
      window.getSelection()?.selectAllChildren(address.current);
    }, [copied]);
    useEffect(() => {
      if (!copied) return;
      const timer = setTimeout(() => show((old) => ({ ...old, copied: undefined })), 2000);
      return () => clearTimeout(timer);
    }, [copied]);
    const resume = async (event) => {
      const button = event.currentTarget;
      setBusy(true);
      try {
        const file = await store.api.statID(entry.id);
        if (!button.isConnected) return;
        if (file.deleted) throw new Error("This file is in the trash.");
        close();
        store.seen.set(file.path, file);
        navigate(urlFor("files", store.info.id, file.path, { edit: 1 }), { visit: true });
      } catch (failure) {
        setError(reason(failure));
        setBusy(false);
      }
    };
    const act = async (run, copy) => {
      if (busy) return;
      latest.current++;
      setBusy(true);
      setError("");
      try {
        const target = await run();
        if (form.current) await refresh(target, copy);
      } catch (failure) {
        setError(reason(failure));
      }
      setBusy(false);
    };
    const make = (event) => {
      event.preventDefault();
      if (manage || made || failed || reconnecting) return;
      act(async () => {
        if (id !== entry.id || !Number.isSafeInteger(rev) || rev < 1) throw new Error("Reopen the file to check its version.");
        const target = await store.api.createLink(id, lasts, live ? undefined : rev);
        if (target.drive !== store.info.id || target.entry !== id || (target.rev ?? 0) !== (live ? 0 : rev)) {
          await refresh(null);
          throw new Error("The link did not match your selection. Nothing was copied. Check the links below.");
        }
        return target;
      }, true);
    };
    const stop = (link) => act(async () => {
      try {
        await store.api.revokeLink(link.id);
      } catch (failure) {
        if (failure.status !== 404) throw failure;
      }
      return made?.id === link.id ? null : made;
    });
    const rows = links.length > 0 && html`<ul aria-label=${manage ? "Unexpired links" : "Links that work now"}>${links.map((link) => html`<${LinkRow}
      key=${link.id} link=${link} above=${made?.id === link.id} reference=${reference(link.id)} multiple=${links.length > 1} busy=${busy} stop=${stop} />`)}</ul>`;
    if (manage) return html`<div class="choices" ref=${form}>
      <h2>${title}</h2>
      <p>Unexpired links can work again when this file is put back. Stop any you want to end.</p>
      ${state.loading ? html`<${Loading} label="Checking links" />`
        : failed ? html`<p role="alert">Could not check links. <button class="link" type="button" onClick=${() => refresh()}>Try again</button></p>`
        : rows || html`<p role="status">No unexpired links you can manage.</p>`}
      ${error && html`<p class="field-error" role="alert">${error}</p>`}
      <div class="actions"><${Button} onClick=${() => close()}>Done<//></div>
    </div>`;
    return html`<form ref=${form} onSubmit=${make}>
      <h2>${title}</h2>
      <p>Anyone with the link can read this file.${here ? " This link only works on this computer." : ""}</p>
      ${!made && reconnecting && html`<p role="status">Bonito is reconnecting to the relay. You can keep working locally.
        <button type="button" class="link" onClick=${reach.reload}>Check again</button></p>`}
      ${made?.fingerprint && html`<p class="caution">This link uses the drive’s own certificate. A browser may reject it. Use a trusted HTTPS domain for browser access.</p>`}
      ${historical && name !== entry.name && html`<p>The link shows the earlier name <${Name}>${name}<//>. The file is now called <${Name}>${entry.name}<//>.</p>`}
      ${made || historical ? html`<p><strong>${linkScope(made ?? { rev })}</strong>${!live && ` · ${size(bytes)}`}</p>`
        : html`<fieldset class="choices" disabled=${busy}>
          <legend>What can they see?</legend>
          <label><input type="radio" name="scope" checked=${!live} onChange=${() => setLive(false)} />
            <span><strong>This version only</strong><br /><span class="muted">Version ${rev} · ${size(bytes)}</span></span></label>
          <label><input type="radio" name="scope" checked=${live} onChange=${() => setLive(true)} />
            <span><strong>Include future edits</strong><br /><span class="muted">Each visit shows the latest save, including agent edits.</span></span></label>
        </fieldset>`}
      ${changed && !live && !historical && html`<p role="status">A newer version was saved. This link still shares version ${rev}.</p>`}
      ${draft && !historical && html`<div><p role="status">${(live ? empty : bytes === 0) && html`<strong>The saved file is empty.</strong> `}${tabOnly(draft) ? lostOnClose : "Unsaved changes stay in this browser."}</p>
        ${store.info.write && html`<button type="button" class="link" disabled=${busy} onClick=${resume}>Continue editing</button>`}
      </div>`}
      ${made ? !failed && html`<div class="paste"><pre ref=${address} tabindex="0" role="group" aria-label="Link">${made.url}</pre>
        <${Button} busy=${busy} aria-label="Copy the link" onClick=${() => act(() => made, true)}><span aria-live="polite">${copied ? "Copied" : "Copy"}</span><//></div>`
        : html`<label class="field"><span>Expires in</span>
          <${Select} value=${lasts} disabled=${busy} onChange=${(event) => setLasts(Number(event.target.value))}>${LASTS.map(([seconds, label]) => html`<option value=${seconds}>${label}</option>`)}<//></label>`}
      ${copied === false && html`<p role="status">Copy the selected link manually.</p>`}
      ${ended && html`<p role="alert">Link <code>${ended}</code> is no longer active.</p>`}
      ${error && html`<p class="field-error" role="alert">${error}</p>`}
      ${failed && html`<p role="alert">${made ? "Could not check this link." : "Could not load active links."} <button type="button" class="link" disabled=${busy} onClick=${() => refresh()}>Try again</button></p>`}
      ${rows && html`<p class="muted">${!live && links.some((link) => !link.rev) && html`<strong>Other links can still show future edits. </strong>`}Stop links separately. Trashing the file only pauses them.</p>`}
      ${rows}
      <div class="actions"><${Button} onClick=${() => close()}>${made ? "Done" : "Cancel"}<//>
        ${!made && html`<${Button} type="submit" tone="primary" busy=${busy} disabled=${failed || reconnecting}>${ended ? "Copy new link" : "Copy link"}<//>`}</div>
    </form>`;
  }, { label: title });
}

export async function moveWithPicker(store, entries, start) {
  const picked = await pickFolder(store, { title: `Move ${visibleName(nameOf(entries))}`, action: "Move here", not: entries, start });
  if (picked) await moveEntries(store, entries, picked.path, picked.id);
}

export function download(store, entry, rev = entry.rev) {
  const link = document.createElement("a");
  link.href = store.api.fileURL(entry.path, { rev, id: entry.id, download: true });
  link.download = entry.name;
  link.click();
}

/**
 * The menu for one entry or a selection.
 * @param {{folder: string, listKeys?: boolean, onRename?: () => void, onOpen?: () => void, onLook?: () => void}} options what the place it opens from can do
 */
export function entryMenu(store, entries, { folder, listKeys, onRename, onOpen, onLook }) {
  const [one] = entries;
  const single = entries.length === 1;
  const files = entries.every((entry) => entry.kind === "file");
  const write = store.info.write;
  return [
    single && onOpen && { label: "Open", icon: "open", keys: listKeys && (appleKeys() ? "↩" : "Enter"), onSelect: onOpen },
    single && onLook && { label: "Quick look", icon: "look", keys: "Space", onSelect: onLook },
    files && { label: entries.length > 1 ? `Download ${plural(entries.length, "file")}` : "Download", icon: "download", onSelect: () => entries.forEach((entry) => download(store, entry)) },
    single && files && { label: "Share…", icon: "share", onSelect: () => linkTo(store, one) },
    single && { label: "Show activity", icon: "activity", onSelect: () => navigate(urlFor("activity", store.info.id, one.path)) },
    write && null,
    write && single && { label: "Rename", icon: "rename", keys: listKeys && "F2", onSelect: onRename ?? (() => renameEntry(store, one)) },
    write && { label: "Move to…", icon: "move", onSelect: () => moveWithPicker(store, entries, folder) },
    write && null,
    write && { label: "Move to trash", icon: "trash", keys: listKeys && (appleKeys() ? "⌘⌫" : "Delete"), onSelect: () => trashEntries(store, entries) },
  ];
}
