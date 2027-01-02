import { html, useEffect, useLayoutEffect, useRef, useState } from "../lib/html.js";
import { account, serverNow } from "../lib/api.js";
import { clients } from "../lib/clients.js";
import { navigate, urlFor } from "../lib/router.js";
import { Icon, Loading, Mark, openMenu } from "../lib/ui.js";
import { connectDialog, connections } from "./access.js";

const featured = clients.filter(({ id }) => ["claude", "codex", "cursor"].includes(id));
const others = clients.filter((client) => !featured.includes(client));
const dismissed = new Set();

export const welcomeURL = (drive) => urlFor("files", drive, "", { welcome: "1" });

export function canWelcome({ info, me }) {
  return info.role === "owner" && info.write && !info.draft && !info.prefix &&
    me.token.kind === "device" && !me.token.grants?.length;
}

function seen(key) {
  if (dismissed.has(key)) return true;
  try { return localStorage.getItem(key) === "1"; } catch { return false; }
}

// Decide on entry, before mounting the file browser. A later visit to Files,
// a deep link, or emptying an existing drive must not interrupt someone's work.
export function useFirstRun(store, initialDrive, route) {
  const { info, me } = store;
  const key = `bonito.welcome.${me.user.id}`;
  const root = urlFor("files", info.id);
  const allowed = canWelcome(store) && !route.settings && !route.hash;
  const replay = allowed && route.url === welcomeURL(info.id);
  const [state, setState] = useState(() => allowed && route.url === root && initialDrive === info.id &&
    info.seq === 0 && !seen(key) ? "checking" : "done");

  useEffect(() => {
    if (state !== "checking") return;
    // This optional check must never hold up access to the drive.
    const controller = new AbortController();
    const { signal } = controller;
    const fallback = setTimeout(() => {
      controller.abort();
      setState("done");
    }, 2500);
    account.tokens(signal).then((tokens) => {
      if (signal.aborted) return;
      const connected = connections(tokens, serverNow(), info.id)
        .some(({ kind }) => kind === "agent" || kind === "sandbox");
      setState(connected || store.seq || seen(key) ? "done" : "welcome");
    }, () => { if (!signal.aborted) setState("done"); });
    return () => {
      clearTimeout(fallback);
      controller.abort();
    };
  }, [state, store, info.id, key]);

  if (!replay) {
    if (!allowed || route.url !== root || state === "done") return;
    if (state === "checking") return html`<${Loading} label="Opening Bonito Drive" />`;
  }
  const finish = () => {
    dismissed.add(key);
    try { localStorage.setItem(key, "1"); } catch { /* Keep the choice for this visit. */ }
    setState("done");
    if (replay) navigate(root, { replace: true });
  };
  return html`<${Welcome} store=${store} finish=${finish} />`;
}

const pages = [
  ["Meet Bonito Drive", "A shared drive for you and your AI agents."],
  ["Pick up where you left off", "Save a plan with Claude Code. Open the same file in Codex tomorrow. Review or undo edits in Activity."],
  ["Connect an agent", "Choose what it can read or edit. You can also connect later in Agents and devices."],
];

function Handoff() {
  return html`<div class="welcome-scene" aria-hidden="true">
    <span class="welcome-app claude"></span>
    <div class="welcome-folder">
      <div class="welcome-paper"><i></i><i></i><i></i></div>
      <div class="welcome-front"><${Mark} /></div>
    </div>
    <span class="welcome-app codex"></span>
  </div>`;
}

function AgentChoices({ connect }) {
  const more = (event) => openMenu(event.currentTarget, others.map(({ id, name }) => ({
    label: name, onSelect: () => connect(id),
  })), { label: "More agents" });
  return html`<div class="welcome-clients">
    ${featured.map(({ id, name }) => html`<button key=${id} type="button" aria-haspopup="dialog" onClick=${() => connect(id)}>
      <span aria-hidden="true" class=${`welcome-app ${id}`}></span>${name}<${Icon} name="right" />
    </button>`)}
    <button type="button" aria-haspopup="menu" onClick=${more}>
      <span class="welcome-app"><${Icon} name="more" /></span>More agents<${Icon} name="down" />
    </button>
  </div>`;
}

function Welcome({ store, finish }) {
  const [step, setStep] = useState(0);
  const heading = useRef();
  const [title, copy] = pages[step];
  const last = step === pages.length - 1;
  useLayoutEffect(() => {
    document.title = step ? `${title} - Bonito Drive` : title;
    heading.current.focus({ preventScroll: true });
    heading.current.closest("main").scrollTop = 0;
  }, [step]);
  const connect = async (id) => {
    // Only the existing permission dialog can grant access. Cancel returns
    // to this choice, and Done opens Files without claiming a client is live.
    if (await connectDialog(store, id)) finish();
  };
  const keys = (event) => {
    if (event.defaultPrevented || event.repeat || event.isComposing || event.metaKey || event.ctrlKey || event.altKey) return;
    if (event.key === "Escape") finish();
    else if (event.key === "ArrowLeft" && step) setStep(step - 1);
    else if (event.key === "ArrowRight" && !last) setStep(step + 1);
    else return;
    event.preventDefault();
  };

  return html`<main class="welcome" aria-labelledby="welcome-heading" onKeyDown=${keys}>
    <div class="welcome-body">
      <header key=${step}>
        <h1 id="welcome-heading" tabindex="-1" ref=${heading}><span class="offscreen">${step + 1} of ${pages.length}. </span>${title}</h1>
        <p>${copy}</p>
      </header>
      <div class="welcome-art" key=${title}>
        ${step === 0 ? html`<div class="welcome-fish" aria-hidden="true"><${Mark} /><i></i><i></i><i></i></div>`
          : last ? html`<${AgentChoices} connect=${connect} />` : html`<${Handoff} />`}
      </div>
      <div class="welcome-actions">
        ${last ? html`<button type="button" onClick=${finish}>Open Files</button>`
          : html`<button type="button" onClick=${() => setStep(step + 1)}>Next</button>`}
        ${step > 0 && html`<button type="button" onClick=${() => setStep(step - 1)}>Back</button>`}
      </div>
      ${!last && html`<button type="button" class="welcome-skip" onClick=${finish}>Skip to Files</button>`}
    </div>
  </main>`;
}
