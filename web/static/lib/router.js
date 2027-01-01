import { html, useEffect, useState } from "./html.js";

export const DRIVE_VIEWS = ["files", "search", "activity", "inbox", "trash", "conflicts", "people", "access", "drafts", "needs", "settings"];

const listeners = new Set();

function decode(part) {
  try {
    return decodeURIComponent(part);
  } catch {
    return part;
  }
}

/**
 * @param {{pathname: string, search: string, hash: string}} location
 * @returns {{view: string, drive: string, path: string, query: URLSearchParams, hash: string, url: string}}
 */
export function parse(location) {
  const [view = "", drive = "", ...rest] = location.pathname.split("/").slice(1).map(decode);
  return {
    view, drive, path: rest.filter(Boolean).join("/"), query: new URLSearchParams(location.search),
    hash: location.hash.slice(1), url: location.pathname + location.search,
  };
}

/**
 * @param {string} view one of DRIVE_VIEWS
 * @param {string} drive id
 * @param {string} [path]
 * @param {Record<string, string|number|undefined>} [query]
 */
export function urlFor(view, drive, path = "", query = {}) {
  const parts = [view, drive, ...(path ? path.split("/") : [])].map(encodeURIComponent);
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries(query)) if (value !== undefined && value !== "") params.set(key, String(value));
  const search = params.toString();
  return `/${parts.join("/")}${search ? `?${search}` : ""}`;
}

const announce = () => listeners.forEach((listener) => listener());

/* Every entry of the browser's history gets a number, so that the page knows what Back and Forward lead to,
   and a list can be found again where it was left. */

let at = 0;
let end = 0;

function arrive() {
  const known = history.state?.at;
  if (Number.isInteger(known)) at = known;
  else {
    at = end = at + 1;
    history.replaceState({ at }, "");
  }
}

if (globalThis.history) {
  at = history.state?.at ?? 0;
  end = Math.max(at, Number(stored()) || 0);
  const { editID, settings, activityWho } = history.state ?? {};
  history.replaceState({ at, editID, settings, activityWho }, "");
  history.scrollRestoration = "manual";
  addEventListener("popstate", () => { arrive(); announce(); });
}

function stored() {
  try { return sessionStorage.getItem("bonito.end"); } catch { return null; }
}

function storeEnd() {
  try { sessionStorage.setItem("bonito.end", String(end)); } catch { /* private windows may refuse */ }
}

/** @returns {{back: boolean, forward: boolean, at: number}} */
export const place = () => ({ back: at > 0, forward: at < end, at });

// Settings is one step in browser history. Keep the open file's visit, selection
// and editor identity intact, even when moving between several sections.
export const settingsUrl = (drive, section) => drive ? urlFor("settings", drive, section === "index" ? "" : section)
  : urlFor("settings", "", "", { section });

export function openSettings(section = "index") {
  const state = history.state;
  if (!state?.settings) end = at + 1;
  history[state?.settings ? "replaceState" : "pushState"]({ ...state, settings: section }, "");
  if (!state?.settings) storeEnd();
  announce();
}

/** @param {string} url @param {{replace?: boolean, visit?: boolean|string, editID?: string, activityWho?: string}} [options] visit marks a page that `leave` goes back from and can identify that visit */
export function navigate(url, { replace = false, visit = replace && history.state?.visit, editID, activityWho } = {}) {
  const settings = history.state?.settings;
  if (url === location.pathname + location.search) {
    if (settings && !replace) history.back();
    else if (activityWho !== undefined && activityWho !== (history.state?.activityWho ?? "")) {
      history.replaceState({ ...history.state, activityWho }, "");
      announce();
    }
    return;
  }
  if (!replace) end = ++at;
  history[replace || settings ? "replaceState" : "pushState"]({ at, visit, editID, activityWho }, "", url);
  storeEnd();
  announce();
}

/** Ends a visit: back to where it began, or to `url` when the page was opened directly. */
export const leave = (url) => (history.state?.visit ? history.back() : navigate(url, { replace: true, editID: history.state?.editID }));

export function useRoute() {
  const current = () => ({ ...parse(location), settings: history.state?.settings, activityWho: history.state?.activityWho });
  const [route, setRoute] = useState(current);
  useEffect(() => {
    const update = () => setRoute(current());
    listeners.add(update);
    return () => listeners.delete(update);
  }, []);
  return route;
}

/** True for a click that should stay in this page rather than open a tab or save. */
export const isPlainClick = (event) =>
  event.button === 0 && !event.defaultPrevented && !(event.metaKey || event.ctrlKey || event.shiftKey || event.altKey);

/** An ordinary link that the app handles without loading a page. */
export function Link({ href, children, onClick, tabindex = 0, ...rest }) {
  // Some WebKit ports skip links in keyboard navigation without an explicit tab stop.
  return html`<a href=${href} tabindex=${tabindex} ...${rest} onClick=${(event) => {
    onClick?.(event);
    if (!isPlainClick(event)) return;
    event.preventDefault();
    navigate(href);
  }}>${children}</a>`;
}
