import { html, useLayoutEffect, useRef, useState } from "./html.js";
import { account } from "./api.js";
import { onThisComputer } from "./clients.js";
import { clearDrafts } from "./draft.js";
import { plural, visibleName, whenExact } from "./format.js";
import { foldName } from "./ops.js";
import { Link, isPlainClick, openSettings, settingsUrl, urlFor } from "./router.js";
import { appleKeys } from "./shortcuts.js";
import { Button, Icon, Mark, Menu, Name, Select, menuBounds, openDialog, reason, toastError } from "./ui.js";

const startupKey = (user) => `bonito.startup.${user.id}`;
const recentKey = (user) => `bonito.drive.${user.id}`;
const read = (key) => { try { return localStorage.getItem(key); } catch { return null; } };

const CLAIMED_KEY = "bonito.claimed";
let claimedOwner = "";
const ownerKey = (me) => (me?.user?.id && me?.token?.id ? `${me.user.id}/${me.token.id}` : "");

/** Remembers that this tab just claimed ownership, without storing any secret. */
export function markClaimed(me) {
  const key = ownerKey(me);
  if (!key) return;
  claimedOwner = key;
  try { sessionStorage.setItem(CLAIMED_KEY, key); } catch { /* private windows may refuse */ }
}

/** True while this tab is still in the newly claimed owner session without a second device seen. */
export function isClaimed(me) {
  const key = ownerKey(me);
  if (!key) return false;
  if (claimedOwner === key) return true;
  try { return sessionStorage.getItem(CLAIMED_KEY) === key; } catch { return false; }
}

export function clearClaimed() {
  claimedOwner = "";
  try { sessionStorage.removeItem(CLAIMED_KEY); } catch { /* private windows may refuse */ }
}

export function firstDrive(user, drives) {
  const recent = read(recentKey(user)) ?? read("bonito.drive");
  const startup = read(startupKey(user));
  return drives.find((d) => d.id === startup) ?? drives.find((d) => d.id === recent) ?? drives[0];
}

export function rememberDrive(user, id) {
  try { localStorage.setItem(recentKey(user), id); } catch { /* private windows may refuse */ }
}

export function Profile({ me, onUser, close, profile }) {
  const { user, token, server } = me;
  const [name, setName] = useState(profile.current ?? user.name);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const editable = token.kind === "device" && !token.grants?.length;
  const changed = editable && name.trim() !== user.name;
  const save = async (event) => {
    event.preventDefault();
    if (busy) return;
    if (!changed) return close();
    if (!name.trim()) return setError("Enter a display name.");
    const form = event.currentTarget;
    setBusy(true);
    try {
      const updated = await account.renameMe(user, name.trim());
      if (profile.current === name) profile.current = undefined;
      onUser(updated);
      if (form.isConnected) close();
    } catch (failure) {
      setError(failure.code === "stale" ? failure.message : reason(failure));
      setBusy(false);
    }
  };
  return html`<form class="profile" onSubmit=${save}>
    <div class="profile-name">
      <${Mark} />
      <div>
        <label class="field"><span>Display name</span>
          <input value=${name} readOnly=${!editable || busy} autocomplete="off" aria-invalid=${Boolean(error)}
            aria-describedby=${error || changed || !editable ? "name-note" : undefined}
            onInput=${(event) => { profile.current = event.target.value; setName(profile.current); setError(""); }} />
        </label>
        ${error ? html`<p id="name-note" role="alert" class="field-error">${error}</p>`
          : !editable ? html`<p id="name-note" class="muted">Use an unrestricted device to change your name.</p>`
          : changed && html`<p id="name-note" class="muted">Others will see your new name. Past edits keep your old name.</p>`}
      </div>
    </div>
    <dl class="account-facts settings-group">
      ${user.admin && html`<dt>Role</dt><dd>Server administrator</dd>`}
      <dt>Device</dt><dd><${Name}>${token.label}<//></dd>
      ${token.expires && html`<dt>Expires</dt><dd>${whenExact(token.expires)}</dd>`}
      <dt>Server</dt><dd>${server.name && html`<${Name}>${server.name}<//> · `}<${Name}>${location.host}<//></dd>
      ${server.version && html`<dt>Version</dt><dd><${Name}>${server.version}<//></dd>`}
    </dl>
    <div class="actions">
      ${changed && html`<${Button} disabled=${busy} onClick=${() => close()}>Cancel<//>`}
      <${Button} type="submit" tone=${changed ? "primary" : undefined} busy=${busy}>${changed ? "Save" : "Done"}<//>
    </div>
  </form>`;
}

export const manyDrives = (drives) => drives.length > 6;

// Switching is a quick action. The full list and startup choice live in Settings.
export function useDrivePicker(initial) {
  const opened = useRef();
  useLayoutEffect(() => { opened.current?.update(initial); }, [initial.drives]);
  useLayoutEffect(() => () => opened.current?.close(), []);
  return () => openDialog(({ close }) => {
    const [props, update] = useState(initial);
    useLayoutEffect(() => {
      opened.current = { close, update };
      return () => { opened.current = null; };
    }, []);
    return html`<h2>My drives</h2><${MyDrives} ...${props} switching close=${close} />`;
  }, { label: "My drives" });
}

export function useStartupDrive(user) {
  const key = startupKey(user);
  const [selected, setSelected] = useState(() => read(key));
  const [error, setError] = useState(false);
  const save = (id) => {
    try {
      if (id) localStorage.setItem(key, id);
      else localStorage.removeItem(key);
      setSelected(id);
      setError(false);
      return true;
    } catch {
      setError(true);
      return false;
    }
  };
  return { selected, save, warning: error && html`<p role="alert" class="field-error">Allow storage on this device to save your choice.</p>` };
}

export function StartupDrive({ user, drives, compact = false }) {
  const { selected, save, warning } = useStartupDrive(user);
  const value = drives.some((d) => d.id === selected) ? selected : "";
  const change = (event) => {
    if (!save(event.target.value)) event.target.value = value;
  };
  return html`<div class=${compact ? "drive-option" : "startup-choice settings-group"}>
    <div><label for="startup-drive">${compact ? "Drive" : "Open at startup"}</label>
      ${warning || html`<p class="muted" id="startup-help">${compact ? "Direct links still open their own drive." : "This device only."}</p>`}
    </div>
    <${Select} id="startup-drive" aria-describedby=${warning ? undefined : "startup-help"} value=${value} onChange=${change}>
      <option value="">Last drive used</option>
      ${drives.map((d) => html`<option key=${d.id} value=${d.id}>${visibleName(d.name)}</option>`)}
    <//>
  </div>`;
}

export function MyDrives({ me, drives, info, onCreate, switching, close, onManage, driveList }) {
  const actions = useRef();
  useLayoutEffect(() => {
    // A role change can remove the focused Create button.
    if (!switching && !onCreate && document.activeElement === document.body) {
      actions.current.querySelector("button").focus();
    }
  }, [Boolean(onCreate)]);
  const filter = useRef();
  const list = useRef();
  const [query, setQuery] = useState(driveList?.current.query ?? "");
  const [cursor, setActive] = useState(0);
  const searchable = manyDrives(drives);
  const text = searchable ? foldName(query.trim()) : "";
  const matches = text ? drives.filter((drive) => foldName(visibleName(drive.name)).includes(text)) : drives;
  const active = Math.min(cursor, Math.max(0, matches.length - 1));
  const move = (event) => {
    if (event.isComposing || event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
    const typing = event.target === filter.current;
    const links = list.current.querySelectorAll("a");
    const key = event.key;
    if (typing && key === "Escape") {
      event.preventDefault();
      return close();
    }
    if (!links.length) return;
    if (typing && key === "Enter" && text && links.length === 1) {
      event.preventDefault();
      return links[0].click();
    }
    let next;
    if (key === "ArrowDown") next = typing ? 0 : Math.min(links.length - 1, active + 1);
    else if (key === "ArrowUp") next = typing ? links.length - 1 : active - 1;
    else if (!typing && key === "Home") next = 0;
    else if (!typing && key === "End") next = links.length - 1;
    else return;
    event.preventDefault();
    (next < 0 ? filter.current : links[next]).focus();
  };
  // After scrolling, Tab should enter the rows still in view.
  const onScroll = ({ currentTarget }) => {
    if (!matches.length) return;
    const { top, bottom } = currentTarget.getBoundingClientRect();
    const visible = (row) => {
      const box = row.getBoundingClientRect();
      return box.top >= top && box.bottom <= bottom;
    };
    const rows = currentTarget.children;
    if (visible(rows[active])) return;
    const next = Array.from(rows).findIndex(visible);
    if (next >= 0) setActive(next);
  };
  return html`
    ${searchable && html`<input class="filter drive-filter" ref=${filter} type="search" autofocus
      aria-label="Filter drives" placeholder="Filter drives" autocomplete="off" spellcheck=${false} value=${query}
      onKeyDown=${move} onInput=${(event) => { setQuery(event.target.value); setActive(0); list.current.scrollTop = 0; }} />`}
    <ul class=${switching ? "drive-list drive-switch" : "drive-list"} ref=${list}
      onScroll=${searchable ? onScroll : undefined} onKeyDown=${searchable ? move : undefined}>
      ${!matches.length && html`<li class="muted" role="status">No matching drives</li>`}
      ${matches.map((d, i) => html`<li key=${d.id}><${Link} href=${switching ? urlFor("files", d.id) : settingsUrl(d.id, "drive")}
        tabindex=${searchable && active !== i ? -1 : undefined} onFocus=${searchable ? () => setActive(i) : undefined}
        aria-current=${switching && d.id === info?.id ? "true" : undefined}
        data-drive=${switching ? undefined : d.id}
        onClick=${(event) => {
          if (!isPlainClick(event)) return;
          if (switching) return close();
          event.preventDefault();
          driveList.current = { query, id: d.id };
          onManage(d.id);
        }}>
        <${Icon} name="drive" /><${Name}>${d.name}<//><span>${!d.write ? "Read only" : d.role === "owner" ? "Owner" : "Can edit"}</span>
        ${switching ? d.id === info?.id && html`<${Icon} name="check" />` : html`<${Icon} name="right" />`}
      <//></li>`)}
    </ul>
    ${!switching && html`<${StartupDrive} user=${me.user} drives=${drives} />`}
    <div class="actions" ref=${actions}>
      ${!switching && onCreate && html`<${Button} onClick=${onCreate}><${Icon} name="plus" />Create a drive<//>`}
      <${Button} key="done" onClick=${() => close()}>Done<//></div>`;
}

export function AccountButton({ me, drives }) {
  const [bounds, setBounds] = useState(null);
  const button = useRef();
  const close = (focus = true) => {
    setBounds(null);
    if (focus) button.current?.focus({ preventScroll: true });
  };
  const toggle = () => bounds ? close() : setBounds(menuBounds(button.current));
  const signOut = () => clearDrafts(() => account.signOut()).then((done) => done && location.assign("/"), toastError);
  const items = [
    { label: "Settings…", icon: "settings", keys: appleKeys() ? "⌘," : "Ctrl ,", onSelect: () => openSettings() },
    { label: "Keyboard shortcuts", icon: "keyboard", keys: "?", onSelect: () => openSettings("shortcuts") },
    null,
    { label: "Sign out", icon: "signout", onSelect: signOut },
  ];
  const name = me.user.name;
  const server = onThisComputer(location.href) ? "Local server" : location.host;
  const backupNote = isClaimed(me) && html`<p class="caution account-setup-note" role="note">Keep access before signing out. Sign in another browser in Agents and devices or run <code>bonito login</code>.</p>`;
  const identity = html`<div class="identity"><${Mark} />
    <div><strong title=${visibleName(name)}><${Name}>${name}<//></strong><p title=${location.host}>${server} · ${plural(drives.length, "drive")}</p></div></div>${backupNote}<hr />`;
  return html`<div class="account">
    <div class="account-places">
      <button type="button" class="place open-settings" aria-haspopup="dialog" aria-keyshortcuts=${appleKeys() ? "Meta+," : "Control+,"}
        onClick=${(event) => { event.currentTarget.focus({ preventScroll: true }); openSettings(); }}>
        <${Icon} name="settings" /><span>Settings</span>
      </button>
      <button ref=${button} type="button" class="place me" aria-label=${`You are ${visibleName(name)}`} aria-haspopup="menu"
        aria-expanded=${Boolean(bounds)} onClick=${toggle}
        onKeyDown=${(event) => { if (event.key === "ArrowDown") { event.preventDefault(); toggle(); } }}>
        <${Mark} /><${Name}>${name}<//><${Icon} name="switch" />
      </button>
    </div>
    ${bounds && html`<${Menu} ...${bounds} label="Account" header=${identity} items=${items} trigger=${button.current} close=${close} />`}
  </div>`;
}
