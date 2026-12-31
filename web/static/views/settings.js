import { html, useEffect, useLayoutEffect, useMemo, useRef, useState } from "../lib/html.js";
import { MyDrives, Profile, useStartupDrive } from "../lib/account.js";
import { account, openDrive } from "../lib/api.js";
import { plural, visibleName } from "../lib/format.js";
import { Bar, Nav, SettingsBack, Title } from "../lib/page.js";
import { Link, isPlainClick, navigate, openSettings, place, settingsUrl, urlFor } from "../lib/router.js";
import { Shortcuts, appleKeys } from "../lib/shortcuts.js";
import { Store, StoreProvider, useNow, useStore } from "../lib/store.js";
import { Button, Icon, IconButton, Name, Notice, hostOverlays, useLoad } from "../lib/ui.js";
import { AccessView, connections } from "./access.js";
import { Preferences } from "./preferences.js";
import { FileLinks, PeopleView, renameDrive, roleName } from "./people.js";
import { SettingsSearch } from "./settings-search.js";
import { StorageSettings } from "./storage.js";

const sections = [
  ["profile", "person", "My profile", Profile],
  ["drives", "drive", "My drives", MyDrives],
  ["preferences", "preferences", "Preferences", Preferences],
  ["shortcuts", "keyboard", "Keyboard shortcuts", Shortcuts],
  ["storage", "cloud", "Storage", StorageSettings],
];
const sharing = [
  ["people", "people", "People", PeopleView],
  ["access", "devices", "Agents and devices", AccessView],
];

function reveal(root, key) {
  const control = root.querySelector(key === "startup-drive" ? "#startup-drive" : `main [data-setting="${key}"]`);
  if (!control) return false;
  control.scrollIntoView({ block: "center" });
  control.focus({ preventScroll: true });
  // A pointer pick also needs to show where the search landed.
  control.dataset.located = "";
  control.addEventListener("blur", () => delete control.dataset.located, { once: true });
  return true;
}

function connectionCount(tokens, id, now) {
  const here = connections(tokens, now, id);
  const devices = here.filter((token) => token.kind === "device").length;
  const agents = here.length - devices;
  return [agents && plural(agents, "agent"), devices && plural(devices, "device")].filter(Boolean).join(", ") || "None";
}

function DriveSettings({ info, me, drives, onDrives, go }) {
  const api = useMemo(() => openDrive(info.id), [info.id]);
  const members = useLoad(() => account.members(info.id), [info]);
  const tokens = useLoad(() => account.tokens(), [info]);
  const now = useNow();
  const role = members.data?.find((member) => member.user.id === me.user.id)?.role;
  const { selected, save, warning } = useStartupDrive(me.user);
  const startup = selected === info.id;
  const other = !startup && drives.find((drive) => drive.id === selected);
  const change = (event) => {
    if (!save(event.target.checked ? info.id : "")) event.target.checked = startup;
  };
  return html`
    <div class="drive-identity">
      <span class="drive-glyph"><${Icon} name="drive" /></span>
      <div><h1><${Name}>${info.name}<//></h1>
        <p class="muted">${roleName(role) || (info.write ? "Can edit" : "Read only")}</p>
      </div>
      <div class="identity-actions">
        ${role === "owner" && html`<${Button} aria-label="Rename drive" onClick=${() => renameDrive(info, onDrives)}>Rename<//>`}
        <${Link} class="button" href=${urlFor("files", info.id)}>Open drive<//>
      </div>
    </div>
    <div class="drive-options">
      <h2>Access</h2>
      <div class="settings-group">
        <button type="button" class="drive-option" onClick=${() => go("people", info.id)}>
          <${Icon} name="people" /><span>People</span>
          <span class="muted">${members.error ? "Unavailable" : !members.data ? "…" : members.data.length === 1 && role ? "Only you" : plural(members.data.length, "member")}</span>
          <${Icon} name="right" />
        </button>
        <${FileLinks} info=${info} api=${api} />
        <button type="button" class="drive-option" onClick=${() => go("access", info.id)}>
          <${Icon} name="devices" /><span>Agents and devices</span>
          <span class="muted">${tokens.error ? "Unavailable" : tokens.data ? connectionCount(tokens.data, info.id, now) : "…"}</span>
          <${Icon} name="right" />
        </button>
      </div>
      ${members.error && html`<${Notice} tone="error" action=${html`<${Button} onClick=${members.reload}>Try again<//>`}>Couldn’t check your role.<//>`}
    </div>
    <div class="drive-options">
      <h2>On this device</h2>
      <div class="settings-group">
        <label class="drive-option"><span>Open at startup${other && html`<span class="muted">Replaces <${Name}>${other.name}<//></span>`}</span>
          <input class="input" type="checkbox" role="switch" checked=${startup} onChange=${change} />
        </label>
      </div>
      ${warning}
    </div>`;
}

// A folder picker needs live changes from the selected drive. Leave the
// workspace store, its uploads and its current editor attached to their drive.
function Sharing({ Page, info, me, uploads, onDrives, scoped }) {
  const workspace = useStore();
  const store = useMemo(() => workspace?.info.id === info.id ? workspace : new Store(info, me, uploads),
    [workspace, info.id, uploads]);
  store.info = info;
  store.me = me;
  useEffect(() => {
    if (store === workspace) return;
    const stop = Page === AccessView && store.start(onDrives);
    return () => {
      if (stop) stop();
      uploads.prune();
    };
  }, [store, Page]);
  const onGone = async () => {
    // Refresh the list before opening another drive. If the workspace is
    // still available, removing the managed drive just returns to My drives.
    await onDrives();
    if (store === workspace) navigate("/", { replace: true });
  };
  return html`<${StoreProvider} value=${store}><${Page} scoped=${scoped} onDrives=${onDrives} onGone=${onGone} /><//>`;
}

// A direct link (including the Mac menu) works without a previous workspace.
// Within the app, leave the editor and the selected rows mounted underneath.
export function Settings({ section, direct, info, drives, ...props }) {
  const { user, token } = props.me;
  const runs = user.admin && token.kind === "device" && !token.grants?.length;
  const personal = sections.filter(([key]) => key === "drives" ? drives.length : key !== "storage" || runs);
  // The first ID in a direct URL belongs to the workspace. A section such as
  // people/<id> keeps its own target across Back, Forward and reload.
  const [tab, target] = section.split("/");
  const selected = target ? drives.find((drive) => drive.id === target) : info;
  const missing = target && !selected;
  const scope = selected ?? info;
  const pages = selected ? personal.concat(sharing) : personal;
  const active = tab === "drive" && selected ? ["drive", "drive", visibleName(selected.name), DriveSettings]
    : pages.find(([key]) => key === (missing ? "drives" : tab)) ?? personal[0];
  const [id, , label, Page] = active;
  const detail = id === "drive";
  const managing = detail || (target && sharing.includes(active));
  const pane = useRef();
  const field = useRef();
  const wanted = useRef();
  const profile = useRef();
  const driveList = useRef({});
  const [opener] = useState(() => document.activeElement);
  const address = (key) => settingsUrl(info?.id ?? "", key);
  const go = (key, drive) => {
    const next = drive ? `${key}/${drive}` : key;
    if (direct) navigate(address(next), { replace: true });
    else openSettings(next);
  };
  const back = detail ? html`<button type="button" class="drive-back" aria-label="Back to My drives" onClick=${() => go("drives")}><${Icon} name="back" />My drives</button>`
    : managing ? html`<${IconButton} name="back" label=${`Back to ${visibleName(selected.name)}`} onClick=${() => go("drive", selected.id)} />`
    : null;
  const close = () => {
    if (!direct || place().back) history.back();
    else navigate(info ? urlFor("files", info.id) : "/", { replace: true });
  };

  useLayoutEffect(() => {
    const dialog = pane.current;
    const restore = hostOverlays(dialog);
    dialog.showModal();
    return () => {
      restore();
      dialog.close();
      queueMicrotask(() => {
        if (opener?.isConnected) opener.focus({ preventScroll: true });
      });
    };
  }, []);
  // On a direct visit the workspace sets its title in a passive effect too.
  // Let it run first so closing the dialog restores the right title.
  const title = sharing.includes(active) ? `${label} - ${visibleName(selected.name)}` : label && `${label} - Settings`;
  useEffect(() => {
    const previous = document.title;
    document.title = `${title || "Settings"} - Bonito Drive`;
    return () => { document.title = previous; };
  }, [title]);
  useLayoutEffect(() => {
    const root = pane.current;
    const setting = wanted.current;
    wanted.current = null;
    if (setting && reveal(root, setting)) return;
    const row = id === "drives" && [...root.querySelectorAll("main [data-drive]")].find((link) => link.dataset.drive === driveList.current.id);
    if (row) {
      row.focus();
      return;
    }
    const focus = root.querySelector(managing ? "main header button" : "main [autofocus], main input:checked")
      ?? root.querySelector("nav [aria-current]") ?? root.querySelector("nav a, main button, .settings-close");
    focus?.focus({ preventScroll: true });
  }, [id, target]);

  const pick = ({ key, section: destination, drive }) => {
    if (destination === id && drive === (target && selected?.id)) {
      if (key !== destination) reveal(pane.current, key);
      else queueMicrotask(() => pane.current?.querySelector("nav [aria-current]")?.focus());
      return;
    }
    wanted.current = key !== destination ? key : null;
    go(destination, drive);
  };

  const keyDown = (event) => {
    // A shortcut such as Save must never reach the editor underneath.
    if ((event.metaKey || event.ctrlKey) && ["[", "]"].includes(event.key)) return;
    event.stopPropagation();
    // Leave Ctrl+K available for deleting the end of a line in Mac text fields.
    if ((event.metaKey || event.ctrlKey) && !event.shiftKey && !event.altKey && event.key === "k") {
      if (appleKeys() && event.ctrlKey && event.target.matches("input:not([type=radio], [type=checkbox]), textarea, [contenteditable]")) return;
      event.preventDefault();
      field.current.focus();
      field.current.select();
    }
    if ((event.metaKey || event.ctrlKey) && [",", "s"].includes(event.key)) event.preventDefault();
  };
  const link = (item) => {
    const [key, icon, text] = item;
    const drive = managing && sharing.includes(item) ? selected.id : undefined;
    return html`<${Link} key=${key} class="place" href=${drive ? settingsUrl(drive, key) : address(key)}
      aria-current=${key === (detail ? "drives" : id) ? "page" : undefined} onClick=${(event) => {
        if (!isPlainClick(event)) return;
        event.preventDefault();
        go(key, drive);
      }}>
      <${Icon} name=${icon} /><span>${text}</span>
    <//>`;
  };

  return html`<dialog class="settings-window" aria-label="Settings" ref=${pane} onKeyDown=${keyDown}
    onCancel=${(event) => { event.preventDefault(); close(); }}
    onClick=${(event) => {
      if (event.target !== pane.current) return;
      const { left, top, right, bottom } = pane.current.getBoundingClientRect();
      if (event.clientX < left || event.clientX > right || event.clientY < top || event.clientY > bottom) close();
    }}>
    <nav class="settings-nav" aria-label="Settings">
      <div class="settings-title"><h1>Settings</h1></div>
      <${SettingsSearch} field=${field} personal=${personal} shared=${sharing} scope=${scope} managing=${managing} onPick=${pick}>
        ${personal.map(link)}
        ${scope && html`<div class="settings-scope"><h2>Sharing</h2>${!detail && html`<${Name}>${scope.name}<//>`}</div>${sharing.map(link)}`}
      <//>
    </nav>
    <${SettingsBack.Provider} value=${{ back }}>
      <main key=${section} class=${`view-${id}`} aria-label=${label} tabindex="-1">
        ${sharing.includes(active) ? html`<${Sharing} Page=${Page} ...${props} info=${selected} scoped=${Boolean(target)} />` : html`
          <${Bar}><${Nav}>${!detail && html`<${Title}>${label}<//>`}<//><//>
          <div class="settings"><div class="settings-body">
            ${missing && html`<p role="status" class="muted">That drive is no longer available.</p>`}
            <${Page} ...${props} profile=${profile} info=${selected} drives=${drives} close=${close} go=${go}
              driveList=${driveList} onManage=${(drive) => go("drive", drive)} />
          </div></div>`}
      </main>
    <//>
    <${IconButton} name="close" class="settings-close" label="Close Settings" onClick=${close} />
  </dialog>`;
}
