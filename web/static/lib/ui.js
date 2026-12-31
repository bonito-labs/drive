import { h, html, render, useEffect, useLayoutEffect, useRef, useState } from "./html.js";
import { visibleName } from "./format.js";
import { dismissHint, hintEvents, position } from "./floating.js";
import { ICONS } from "../vendor/icons/lucide-static.js";

export const Mark = () => html`<svg class="mark" viewBox="0 0 32 32" aria-hidden="true"><rect width="32" height="32" rx="7" /><path fill="currentColor" fill-rule="evenodd" d="M32 6v20.5c-12 0-21-3.3-23.200-7.200-.6-1 1-.6 1.100-1.300C10 17.200 8 17.900 8 16.900 9.200 11.600 20 6 32 6ZM17.500 13.700a1.700 1.700 0 1 0 0 3.400 1.700 1.700 0 0 0 0-3.400Z" /></svg>`;

export function Icon({ name, kind }) {
  return html`<svg class="icon" data-kind=${kind} viewBox="0 0 24 24" width="16" height="16" aria-hidden="true">
    ${ICONS[name].map(([tag, attributes]) => h(tag, attributes))}
  </svg>`;
}

/** @param {{tone?: "primary"|"quiet"|"danger", busy?: boolean}} props */
export function Button({ tone = "", busy = false, children, class: extra = "", ...rest }) {
  return html`<button type="button" class=${`button ${tone} ${extra}`} ...${rest} aria-busy=${busy} disabled=${busy || rest.disabled}>${children}</button>`;
}

export function Select({ children, ...props }) {
  return html`<span class="preference-select">
    <select class="select" ...${props}>${children}</select>
    <${Icon} name="down" />
  </span>`;
}

export function IconButton({ name, label, class: extra = "", ...rest }) {
  const ref = useRef();
  useLayoutEffect(() => {
    const button = ref.current;
    return () => dismissHint(button);
  }, [label, rest.disabled, rest["aria-disabled"]]);
  return html`<button type="button" ref=${ref} class=${`icon-button ${extra}`} aria-label=${label} ...${hintEvents} ...${rest}><${Icon} name=${name} /></button>`;
}

/** Hostile names go through here, so hidden characters cannot disguise them. */
export function Name({ children }) {
  return html`<bdi>${visibleName(String(children))}</bdi>`;
}

const isAgent = (actor) => actor.kind === "agent" || actor.kind === "sandbox" || (!actor.kind && Boolean(actor.session));

/** @returns {{agent: boolean, name: string, owner: string}} owner is the person an agent works for */
export function describeActor(actor, me) {
  const mine = actor.user && actor.user === me?.user.id;
  // Someone may be called "You".
  const person = mine ? "You" : /^\W*you\W*$/i.test(actor.name ?? "") ? `${actor.name} (someone else)` : actor.name || "Someone";
  if (!isAgent(actor)) return { agent: false, name: person, owner: "" };
  return { agent: true, name: actor.label || `${mine ? "Your" : `${person}'s`} agent`, owner: mine ? "you" : person };
}

/** Who made a change. An agent also says for whom, when there is room. */
export function Actor({ actor, me, full = false }) {
  const { agent, name, owner } = describeActor(actor, me);
  return html`<span class="actor" title=${visibleName([name, agent ? `for ${owner}` : actor.label].filter(Boolean).join(", "))}>
    <${Name}>${name}<//>${agent && full && owner !== "you" && html` <span class="muted">for <${Name}>${owner}<//></span>`}</span>`;
}

/** The first letters of someone's name. CSS draws them, so the name is read once. */
export function Avatar({ name }) {
  const words = visibleName(name).match(/[\p{L}\p{N}]+/gu) ?? [];
  const letters = [words[0], words.length > 1 && words.at(-1)].filter(Boolean).map((word) => [...word][0]).join("");
  return html`<span class="avatar" aria-hidden="true" data-initials=${letters.toUpperCase()}></span>`;
}

export function Notice({ tone = "", children, action }) {
  return html`<div class=${`notice ${tone}`} role=${tone === "error" ? "alert" : "status"}><div>${children}</div>${action}</div>`;
}

/** An empty or failed screen: what is going on, and what to do about it. */
export function Empty({ title, children, action, icon, role }) {
  return html`<div class="empty" role=${role}>${icon && html`<span class="empty-icon"><${Icon} name=${icon} /></span>`}<h2>${title}</h2>${children && html`<p>${children}</p>`}${action && html`<div class="actions">${action}</div>`}</div>`;
}

const Spinner = () => html`<svg class="spinner" viewBox="0 0 16 16" aria-hidden="true">
  ${[1, .25, .35, .45, .55, .65, .75, .85].map((opacity, i) => html`<path d="M8 1.5V4" opacity=${opacity} transform=${`rotate(${i * 45} 8 8)`} />`)}</svg>`;

export function Loading({ label = "Loading" }) {
  const [shown, setShown] = useState(false);
  useEffect(() => {
    const timer = setTimeout(() => setShown(true), 250);
    return () => clearTimeout(timer);
  }, []);
  return html`<div class="loading" role="status">${shown && html`<${Spinner} /><span>${label}</span>`}</div>`;
}

/** Runs an async function when deps change. The answer to an outdated call is dropped. */
export function useLoad(load, deps) {
  const [state, setState] = useState({ loading: true });
  const [turn, setTurn] = useState(0);
  useEffect(() => {
    const controller = new AbortController();
    setState((old) => ({ ...old, loading: true, error: undefined }));
    load(controller.signal).then(
      (data) => controller.signal.aborted || setState({ data, loading: false }),
      (error) => controller.signal.aborted || setState({ error, loading: false }),
    );
    return () => controller.abort();
  }, [...deps, turn]);
  return { ...state, reload: () => setTurn((n) => n + 1), setData: (data) => setState({ data, loading: false }) };
}

const OPENING = 600;

/** True for the first moments of a page with several texts, so that a slower one above cannot push the others about. */
export function useOpening(there = true) {
  const [opening, setOpening] = useState(true);
  useLayoutEffect(() => {
    setOpening(true);
    const timer = setTimeout(() => setOpening(false), OPENING);
    return () => clearTimeout(timer);
  }, [there]);
  return opening;
}

/* Menus, dialogs and toasts share a host. A native modal makes the rest of the
   page inert, so its secondary actions must live inside it while it's open. */

const overlays = { menu: null, dialogs: [], toasts: [] };
let nextID = 1;
const redraw = () => render(html`<${Overlays} ...${overlays} />`, document.getElementById("overlays"));

export function hostOverlays(modal) {
  const host = document.getElementById("overlays");
  const parent = host.parentElement;
  modal.append(host);
  return () => {
    // Browser Back can dismiss the whole surface during a confirmation.
    // Keep toasts and Undo history that belong to the underlying drive.
    if (overlays.menu) closeMenu(false);
    for (const dialog of overlays.dialogs) dialog.close();
    parent.append(host);
  };
}

export function dismissToast(id) {
  overlays.toasts = overlays.toasts.filter((toast) => toast.id !== id);
  redraw();
}

/**
 * @param {string} text
 * @param {{action?: string, onAction?: () => void, tone?: "error",
 *   onChanges?: (drive: string, changes: object[]) => string|null|undefined}} [options]
 *   onChanges updates an Undo message, returns null to retire it, or undefined to leave it alone.
 */
export function toast(text, { action, onAction, tone, onChanges } = {}) {
  const id = nextID++;
  const item = { id, text, action, onAction, tone, onChanges };
  if (action === "Undo") item.onAction = undoable(() => { dismissToast(id); return onAction(); }, item);
  overlays.toasts = [...overlays.toasts.slice(-1), item];
  redraw();
  setTimeout(() => dismissToast(id), tone === "error" || action ? 10000 : 5000);
  return id;
}

const undos = [];

/** Lets Command-Z take back what was just done. @returns {() => any} does it once, from wherever it is asked first */
export function undoable(run, item) {
  const once = () => {
    const i = undos.indexOf(undo);
    if (i < 0) return;
    undos.splice(i, 1);
    return run();
  };
  const undo = { once, item };
  undos.push(undo);
  if (undos.length > 50) undos.shift();
  return once;
}

export const undoLast = () => undos.at(-1)?.once();

/** A toast may already have gone away while Command-Z is still available. */
export function updateUndos(drive, changes) {
  for (let i = undos.length - 1; i >= 0; i--) {
    const { item } = undos[i];
    const text = item?.onChanges?.(drive, changes);
    if (text === undefined) continue;
    if (text === null) undos.splice(i, 1);
    if (!overlays.toasts.includes(item)) continue;
    if (text === null) dismissToast(item.id);
    else { item.text = text; redraw(); }
  }
}

/** What went wrong, next to a Try again button that already says the rest. */
export const cause = (error) => error.message.replace(/(?:,? (?:then|and) try again| Try again(?: in a moment)?)\.$/, ".").replace(/\.\.$/, ".");

/** What went wrong, for the person at this page. */
export const reason = (error) => (error?.code === "stale" ? "It changed just now. Review the changes and try again." : error?.message || "Couldn’t complete the request. Try again.");

export const toastError = (error) => error?.name !== "AbortError" && toast(reason(error), { tone: "error" });

export function menuBounds(anchor) {
  if (!(anchor instanceof Element)) {
    const point = new DOMRect(anchor.x, anchor.y, 0, 0);
    return { reference: { getBoundingClientRect: () => point }, gap: 2 };
  }
  dismissHint(anchor);
  // A row action can disappear as soon as focus enters the menu.
  const box = anchor.getBoundingClientRect();
  return { reference: {
    contextElement: anchor,
    getBoundingClientRect: () => anchor.getClientRects().length ? anchor.getBoundingClientRect() : box,
  } };
}

/**
 * Opens a menu under a button, or at a point.
 * @param {Element|{x: number, y: number}} anchor
 * @param {({label: string, icon?: string, keys?: string, danger?: boolean, disabled?: boolean, checked?: boolean, onSelect?: () => void}|null|false)[]} items
 *   null separates groups
 * @param {{label?: string, header?: any}} options
 */
export function openMenu(anchor, items, { label, header } = {}) {
  overlays.menu = {
    id: nextID++, items: tidy(items), label, header, ...menuBounds(anchor),
    back: document.activeElement,
  };
  redraw();
}

/** No separator at the top, at the end, or beside another. */
const tidy = (items) => items.filter((item) => item !== false && item !== undefined)
  .filter((item, i, all) => item || (i > 0 && i < all.length - 1 && all[i - 1]));

function closeMenu(refocus = true) {
  const { back } = overlays.menu ?? {};
  overlays.menu = null;
  redraw();
  if (refocus) back?.focus?.();
}

export function Menu({ items, reference, gap, label, header, trigger, close = closeMenu }) {
  const ref = useRef();
  useLayoutEffect(() => {
    const el = ref.current;
    return position(reference, el, {
      gap,
      onShow: () => el.querySelector("[role^=menuitem]:not([aria-disabled=true])")?.focus({ preventScroll: true }),
    });
  }, []);
  useLayoutEffect(() => {
    const button = reference.contextElement;
    if (trigger || !button?.matches("[aria-haspopup=menu]")) return;
    button.setAttribute("aria-expanded", "true");
    return () => button.removeAttribute("aria-expanded");
  }, []);
  useEffect(() => {
    const outside = (event) => ref.current?.contains(event.target) || trigger?.contains(event.target) || close(false);
    const away = () => close(false);
    addEventListener("pointerdown", outside, true);
    addEventListener("popstate", away);
    return () => {
      removeEventListener("pointerdown", outside, true);
      removeEventListener("popstate", away);
    };
  }, []);
  const onKeyDown = (event) => {
    const all = [...ref.current.querySelectorAll("[role^=menuitem]:not([aria-disabled=true])")];
    const at = all.indexOf(document.activeElement);
    const go = { ArrowDown: at + 1, ArrowUp: at - 1 + all.length, Home: 0, End: all.length - 1 }[event.key];
    event.stopPropagation();
    if (go !== undefined) all[go % all.length]?.focus();
    else if (event.key === "Escape" || event.key === "Tab") close();
    else if (event.key.length === 1 && event.key !== " ") {
      const match = [...all.slice(at + 1), ...all].find((el) => el.textContent.trim().toLowerCase().startsWith(event.key.toLowerCase()));
      match?.focus();
      return;
    } else return;
    event.preventDefault();
  };
  const checks = items.some((item) => item?.checked !== undefined);
  return html`<div class="menu" role="menu" aria-label=${label} ref=${ref} onKeyDown=${onKeyDown} onContextMenu=${(event) => event.preventDefault()}>
    ${header}
    ${items.map((item) => !item ? html`<hr />` : html`<button type="button"
      role=${item.checked === undefined ? "menuitem" : "menuitemradio"} aria-checked=${item.checked}
      aria-disabled=${Boolean(item.disabled)} tabindex="-1" class=${item.danger ? "danger" : ""}
      onPointerMove=${(event) => item.disabled || event.currentTarget.focus({ preventScroll: true })}
      onClick=${() => {
        if (item.disabled) return;
        close();
        item.onSelect?.();
      }}>
      ${item.icon ? html`<${Icon} name=${item.icon} />` : checks && html`<span class="menu-check">${item.checked && html`<${Icon} name="check" />`}</span>`}
      <${Name}>${item.label}<//>${item.keys && html`<kbd>${item.keys}</kbd>`}
    </button>`)}
  </div>`;
}

/**
 * Opens a dialog and answers what it was closed with, or null when dismissed.
 * @template T
 * @param {(props: {close: (value?: T|null) => void}) => any} body
 * @param {{label: string, wide?: boolean}} options
 * @returns {Promise<T|null>}
 */
export function openDialog(body, { label, wide = false }) {
  return new Promise((resolve) => {
    const id = nextID++;
    const back = document.activeElement;
    const close = (value = null) => {
      if (!overlays.dialogs.some((dialog) => dialog.id === id)) return;
      overlays.dialogs = overlays.dialogs.filter((dialog) => dialog.id !== id);
      redraw();
      back?.focus?.();
      resolve(value);
    };
    overlays.dialogs = [...overlays.dialogs, { id, body, label, wide, close }];
    redraw();
  });
}

function Dialog({ body: Body, label, wide, close }) {
  const ref = useRef();
  useLayoutEffect(() => {
    ref.current.showModal();
    ref.current.querySelector("[autofocus]")?.focus();
  }, []);
  return html`<dialog ref=${ref} class=${wide ? "wide" : ""} aria-label=${label}
    onCancel=${(event) => { event.preventDefault(); close(); }}
    onKeyDown=${(event) => event.stopPropagation()}
    onPointerDown=${(event) => event.target === ref.current && close()}>
    <div class="dialog-body"><${Body} close=${close} /></div>
  </dialog>`;
}

/**
 * Asks for a yes, or for a line of text when `input` is given.
 * @param {{title: string, text?: any, more?: any, action: string, danger?: boolean, cancel?: string,
 *   input?: {label: string, value?: string, select?: number, check?: (value: string) => string|null},
 *   run?: (value: string) => Promise<any>}} options `run` keeps the dialog open until it succeeds and shows its error
 * @returns {Promise<any>} true, the text, or what run answered. null when cancelled
 */
export function ask({ title, text, more, action, danger, cancel = "Cancel", input, run }) {
  return openDialog(({ close }) => {
    const [value, setValue] = useState(input?.value ?? "");
    const [error, setError] = useState("");
    const [busy, setBusy] = useState(false);
    const field = useRef();
    useLayoutEffect(() => {
      // The dialog opens after this effect, and Safari drops a selection made before that.
      queueMicrotask(() => { field.current?.focus(); field.current?.setSelectionRange(0, input.select ?? field.current.value.length); });
    }, []);
    const submit = async (event) => {
      event.preventDefault();
      const answer = value.trim();
      const wrong = input?.check?.(answer);
      if (wrong) {
        setError(wrong);
        field.current?.focus();
        return;
      }
      if (!run) return close(input ? answer : true);
      setBusy(true);
      try {
        close((await run(answer)) ?? true);
      } catch (failure) {
        setError(reason(failure));
        setBusy(false);
        field.current?.focus();
      }
    };
    return html`<form onSubmit=${submit}>
      <h2>${title}</h2>
      ${text && html`<p>${text}</p>`}
      ${more && html`<p>${more}</p>`}
      ${input && html`<label class="field"><span>${input.label}</span>
        <input ref=${field} value=${value} aria-invalid=${Boolean(error)} aria-describedby=${error ? "ask-error" : undefined} autocomplete="off" spellcheck=${false}
          onInput=${(event) => { setValue(event.target.value); setError(""); }} /></label>`}
      ${error && html`<p id="ask-error" class="field-error" role="alert">${error}</p>`}
      <div class="actions">
        <${Button} autofocus=${danger && !input} onClick=${() => close()}>${cancel}<//>
        <${Button} type="submit" tone=${danger ? "danger" : "primary"} busy=${busy} autofocus=${!danger && !input}>${action}<//>
      </div>
    </form>`;
  }, { label: title });
}

function Overlays({ menu, dialogs, toasts }) {
  return html`
    ${dialogs.map((dialog) => html`<${Dialog} key=${dialog.id} ...${dialog} />`)}
    ${menu && html`<${Menu} key=${menu.id} ...${menu} />`}
    <div class="toasts" aria-live="polite">${toasts.map((item) => html`<div key=${item.id} class=${`toast ${item.tone ?? ""}`}>
      <span>${item.text}</span>
      ${item.action && html`<button type="button" onClick=${() => { dismissToast(item.id); item.onAction(); }}>${item.action}</button>`}
      <${IconButton} name="close" label="Dismiss" onClick=${() => dismissToast(item.id)} />
    </div>`)}</div>`;
}

/** Takes everything off the screen that belonged to someone who is now signed out. */
export function closeOverlays() {
  undos.length = 0;
  overlays.menu = null;
  overlays.toasts = [];
  for (const dialog of overlays.dialogs) dialog.close();
  redraw();
}

/** Copies text, also on plain http where the clipboard API is missing. */
export async function copyText(text) {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    const area = document.createElement("textarea");
    area.value = text;
    area.className = "offscreen";
    (Array.from(document.querySelectorAll("dialog[open]")).at(-1) ?? document.body).append(area);
    area.select();
    const done = document.execCommand("copy");
    area.remove();
    return done;
  }
}

export function CopyButton({ text, label = "Copy", ...rest }) {
  const [state, setState] = useState("");
  return html`<${Button} ...${rest} onClick=${async () => {
    setState((await copyText(text)) ? "Copied" : "Select the text and copy it");
    setTimeout(() => setState(""), 2000);
  }}><span aria-live="polite">${state || label}</span><//>`;
}
