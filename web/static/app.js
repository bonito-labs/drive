import { Component, html, render, useEffect, useLayoutEffect, useMemo, useState } from "./lib/html.js";
import { followAccent } from "./lib/accent.js";
import { clearClaimed, firstDrive, markClaimed, rememberDrive } from "./lib/account.js";
import { account, isTransient, onForbidden, onSignedOut } from "./lib/api.js";
import { checkName } from "./lib/ops.js";
import { startPage, usePreference } from "./lib/preferences.js";
import { clearRecent, rememberOpened } from "./lib/recent.js";
import { DRIVE_VIEWS, Link, navigate, openSettings, parse, place, settingsUrl, urlFor, useRoute } from "./lib/router.js";
import { DriveSession, Store, StoreProvider, useEntry, useNotice, useStore } from "./lib/store.js";
import { Needs } from "./lib/needs.js";
import { Bar, Crumbs, Nav, PlainSidebar, Sidebar, WindowStrip, inApp } from "./lib/page.js";
import { Button, Empty, Loading, Name, ask, cause, closeOverlays, undoLast } from "./lib/ui.js";
import { NeedsView, useNeeds, useNeedsElsewhere } from "./views/needs.js";
import { InboxView } from "./views/inbox.js";
import { UploadPanel } from "./views/uploads.js";
import { FolderView } from "./views/files.js";
import { FileView } from "./views/file.js";
import { findInVisit, SearchView } from "./views/search.js";
import { ActivityView, folderOf } from "./views/activity.js";
import { TrashView } from "./views/trash.js";
import { Settings } from "./views/settings.js";
import { AgentAccessView } from "./views/agent-access.js";
import { useFirstRun } from "./views/welcome.js";
import { DeviceView, JoinView, SignInView, openAsked, readOnReturn, takeManagedResult } from "./views/signin.js";

const VIEWS = { search: SearchView, activity: ActivityView, inbox: InboxView, trash: TrashView, needs: NeedsView };
// Addresses of earlier versions, which links in messages may still have.
const MOVED = { conflicts: "needs", drafts: "needs" };
const ROLE_CHECK = 15_000;

function App() {
  const route = useRoute();
  const [session, setSession] = useState({ loading: true });
  const [claimed, setClaimed] = useState(false);
  const [welcomed, setWelcomed] = useState(false);
  const [access] = useState(() => new DriveSession((next) => {
    const managed = (next.me || next.signedOut) && takeManagedResult();
    if (next.me && (location.pathname === "/signin" || managed === "success")) openAsked();
    setSession(next.signedOut && managed ? { ...next, managed } : next);
  }, closeOverlays));
  const load = () => access.load();
  const finishSignIn = (result) => {
    if (result?.setup) {
      setClaimed(true);
      setWelcomed(false);
    }
    return load();
  };
  useLayoutEffect(() => {
    if (claimed && session.me) markClaimed(session.me);
  }, [claimed, session.me?.user?.id, session.me?.token?.id]);
  useEffect(() => {
    let channel;
    try { channel = new BroadcastChannel("bonito.signin"); } catch { /* focus also checks */ }
    onSignedOut((explicit) => {
      if (explicit) channel?.postMessage("signed out");
      clearClaimed();
      setClaimed(false);
      setWelcomed(false);
      if (!access.uploads) return;
      access.close();
      queueMicrotask(closeOverlays);
      setSession({ signedOut: true, ended: !explicit });
    });
    onForbidden(load);
    // A one-use link signs in first, and loads after that.
    if (route.view !== "signin" || !route.hash) load();

    // The stream signals role changes in the open drive. Check the others too,
    // including a sign-in from a different tab while this one was hidden.
    const check = (event) => {
      const notified = event?.type === "message";
      if (!notified && document.visibilityState !== "visible") return;
      return access.load({ background: true, notified });
    };
    if (channel) channel.onmessage = check;
    const timer = setInterval(check, ROLE_CHECK);
    addEventListener("focus", check);
    addEventListener("bonito-access", check);
    return () => {
      channel?.close();
      access.close();
      clearInterval(timer);
      removeEventListener("focus", check);
      removeEventListener("bonito-access", check);
    };
  }, []);

  const lost = isTransient(session.error);
  useEffect(() => {
    if (lost) return readOnReturn(() => load().then(() => true), true).stop;
  }, [lost]);

  if (route.view === "signin" && route.hash) return html`<${SignInView} code=${route.hash} onDone=${async () => { navigate("/", { replace: true }); await load(); }} />`;
  if (route.view === "join") return html`<${JoinView} code=${route.hash} me=${session.me} onDone=${async (drive) => { await load(); navigate(urlFor("files", drive.id), { replace: true }); }} />`;
  if (session.loading) return html`<${Loading} label="Opening Bonito Drive" />`;
  if (session.error) {
    return html`<main class="plain-page"><${Empty} icon="drive" title="Bonito Drive did not open" action=${html`<${Button} tone="primary" onClick=${() => { setSession({ loading: true }); load(); }}>Try again<//>`}>${cause(session.error)}<//></main>`;
  }
  if (session.signedOut) return html`<${SignInView} ended=${session.ended} managed=${session.managed} onDone=${finishSignIn} />`;
  if (route.view === "agent-access") return html`<${AgentAccessView} ticket=${route.url === "/agent-access" ? route.hash : ""} me=${session.me} drives=${session.drives} />`;
  if (route.view === "device") return html`<${DeviceView} me=${session.me} />`;
  const renamed = (user) => setSession((old) => old.me === session.me && user.id === old.me.user.id
    ? { ...old, me: { ...old.me, user } } : old);
  return html`<${Main} route=${route} session=${session} uploads=${access.uploads} onDrives=${load} onUser=${renamed}
    claimed=${claimed} welcome=${claimed && !welcomed} onWelcomeShown=${() => setWelcomed(true)} />`;
}

function Main({ route, session, uploads, onDrives, onUser, claimed, welcome, onWelcomeShown }) {
  const { me, drives } = session;
  // Creating a drive from an existing session should open it directly.
  const [initialDrive] = useState(() => drives.length === 1 ? drives[0].id : null);
  const info = drives.find((drive) => drive.id === route.drive);
  const first = !route.drive && firstDrive(me.user, drives);

  // Another page can open as soon as this drive appears.
  useLayoutEffect(() => {
    if (info) return rememberDrive(me.user, info.id);
    if (first) navigate(route.view === "settings" ? settingsUrl(first.id, route.query.get("section") || "index") : urlFor(claimed || route.view ? "files" : startPage(), first.id), { replace: true });
  }, [info?.id, first?.id, me.user.id, claimed]);

  // The server lets an administrator, or someone who can change files in some drive, make one.
  const onCreate = me.user.admin || drives.some((drive) => drive.write) ? () => createDrive(onDrives) : undefined;
  if (!info) {
    if (first) return html`<${Loading} />`;
    const direct = route.view === "settings";
    const section = direct ? route.path || route.query.get("section") || "index" : route.settings;
    return html`<div class="app outside" inert=${Boolean(section)} aria-hidden=${Boolean(section)}><${PlainSidebar} me=${me} drives=${drives} /><main>
      ${!drives.length ? html`<${Empty} icon="drive" title="You have no drives yet" action=${onCreate && html`<${Button} tone="primary" onClick=${onCreate}>Create a drive<//>`}>
        A drive is a folder you share with people and agents. ${onCreate ? "Create one, or ask someone" : "Ask a drive's owner"} for an invite link.<//>`
        : html`<${Empty} icon="drive" title="You cannot open this drive" action=${html`<${Link} class="button primary" href="/">Go to your drives<//>`}>
          It was deleted, or you are not a member. Ask its owner to invite you.<//>`}
    </main></div>
    ${section && html`<${Settings} section=${section} direct=${direct} me=${me} drives=${drives} uploads=${uploads}
      onDrives=${onDrives} onUser=${onUser} onCreate=${onCreate} />`}`;
  }
  return html`<${DriveApp} key=${`${uploads.owner}/${info.id}`} uploads=${uploads} info=${info} me=${me} drives=${drives} route=${route} onCreate=${onCreate} onDrives=${onDrives} onUser=${onUser}
    initialDrive=${initialDrive} welcome=${welcome} onWelcomeShown=${onWelcomeShown} />`;
}

async function createDrive(onDrives) {
  const made = await ask({
    title: "Create a drive", text: "Everyone you invite can see all files in this drive.",
    input: { label: "Name", value: "", check: checkName }, action: "Create drive", run: (name) => account.createDrive(name),
  });
  if (!made) return;
  await onDrives();
  navigate(urlFor("files", made.id));
}

function DriveApp({ info, me, drives, uploads, route, onCreate, onDrives, onUser, initialDrive, welcome, onWelcomeShown }) {
  const store = useMemo(() => new Store(info, me, uploads), []);
  useLayoutEffect(() => uploads.activate(info.id, info.name), [uploads, info.id, info.name]);
  const [state, setState] = useState("live");
  const [folder, setFolder] = useState("");
  const recent = usePreference("recent");
  useLayoutEffect(() => { if (!recent) clearRecent(store); }, [recent]);
  useEffect(() => {
    let stop, timer;
    const follow = () => {
      // The new list leaves this drive out when it is gone, which takes this view away.
      stop = store.start(async () => {
        await onDrives();
        timer = setTimeout(follow, 5000);
      });
    };
    follow();
    const forget = store.onState(setState);
    return () => {
      clearTimeout(timer);
      stop();
      forget();
    };
  }, []);
  store.info = info;
  store.me = me;
  const notice = useNotice(me);
  const needs = useNeeds(store, route);
  const elsewhere = useNeedsElsewhere(drives, info.id, me.user.id);
  const intro = useFirstRun(store, initialDrive, route);
  if (intro) return intro;
  const asked = MOVED[route.view] ?? route.view;
  const direct = asked === "settings" || asked === "people" || asked === "access";
  const section = direct ? (asked === "settings" ? route.path || "index" : asked) : route.settings;
  const view = !direct && DRIVE_VIEWS.includes(asked) ? asked : "files";
  const View = VIEWS[view];
  // A bookmarked section opens above the root of the requested drive.
  const workspace = direct ? { ...route, view, url: urlFor(view, info.id), path: "", query: new URLSearchParams() } : route;

  return html`<${StoreProvider} value=${store}><${Needs.Provider} value=${needs}>
    <div class="app" inert=${Boolean(section)} aria-hidden=${Boolean(section)}>
      <${Sidebar} view=${view} route=${workspace} folder=${folder} drives=${drives} needs=${needs.count} elsewhere=${elsewhere} trouble=${state === "reconnecting" ? "Reconnecting…" : notice} onCreate=${onCreate}>
        <${UploadPanel} />
      <//>
      <main class=${`view-${view}`}>
        <${Guard} key=${`${view}/${view === "files" ? `${place().at}/` : ""}${view === "needs" ? "" : workspace.path}`}>
          ${View ? html`<${View} route=${workspace} />` : html`<${FilesRoute} route=${workspace} setFolder=${setFolder} recent=${recent} welcome=${welcome} onWelcomeShown=${onWelcomeShown} />`}
        <//>
      </main>
    </div>
    ${section && html`<${Settings} section=${section} direct=${direct} info=${info} me=${me} drives=${drives} uploads=${uploads}
      onUser=${onUser} onCreate=${onCreate} onDrives=${onDrives} />`}
  <//><//>`;
}

/** Shows a way out when a view breaks, rather than a blank page. */
class Guard extends Component {
  constructor() {
    super();
    this.state = { error: null };
  }

  componentDidCatch(error) {
    console.error(error);
    this.setState({ error });
  }

  render({ children }, { error }) {
    if (!error) return children;
    return html`<${Empty} icon="text" title="This page stopped working" action=${html`<${Button} tone="primary" onClick=${() => location.reload()}>Reload the page<//>`}>Your files are safe on the server.<//>`;
  }
}

function FilesRoute({ route, setFolder, recent, welcome, onWelcomeShown }) {
  return route.path ? html`<${PathView} route=${route} setFolder=${setFolder} recent=${recent} />` : html`<${FolderView} path="" welcome=${welcome} onWelcomeShown=${onWelcomeShown} />`;
}

function PathView({ route, setFolder, recent }) {
  const store = useStore();
  // A direct editor can record its ID after loading. Only a new visit should resolve it again.
  // A copied Activity link can follow either a live file or a particular version.
  const editID = useMemo(() => history.state?.editID || route.query.get("id") || undefined, [route]);
  const { entry, error, loading, reload, moved } = useEntry(store, route.path, editID);
  useLayoutEffect(() => {
    if (error) document.title = `${route.path.split("/").at(-1)} - Bonito Drive`;
  }, [error, route.path]);
  useLayoutEffect(() => {
    if (!entry || entry.deleted) return;
    setFolder(entry.kind === "folder" ? entry.path : folderOf(entry.path));
    return () => setFolder("");
  }, [entry?.kind, entry?.path, entry?.deleted]);
  useLayoutEffect(() => {
    if (recent && entry && !entry.deleted && !route.query.has("v")) rememberOpened(store, entry);
  }, [entry?.id, entry?.deleted, route.query.has("v"), recent]);
  useEffect(() => {
    if (!route.settings && entry && !entry.deleted && entry.path !== route.path && (editID || entry.kind === "file")) {
      navigate(urlFor("files", store.info.id, entry.path, Object.fromEntries(route.query)), { replace: true, editID });
    }
  }, [entry?.path, route.settings]);
  const bar = html`<${Bar}><${Nav}><${Crumbs} path=${route.path} /><//><//>`;
  if (error) {
    const missing = error.code === "not_found";
    const parent = route.path.split("/").slice(0, -1).join("/");
    return html`${bar}<${Empty} icon=${missing ? "search" : "text"} title=${missing ? "There is nothing here" : "This did not open"} action=${html`
      ${missing ? html`<${Link} class="button" href=${urlFor("files", store.info.id, parent)}>Go to the folder<//><${Link} class="button" href=${urlFor("trash", store.info.id)}>Look in the trash<//>`
        : html`<${Button} onClick=${reload}>Try again<//>`}`}>
      ${missing ? html`<${Name}>${route.path.split("/").at(-1)}<//> may have been renamed, moved or deleted.` : cause(error)}<//>`;
  }
  // A folder chosen by ID must not list whatever took its old path.
  const moving = editID && entry?.kind === "folder" && entry.path !== route.path;
  if (loading || !entry || moving) return html`${bar}<${Loading} label="Opening" />`;
  if (entry.kind === "folder") return html`<${FolderView} path=${route.path} entry=${entry} moved=${moved} />`;
  return html`<${FileView} entry=${entry} version=${Number(route.query.get("v")) || undefined} find=${findInVisit(store, entry)} full />`;
}

/**
 * A row, a button or a whole page can go away while it has the focus, which leaves a keyboard or a
 * screen reader at the top of nothing. The dialog it was in gets the focus, and otherwise the page.
 */
function keepFocus() {
  let held = [];
  addEventListener("focusin", (event) => { held = event.composedPath().filter((node) => node instanceof Element); });
  new MutationObserver(() => {
    const [element] = held;
    if (!element || (element.isConnected && !element.disabled)) return;
    if (document.activeElement !== document.body && document.activeElement !== element) return;
    const place = held.find((node) => node.isConnected && node.matches("dialog")) ?? document.querySelector("main:not([inert], [inert] *)");
    if (!place) return;
    if (!place.hasAttribute("tabindex")) place.tabIndex = -1;
    place.focus({ preventScroll: true });
  }).observe(document.body, { subtree: true, childList: true, attributeFilter: ["disabled"] });
}

/** Keys that work everywhere, and a look that says when the window is not the one in front. */
function followWindow() {
  const root = document.documentElement;
  root.classList.toggle("in-app", inApp);
  const front = () => root.classList.toggle("behind", !document.hasFocus());
  addEventListener("focus", front);
  addEventListener("blur", front);
  addEventListener("keydown", () => root.classList.add("keyed"), { once: true, capture: true });
  // A browser opens a file that is dropped where nothing takes it, in place of the console.
  for (const type of ["dragover", "drop"]) addEventListener(type, (event) => {
    if (event.defaultPrevented || !event.dataTransfer?.types.includes("Files")) return;
    event.preventDefault();
    event.dataTransfer.dropEffect = "none";
  });
  const hasOverlay = () => document.querySelector('dialog[open]:not(.settings-window), dialog.look, [role="menu"]');
  const canOpenSettings = () => document.querySelector(".account") && !document.querySelector(".settings-window") && !hasOverlay();
  // Let the Mac menu use the same popup without navigating away from a draft.
  if (inApp) addEventListener("bonito-settings", (event) => {
    const [, section, drive] = event.detail.split("/");
    if (!["settings", "people", "access"].includes(section) || !drive) return;
    event.preventDefault();
    const target = section === "settings" ? "index" : `${section}/${drive}`;
    if (canOpenSettings()) return openSettings(target);
    // Keep a frontmost confirmation intact. Sharing commands can change the
    // section of an open popup, including one reached through a bookmark.
    if (section === "settings" || hasOverlay() || !document.querySelector(".settings-window[open]")) return;
    if (history.state?.settings) openSettings(target);
    else navigate(settingsUrl(parse(location).drive, target), { replace: true });
  });
  addEventListener("keydown", (event) => {
    const settings = event.key === "," && (event.metaKey || event.ctrlKey) && !event.shiftKey;
    const help = event.key === "?" && !event.metaKey && !event.ctrlKey && !event.target.closest?.("input, textarea, select, [contenteditable]");
    if ((!settings && !help) || event.altKey || event.isComposing || event.repeat || !canOpenSettings()) return;
    event.preventDefault();
    event.stopPropagation();
    openSettings(help ? "shortcuts" : "index");
  }, true);
  addEventListener("keydown", (event) => {
    if (!(event.metaKey || event.ctrlKey) || event.altKey || event.shiftKey) return;
    if (event.key === "z" && !event.target.closest?.("input, textarea, [contenteditable]")) undoLast();
    else if (inApp && event.key === "[") history.back();
    else if (inApp && event.key === "]") history.forward();
    else return;
    event.preventDefault();
  });
}

keepFocus();
followAccent();
followWindow();
render(html`<${App} /><${WindowStrip} />`, document.getElementById("app"));
document.getElementById("opening")?.remove();
