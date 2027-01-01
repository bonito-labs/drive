import { html, useCallback, useEffect, useLayoutEffect, useRef, useState } from "../lib/html.js";
import { account, isTransient, serverNow } from "../lib/api.js";
import { visibleName, when, whenExact } from "../lib/format.js";
import { DRIVE_VIEWS, Link, navigate, parse } from "../lib/router.js";
import { shellQuote } from "../lib/clients.js";
import { Button, Loading, Mark, Name, cause, useLoad } from "../lib/ui.js";
import { Paste } from "./people.js";

const CAN = { owner: "You can change files and who is in it.", editor: "You can change files.", viewer: "You can read files." };

const codeOf = (fragment = "") => fragment.split(".")[0];

const ASKED = "bonito.asked";

export const validAgentTicket = (value) => typeof value === "string" && /^[A-Za-z0-9_-]{26,128}$/.test(value);

// Only an agent consent request needs its fragment after a trip to a provider.
// Sign-in and invitation codes never belong in session storage.
function askedRoute({ view, url, hash }) {
  if (url === "/agent-access" && validAgentTicket(hash)) return `${url}#${hash}`;
  if (view === "device" || DRIVE_VIEWS.includes(view)) return url;
}

/** A sign-in link is a page of its own, so the page this tab asked for is kept until it is signed in. */
function keepAsked() {
  const route = parse(location);
  if (route.view === "signin") return;
  const url = askedRoute(route);
  try {
    if (url) sessionStorage.setItem(ASKED, url);
    else sessionStorage.removeItem(ASKED);
  } catch { /* private windows may refuse */ }
}

function takeAsked() {
  try {
    const url = sessionStorage.getItem(ASKED);
    sessionStorage.removeItem(ASKED);
    if (!url) return null;
    const target = new URL(url, location.origin);
    return target.origin === location.origin && askedRoute(parse(target)) === url ? url : null;
  } catch { return null; }
}

export function openAsked() {
  const asked = takeAsked();
  if (asked) navigate(asked, { replace: true });
}

/** A page for someone who is not inside a drive. */
export function Door({ title, children, compact = false }) {
  useEffect(() => { document.title = `${title} - Bonito Drive`; }, [title]);
  return html`<main class=${compact ? "door compact" : "door"}>
    <div class="door-body">
      <${Mark} />
      <h1>${title}</h1>
      ${children}
    </div>
  </main>`;
}

function signInChannel() {
  try { return new BroadcastChannel("bonito.signin"); } catch { return null; }
}

// The provider return only describes what happened. The session read decides
// whether to open the requested page or offer another sign-in.
export function takeManagedResult() {
  if (location.pathname !== "/") return;
  const query = new URLSearchParams(location.search);
  if (!query.has("signin_error") && query.get("signed_in") !== "managed") return;
  const error = query.get("signin_error");
  query.delete("signin_error");
  query.delete("signed_in");
  history.replaceState(history.state, "", `/${query.size ? `?${query}` : ""}${location.hash}`);
  if (error === null) return "success";
  return ["capacity", "closed", "cancelled"].includes(error) ? error : "managed";
}

const MANAGED_ERRORS = {
  cancelled: "Sign-in was cancelled. Try again when you’re ready.",
  capacity: "This server has reached its account limit. Sign in with an existing account or contact the server owner.",
  closed: "New accounts are paused. Sign in with an existing account or ask the operator for access.",
  managed: "Bonito couldn’t finish signing you in. Try again or use another sign-in method.",
  success: "Bonito couldn’t confirm your session. Allow cookies for this site and try again.",
};

function ManagedSignIn({ result }) {
  const [provider, setProvider] = useState(null);
  const [error, setError] = useState(MANAGED_ERRORS[result]);
  const [busy, setBusy] = useState(false);
  const [controller] = useState(() => new AbortController());
  useEffect(() => {
    account.managedStatus(controller.signal).then((state) => {
      if (controller.signal.aborted || state?.available !== true || typeof state.provider !== "string") return;
      const name = state.provider.trim();
      if (name) setProvider({ name, signup: state.signup === true && result !== "capacity" && result !== "closed" });
    }).catch(() => { /* Older or unreachable servers still support other ways to sign in. */ });
    // A return via the browser's Back button may restore this same document.
    const reset = () => setBusy(false);
    addEventListener("pageshow", reset);
    return () => {
      controller.abort();
      removeEventListener("pageshow", reset);
    };
  }, []);

  const start = async () => {
    if (busy) return;
    setBusy(true);
    setError("");
    try {
      const { url } = await account.startManaged(controller.signal);
      if (controller.signal.aborted) return;
      const target = new URL(url);
      if (target.protocol !== "https:" || target.username || target.password) throw new Error();
      location.assign(target.href);
    } catch (failure) {
      if (controller.signal.aborted) return;
      setBusy(false);
      if (failure?.status === 503) setError("The sign-in provider is unavailable. Try again or use another sign-in method.");
      else if (failure?.status === 429) setError("Too many sign-in attempts. Wait a moment and try again.");
      else setError(isTransient(failure) ? "Couldn’t reach the server. Check your connection and try again." : MANAGED_ERRORS.managed);
    }
  };

  if (!provider && !error) return null;
  return html`<div class="managed-signin">
    ${provider && html`<p id="managed-hint">${provider.signup
      ? "Your first sign-in creates a drive on this server. Return to your files from any device."
      : "Sign in with the account you already use for your drive on this server."}</p>`}
    ${error && html`<p class="field-error" role="alert">${error}</p>`}
    ${provider && html`<${Button} tone="primary" busy=${busy} aria-describedby="managed-hint" onClick=${start}>
      ${busy ? "Opening sign-in…" : html`Continue with <${Name}>${provider.name}<//>`}
    <//>`}
  </div>`;
}

const AGAIN = [1000, 2000, 4000, 8000, 16000];

/**
 * Reads when the person or the network comes back, and a few more times after a read that could not reach the server.
 * @param {(active: () => boolean) => Promise<boolean|void>} read answers true when it could not reach the server
 * @param {boolean} [lost] true when a read has just failed that way
 */
export function readOnReturn(read, lost = false) {
  let active = true;
  let reading = false;
  let woken = false;
  let tries = 0;
  let timer;
  const later = () => { if (tries < AGAIN.length) timer = setTimeout(run, AGAIN[tries++]); };
  const run = async () => {
    clearTimeout(timer);
    reading = true;
    do {
      woken = false;
      lost = await read(() => active);
      // A focus check may have started just before another tab signed in.
    } while (active && woken);
    reading = false;
    if (active && lost) later();
  };
  const wake = () => {
    tries = 0;
    if (reading) woken = true;
    else run();
  };
  const visible = () => document.visibilityState === "visible" && !reading && wake();
  const online = () => document.visibilityState === "visible" && wake();
  addEventListener("focus", visible);
  addEventListener("online", online);
  document.addEventListener("visibilitychange", visible);
  if (lost) later();
  return {
    wake,
    stop: () => {
      active = false;
      clearTimeout(timer);
      removeEventListener("focus", visible);
      removeEventListener("online", online);
      document.removeEventListener("visibilitychange", visible);
    },
  };
}

// A message from another tab is only a reason to check this browser's session.
function waitForSignIn(channel, onDone) {
  const { wake, stop } = readOnReturn(async (active) => {
    try {
      await account.me();
    } catch (error) {
      return isTransient(error);
    }
    if (active()) await onDone();
  });
  if (channel) channel.onmessage = wake;
  return () => {
    stop();
    if (channel) channel.onmessage = null;
  };
}

const SETUP_RETRIES = 2;
const SETUP_UNCONFIRMED = "Could not confirm whether setup finished. Try again — if the server started the claim, you can retry after 30 seconds.";

function canOfferSetup(code, ended) {
  if (code || ended) return false;
  const { view } = parse(location);
  return view !== "device" && view !== "join" && view !== "agent-access";
}

function isOwnerSession(me) {
  return Boolean(
    me?.user?.id
    && me.user.admin === true
    && me.token?.id
    && me.token.kind === "device"
    && !me.token.grants?.length,
  );
}

export function SignInView({ code, ended, managed, onDone: onSignedIn }) {
  const [state, setState] = useState({ busy: Boolean(code) });
  const offerSetup = canOfferSetup(code, ended);
  const [setupCheck, setSetupCheck] = useState(() => (offerSetup ? "checking" : "unavailable"));
  const [setupError, setSetupError] = useState(null);
  const [showLogin, setShowLogin] = useState(false);
  const [channel] = useState(signInChannel);
  const setupAbort = useRef();
  useEffect(() => () => channel?.close(), []);

  const checkSetup = useCallback((retrying = false) => {
    setupAbort.current?.abort();
    const controller = new AbortController();
    setupAbort.current = controller;
    setSetupError(null);
    setSetupCheck(retrying ? "retrying" : "checking");
    account.setupStatus(controller.signal, { retries: SETUP_RETRIES }).then(
      ({ available }) => {
        if (controller.signal.aborted) return;
        setSetupCheck(available ? "available" : "unavailable");
      },
      (error) => {
        if (controller.signal.aborted) return;
        setSetupError(error);
        setSetupCheck("error");
      },
    );
  }, []);

  useEffect(() => {
    if (!offerSetup) return;
    checkSetup(false);
    return () => setupAbort.current?.abort();
  }, [offerSetup, checkSetup]);

  const onDone = async () => {
    if (!managed) keepAsked();
    const loaded = onSignedIn();
    // Before the drives are here, or the last drive used would open first.
    openAsked();
    await loaded;
  };

  const signedIn = () => {
    channel?.postMessage("signed in");
    return onDone();
  };

  const finishSetup = async () => {
    takeAsked();
    channel?.postMessage("signed in");
    navigate("/", { replace: true });
    await onSignedIn({ setup: true });
  };

  const start = async (switchPerson = false, wasOut = false) => {
    setState({ busy: true });
    let me;
    try {
      if (!switchPerson) me = await currentUser();
      await account.signIn({ code: codeOf(code), as: me?.user.id });
      await signedIn();
    } catch (error) {
      // Anyone can send a link that signs this browser in as them, so it never replaces who is here unasked.
      if (me && error.code === "forbidden") setState({ me });
      // The link may have expired or been used elsewhere. A current sign-in does not tell us who used it.
      else if (me && wasOut && error.code === "not_found") setState({ confirm: me.user });
      else setState({ error, retry: isTransient(error), wasOut: wasOut || me === null });
    }
  };
  // Only when it first shows: signing in goes back to that page while this is still here.
  useLayoutEffect(() => { if (!code && !managed) keepAsked(); }, []);
  useEffect(() => {
    if (!code) return waitForSignIn(channel, onDone);
    // The code is a key, so it does not stay in the address bar or the history.
    history.replaceState(null, "", "/signin");
    start();
  }, [code]);

  if (state.busy) return html`<${Loading} label="Signing you in" />`;
  if (state.confirm) {
    const resume = async () => {
      setState({ busy: true });
      let current;
      try {
        current = await currentUser();
      } catch (error) {
        return setState({ confirm: state.confirm, error });
      }
      if (!current) return setState({ error: new Error("You are signed out. Open a new sign-in link.") });
      if (current.user.id !== state.confirm.id || current.user.name !== state.confirm.name) {
        return setState({ confirm: current.user });
      }
      await onDone();
    };
    const cancel = () => { takeAsked(); setState({ cancelled: true }); };
    return html`<${Door} title="This link was used or expired">
      <p>This browser is signed in as <strong><${Name}>${state.confirm.name}<//></strong>.</p>
      ${state.error && html`<p class="field-error" role="alert">${state.error.message}</p>`}
      <div class="actions">
        <${Button} tone="primary" onClick=${resume}>Continue as <${Name}>${state.confirm.name}<//><//>
        <${Button} onClick=${cancel}>Cancel<//>
      </div>
    <//>`;
  }
  if (state.cancelled) return html`<${Door} title="Sign-in link closed">
    <p>Open a new link to sign in as someone else, or close this tab.</p>
  <//>`;
  if (state.me) {
    const name = visibleName(state.me.user.name);
    return html`<${Door} title=${`You are signed in as ${name}`}>
      <p>This link switches accounts. Files you add after switching could go to the person who sent it.</p>
      <div class="actions">
        <${Button} tone="primary" onClick=${onDone}>Stay signed in as <${Name}>${name}<//><//>
        <${Button} onClick=${() => start(true)}>Switch to the other person<//>
      </div>
    <//>`;
  }
  if (offerSetup && setupCheck === "checking") return html`<${Loading} label="Opening Bonito Drive" />`;
  if (offerSetup && setupCheck === "available" && !showLogin) {
    return html`<${Door} title="Set up Bonito Drive">
      <p>Copy <code>BONITO_SETUP_CODE</code> from your host’s environment settings. On Render, open your service and choose <strong>Environment</strong>.</p>
      <p class="muted">You’ll sign in as the owner. Choose Connect an agent to start sharing files.</p>
      <${SetupForm} onDone=${finishSetup} />
      <p><button type="button" class="link" onClick=${() => setShowLogin(true)}>Already set up? Sign in instead</button></p>
    <//>`;
  }
  const setupRetry = offerSetup && (setupCheck === "error" || setupCheck === "retrying");
  return html`<${Door} title=${state.error ? "That did not sign you in" : ended ? "You are signed out" : "Sign in to Bonito Drive"}>
    ${state.error && html`<p class="field-error" role="alert">${state.retry ? cause(state.error) : state.error.message}</p>`}
    ${state.retry && html`<div class="actions"><${Button} tone="primary" onClick=${() => start(false, state.wasOut)}>Try again<//></div>`}
    ${!code && location.protocol === "https:" && html`<${ManagedSignIn} result=${managed} />`}
    <p>On a device where you're signed in, open <strong>Agents and devices</strong> and choose <strong>Sign in another browser</strong>. Open the link here.</p>
    <p class="muted">Signed in from a terminal? Run <code>bonito open</code>.</p>
    ${location.protocol === "https:" && html`<details>
      <summary>Lost access to your server?</summary>
      <p>On the server, run <code>bonito open --print</code>. On Render, open your service’s Shell and run <code>./bin/bonito open --print</code>.</p>
      <p>Open the private link here within five minutes. It works once. Run the command again for a fresh link.</p>
    </details>`}
    <${TokenForm} onDone=${signedIn} />
    ${offerSetup && setupCheck === "available" && html`<p><button type="button" class="link" onClick=${() => setShowLogin(false)}>Use a setup code instead</button></p>`}
    ${setupRetry && html`<div class="setup-retry" role="status">
      <span class="muted">${setupCheck === "retrying" ? "Checking whether setup is available…" : `Setting up a new server? Couldn’t check setup status. ${cause(setupError)}`}</span>
      <button type="button" class="link" disabled=${setupCheck === "retrying"} onClick=${() => checkSetup(true)}>Try again</button>
    </div>`}
  <//>`;
}

export function SetupForm({ onDone }) {
  const [setupCode, setSetupCode] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const field = useRef();
  const alive = useRef(true);
  useEffect(() => () => { alive.current = false; }, []);
  useLayoutEffect(() => { if (!busy) field.current?.focus(); }, [busy]);
  const submit = async (event) => {
    event.preventDefault();
    if (busy) return;
    const trimmed = setupCode.trim();
    if (!trimmed) {
      field.current?.focus();
      return setError("Enter the setup code first.");
    }
    setBusy(true);
    setError("");
    let problem;
    try {
      const answer = await account.setup(trimmed);
      if (answer?.ok !== true) throw new Error("Setup did not finish. Try again.");
    } catch (failure) {
      if (!alive.current) return;
      if (!isTransient(failure) && failure.status !== 409) {
        setError(failure.message);
        setBusy(false);
        return;
      }
      problem = isTransient(failure) ? SETUP_UNCONFIRMED : failure.message;
    }
    // This read confirms receipt of the provisional cookie. A lost response
    // can still succeed, and a browser blocking cookies can still retry.
    const me = await account.me(undefined, { quiet: true, retries: 0 }).catch(() => null);
    if (!alive.current) return;
    if (!isOwnerSession(me)) {
      setError(problem || "Couldn’t confirm your session. Allow cookies for this site, then try again in 30 seconds.");
      setBusy(false);
      return;
    }
    setSetupCode("");
    await onDone();
  };
  return html`<form onSubmit=${submit}>
    <label class="field"><span>Setup code</span>
      <input type="password" value=${setupCode} autocomplete="off" spellcheck=${false} aria-invalid=${Boolean(error)} aria-describedby=${error ? "setup-error" : undefined} ref=${field}
        onInput=${(event) => { setSetupCode(event.target.value); setError(""); }} /></label>
    ${error && html`<p id="setup-error" class="field-error" role="alert">${error}</p>`}
    <div class="actions"><${Button} type="submit" tone="primary" busy=${busy}>Claim drive<//></div>
  </form>`;
}

function TokenForm({ onDone }) {
  const [shown, setShown] = useState(false);
  const [token, setToken] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const field = useRef();
  useLayoutEffect(() => { if (!busy) field.current?.focus(); }, [shown, busy]);
  if (!shown) return html`<p><button type="button" class="link" onClick=${() => setShown(true)}>Use a token instead</button></p>`;
  const submit = async (event) => {
    event.preventDefault();
    if (!token.trim()) {
      field.current.focus();
      return setError("Paste a token first.");
    }
    setBusy(true);
    try {
      await account.signIn({ token: token.trim() });
      await onDone();
    } catch (failure) {
      setError(failure.message);
      setBusy(false);
    }
  };
  return html`<form onSubmit=${submit}>
    <label class="field"><span>Token</span>
      <input type="password" value=${token} autocomplete="off" spellcheck=${false} aria-invalid=${Boolean(error)} aria-describedby=${error ? "token-error" : undefined} ref=${field}
        onInput=${(event) => { setToken(event.target.value); setError(""); }} /></label>
    ${error && html`<p id="token-error" class="field-error" role="alert">${error}</p>`}
    <div class="actions"><${Button} type="submit" tone="primary" busy=${busy}>Sign in<//></div>
  </form>`;
}

async function currentUser() {
  try {
    return await account.me();
  } catch (error) {
    if (error.code === "unauthorized") return null;
    throw error;
  }
}

export function JoinView({ code, me, onDone }) {
  const secret = codeOf(code);
  const { data, error, reload } = useLoad(async () => {
    const [invite, signedIn] = await Promise.all([account.previewInvite(secret), me ?? currentUser()]);
    return { invite, me: signedIn };
  }, [secret]);
  const [name, setName] = useState("");
  const [failed, setFailed] = useState("");
  const [busy, setBusy] = useState(false);
  const form = useRef();
  useLayoutEffect(() => { if (failed && !busy) form.current?.querySelector("input, button").focus(); }, [busy]);

  if (error) {
    const spent = error.code === "not_found" || error.code === "invalid";
    return html`<${Door} title=${spent ? "This invite does not work" : "The invite did not open"}>
      <p role="alert">${cause(error)}</p>
      <div class="actions">
        ${!spent && html`<${Button} tone="primary" onClick=${reload}>Try again<//>`}
        <${Link} class="button" href="/">Go to Bonito Drive<//>
      </div>
    <//>`;
  }
  if (!data) return html`<${Loading} label="Opening the invite" />`;

  const { invite } = data;
  const person = me ?? data.me;
  const join = async (event) => {
    event.preventDefault();
    if (!person && !name.trim()) {
      form.current.querySelector("input").focus();
      return setFailed("Enter your name first.");
    }
    setBusy(true);
    setFailed("");
    try {
      const { drive } = await account.join(secret, person ? undefined : name.trim());
      await onDone(drive);
    } catch (failure) {
      setFailed(failure.message);
      setBusy(false);
    }
  };

  return html`<${Door} title=${`${visibleName(invite.by)} invites you to ${visibleName(invite.drive)}`}>
    <p>${CAN[invite.role]}</p>
    <form ref=${form} onSubmit=${join}>
      ${!person && html`<label class="field"><span>Your name</span>
        <input value=${name} autocomplete="name" maxlength="80" aria-invalid=${Boolean(failed)} aria-describedby=${failed ? "join-error" : undefined} onInput=${(event) => { setName(event.target.value); setFailed(""); }} /></label>`}
      ${failed && html`<p id="join-error" class="field-error" role="alert">${failed}</p>`}
      <div class="actions"><${Button} type="submit" tone="primary" busy=${busy}>${person ? html`Join as <${Name}>${person.user.name}<//>` : "Join"}<//></div>
    </form>
    <details class="invite-terminal">
      <summary>Join from a terminal</summary>
      <p class="muted">Run this command to use the drive as a folder.</p>
      <${Paste} text=${`bonito join ${shellQuote(`${location.origin}/join#${code}`)}`} label="Terminal command" />
    </details>
  <//>`;
}

/** The code is typed even when the link has one: a link from a stranger must not be one click from letting them in. */
export function DeviceView({ me }) {
  const [typed, setTyped] = useState("");
  const [asked, setAsked] = useState("");

  if (!me) return html`<${Loading} />`;
  if (asked) return html`<${Approval} code=${asked} me=${me} onAgain=${() => setAsked("")} onNew=${() => { setTyped(""); setAsked(""); }} />`;
  return html`<${Door} title="Let a computer in">
    <form onSubmit=${(event) => { event.preventDefault(); setAsked(typed.trim().toUpperCase()); }}>
      <label class="field"><span>The code its terminal shows</span>
        <input class="code-input" size="10" value=${typed} autocomplete="off" autocapitalize="characters" spellcheck=${false} onInput=${(event) => setTyped(event.target.value)} /></label>
      <div class="actions"><${Button} type="submit" tone="primary" disabled=${!typed.trim()}>Continue<//></div>
    </form>
  <//>`;
}

function Approval({ code, me, onAgain, onNew }) {
  const { data, error, reload } = useLoad(() => account.device(code), [code]);
  const [decided, setDecided] = useState(null);
  const [failed, setFailed] = useState("");
  const [unsure, setUnsure] = useState(false);
  const [gone, setGone] = useState(false);
  const [busy, setBusy] = useState(null);
  const home = html`<${Link} class="button" href="/">Go to your drives<//>`;

  if (error) {
    const none = error.code === "not_found";
    return html`<${Door} title=${none ? "No computer to let in" : "The request did not open"}>
      <p role="alert">${cause(error)}</p>
      <div class="actions">
        ${!none && html`<${Button} tone="primary" onClick=${reload}>Try again<//>`}
        <${Button} tone=${none ? "primary" : ""} onClick=${onAgain}>Type the code again<//>
        ${home}
      </div>
    <//>`;
  }
  if (!data) return html`<${Loading} />`;
  if (decided !== null) {
    return html`<${Door} title=${decided ? "The computer is in" : "Refused"}>
      <p role="status">${decided ? "Go back to its terminal; it finishes signing in by itself." : "Nothing was signed in, and there is nothing else to do."}</p>
      <div class="actions">${home}</div>
    <//>`;
  }
  if (busy === null && (gone || serverNow() >= Date.parse(data.expires))) {
    return html`<${Door} title="This computer is no longer waiting">
      <p role="alert">${unsure ? "The server may have your answer, or the request expired." : "The request expired or was already answered."}</p>
      <p>Its terminal shows whether it signed in. If it did not, run <code>bonito login</code> there for a new code.</p>
      ${unsure && html`<p>If it is in and should not be, remove it under <strong>Agents and devices</strong>.</p>`}
      <div class="actions"><${Button} tone="primary" onClick=${onNew}>Type a new code<//>${home}</div>
    <//>`;
  }

  const decide = async (approve) => {
    setBusy(approve);
    setFailed("");
    try {
      await account.decideDevice(code, approve);
      setDecided(approve);
    } catch (failure) {
      if (failure.code === "not_found") setGone(true);
      if (!(failure.status >= 400 && failure.status < 500)) setUnsure(true);
      setFailed(failure.message);
      setBusy(null);
    }
  };

  return html`<${Door} title="Let this computer in?">
    <p class="user-code">${code.toUpperCase()}</p>
    <dl class="facts">
      <dt>It says it is</dt><dd><${Name}>${data.label}<//></dd>
      <dt>Address</dt><dd><${Name}>${data.address}<//></dd>
      <dt>Asked</dt><dd title=${whenExact(data.created)}>${when(data.created, serverNow()).replace(/^now$/, "just now")}</dd>
    </dl>
    <p class="caution invite-caution">It will be signed in as <${Name}>${me.user.name}<//> and can do everything you can. If you did not just run <code>bonito login</code>, refuse.</p>
    ${failed && html`<p class="field-error" role="alert">${failed}${unsure && " The server may already have your answer."}</p>`}
    <div class="actions">
      <${Button} tone="primary" busy=${busy === true} disabled=${busy !== null} onClick=${() => decide(true)}>Let it in<//>
      <${Button} busy=${busy === false} disabled=${busy !== null} onClick=${() => decide(false)}>Refuse<//>
    </div>
  <//>`;
}
