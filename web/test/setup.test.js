import { afterEach, beforeEach, test } from "node:test";
import assert from "node:assert/strict";
import { page, send, settle, waitForView } from "./dom.js";

function memoryStorage() {
  const data = new Map();
  return {
    getItem: (key) => data.get(key) ?? null,
    setItem: (key, value) => void data.set(key, String(value)),
    removeItem: (key) => void data.delete(key),
    dump: () => Object.fromEntries(data.entries()),
    clear: () => data.clear(),
  };
}

let sessionStore;
let localStore;
let historyCalls = [];
let locationState = { origin: "https://drive.example.com", host: "drive.example.com", pathname: "/", search: "", hash: "" };
let calls;
let replies;
let logs;
let originalConsole;

globalThis.addEventListener = () => {};
globalThis.removeEventListener = () => {};
globalThis.BroadcastChannel = undefined;
globalThis.sessionStorage = memoryStorage();
globalThis.localStorage = memoryStorage();
globalThis.location = { origin: "https://drive.example.com", host: "drive.example.com", pathname: "/", search: "", hash: "" };
globalThis.history = {
  state: {},
  scrollRestoration: "auto",
  replaceState(state, _title, url) {
    historyCalls.push({ method: "replaceState", state, url });
    this.state = state;
    if (url !== undefined) applyUrl(url);
  },
  pushState(state, _title, url) {
    historyCalls.push({ method: "pushState", state, url });
    this.state = state;
    if (url !== undefined) applyUrl(url);
  },
};

function applyUrl(url) {
  const parsed = new URL(url, locationState.origin);
  locationState.pathname = parsed.pathname;
  locationState.search = parsed.search;
  locationState.hash = parsed.hash;
}

const json = (body, status = 200) => new Response(JSON.stringify(body), { status });

const { h, render } = await import("../static/lib/html.js");
const { configure, onSignedOut } = await import("../static/lib/api.js");
const { clearClaimed, isClaimed, markClaimed, AccountButton } = await import("../static/lib/account.js");
const { SignInView, openAsked, takeManagedResult } = await import("../static/views/signin.js");

configure({ sleep: async () => {} });

let body;

beforeEach(() => {
  body = page();
  globalThis.document.title = "";
  globalThis.document.visibilityState = "hidden";
  sessionStore = memoryStorage();
  localStore = memoryStorage();
  globalThis.sessionStorage = sessionStore;
  globalThis.localStorage = localStore;
  locationState = { origin: "https://drive.example.com", host: "drive.example.com", pathname: "/", search: "", hash: "", href: "https://drive.example.com/" };
  globalThis.location = locationState;
  historyCalls = [];
  globalThis.history.state = { at: 0 };
  calls = [];
  replies = [];
  logs = [];
  originalConsole = { log: console.log, warn: console.warn, error: console.error, info: console.info };
  for (const level of Object.keys(originalConsole)) {
    console[level] = (...args) => logs.push(args.join(" "));
  }
  globalThis.fetch = async (url, init) => {
    calls.push({ url, ...init });
    const next = replies.shift();
    if (!next) return json({ available: false });
    return typeof next === "function" ? next(url, init) : next;
  };
});

afterEach(() => {
  render(null, body);
  clearClaimed();
  onSignedOut(null);
  Object.assign(console, originalConsole);
});

const heading = () => body.querySelector("h1")?.textContent;
const buttonByText = (text) => body.all.find((el) => el.localName === "button" && el.textContent === text);
const passwordInput = () => body.all.find((el) => el.localName === "input" && el.attributes.type === "password");
const form = () => body.querySelector("form");
const alertText = () => body.all.find((el) => el.attributes?.role === "alert")?.textContent;
const statusText = () => body.all.find((el) => el.attributes?.role === "status")?.textContent;

const OWNER_ME = {
  user: { id: "u-owner", name: "Owner", admin: true },
  token: { id: "t-owner", kind: "device" },
  server: {},
};

function leakedCode(secret) {
  return JSON.stringify([locationState, historyCalls, globalThis.history.state, sessionStore.dump(), localStore.dump(), logs]).includes(secret);
}

const managedStatus = (signup) => json({ available: true, signup, provider: "Work ID" });
const managedButton = () => buttonByText("Continue with Work ID");

test("provider sign-in starts once, through the console API, and opens the HTTPS provider in this tab", async () => {
  const assigned = [];
  locationState.protocol = "https:";
  locationState.assign = (url) => assigned.push(url);
  locationState.pathname = "/files/drive/bookmarked";
  const url = "https://accounts.example.com/authorize?state=opaque-proof";
  replies = [json({ available: false }), managedStatus(true), json({ url })];
  render(h(SignInView, { onDone: async () => {} }), body);
  await waitForView(managedButton);
  assert.match(body.textContent, /first sign-in creates a drive/);
  assert.ok(buttonByText("Use a token instead"));
  assert.equal(calls[1].url, "/signin/managed");
  assert.equal(calls[1].method, "GET");
  assert.equal(assigned.length, 0);
  await send(managedButton(), "click");
  assert.equal(calls[2].url, "/signin/managed/start");
  assert.equal(calls[2].method, "POST");
  assert.equal(calls[2].headers["Bonito-Console"], "1");
  assert.equal(calls[2].body, "{}");
  assert.equal(calls[2].credentials, "same-origin");
  assert.deepEqual(assigned, [url]);
  assert.equal(sessionStore.getItem("bonito.asked"), "/files/drive/bookmarked");
  assert.equal(leakedCode("opaque-proof"), false);
});

test("a delayed sign-in response cannot navigate after another sign-in method finished", async () => {
  const assigned = [];
  let finish;
  locationState.protocol = "https:";
  locationState.assign = (url) => assigned.push(url);
  replies = [json({ available: false }), managedStatus(true), new Promise((resolve) => { finish = resolve; })];
  render(h(SignInView, { onDone: async () => {} }), body);
  await waitForView(managedButton);
  await send(managedButton(), "click");
  const pending = buttonByText("Opening sign-in…");
  assert.equal(pending.attributes["aria-busy"], "true");
  await send(pending, "click");
  assert.equal(calls.filter((c) => c.url === "/signin/managed/start").length, 1);
  render(null, body);
  assert.equal(calls[2].signal.aborted, true);
  finish(json({ url: "https://accounts.example.com/authorize" }));
  await settle();
  assert.deepEqual(assigned, []);
});

test("optional provider discovery fails quietly, without retrying or ending a session", async () => {
  let signedOut = 0;
  onSignedOut(() => signedOut++);
  locationState.protocol = "https:";
  for (const response of [
    json({ available: false }),
    json({ available: true, provider: " " }),
    new Response("Older server", { status: 404 }),
    new Response("No session", { status: 401 }),
    () => { throw new TypeError("offline"); },
  ]) {
    render(null, body);
    calls = [];
    replies = [json({ available: false }), response];
    render(h(SignInView, { onDone: async () => {} }), body);
    await waitForView(() => calls.length >= 2);
    await settle();
    assert.deepEqual(calls.map((c) => c.url), ["/v1/setup", "/signin/managed"]);
    assert.equal(body.querySelector(".managed-signin"), null);
    assert.equal(alertText(), undefined);
    assert.ok(buttonByText("Use a token instead"));
  }
  assert.equal(signedOut, 0);
});

test("returning users can retry a failed provider start without opening an invalid URL", async () => {
  locationState.protocol = "https:";
  const assigned = [];
  locationState.assign = (url) => assigned.push(url);
  replies = [
    json({ available: false }), managedStatus(false),
    json({ url: "http://accounts.example.com" }), json({ url: "https://user@accounts.example.com" }),
    json({}, 503), json({}, 429),
    () => { throw new TypeError("offline"); }, json({ url: "https://accounts.example.com/start" }),
  ];
  render(h(SignInView, { onDone: async () => {} }), body);
  await waitForView(managedButton);
  assert.match(body.textContent, /account you already use/);
  assert.doesNotMatch(body.textContent, /creates a drive/);
  for (const reason of [/couldn’t finish/i, /couldn’t finish/i, /provider is unavailable/i, /too many sign-in attempts/i, /check your connection/i]) {
    await send(managedButton(), "click");
    assert.match(alertText(), reason);
    assert.deepEqual(assigned, []);
  }
  await send(managedButton(), "click");
  assert.deepEqual(assigned, ["https://accounts.example.com/start"]);
});

test("a provider return removes only the callback parameters and never echoes raw errors", async () => {
  locationState.protocol = "https:";
  for (const [query, message] of [
    ["signin_error=managed", /couldn’t finish/i],
    ["signin_error=untrusted-data", /couldn’t finish/i],
    ["signin_error=capacity", /account limit/i],
    ["signin_error=closed", /new accounts are paused/i],
    ["signin_error=cancelled", /cancelled/i],
    ["signed_in=managed", /allow cookies/i],
  ]) {
    render(null, body);
    locationState.search = `?keep=1&${query}`;
    locationState.hash = "#section";
    sessionStore.setItem("bonito.asked", "/device");
    const managed = takeManagedResult();
    assert.equal(locationState.search, "?keep=1");
    assert.equal(locationState.hash, "#section");
    assert.deepEqual(history.state, { at: 0 });
    assert.equal(takeManagedResult(), undefined);
    replies = [json({ available: false }), managedStatus(true)];
    render(h(SignInView, { managed, onDone: async () => {} }), body);
    await waitForView(managedButton);
    assert.match(alertText(), message);
    assert.doesNotMatch(body.textContent, /untrusted-data/);
    assert.equal(sessionStore.getItem("bonito.asked"), "/device");
    if (managed === "capacity" || managed === "closed") assert.doesNotMatch(body.textContent, /creates a drive/);
  }
});

test("a provider trip can resume an agent consent request once and only on its original path", async () => {
  const ticket = "a-valid_agent-request-ticket-1234";
  const consent = `/agent-access#${ticket}`;
  locationState.protocol = "https:";
  applyUrl(consent);
  replies = [managedStatus(true)];
  render(h(SignInView, { onDone: async () => {} }), body);
  await waitForView(managedButton);
  assert.deepEqual(calls.map((c) => c.url), ["/signin/managed"]);
  assert.equal(sessionStore.getItem("bonito.asked"), consent);
  render(null, body);
  applyUrl("/?signed_in=managed");
  assert.equal(takeManagedResult(), "success");
  openAsked();
  assert.equal(locationState.pathname + locationState.hash, consent);
  assert.equal(sessionStore.getItem("bonito.asked"), null);
  applyUrl("/");
  for (const invalid of [
    `//other.example.com${consent}`, `https://other.example.com${consent}`,
    `/agent-access?unexpected=1#${ticket}`, "/agent-access#short", `${consent}/extra`,
    `/signin#${ticket}`, `/join#${ticket}`, `/files/drive#${ticket}`,
  ]) {
    sessionStore.setItem("bonito.asked", invalid);
    openAsked();
    assert.equal(locationState.pathname + locationState.hash, "/");
    assert.equal(sessionStore.getItem("bonito.asked"), null);
  }
});

test("SignInView shows setup as primary when available and keeps returning-user login accessible", async () => {
  replies = [() => json({ available: true })];
  render(h(SignInView, { onDone: async () => {} }), body);
  // Preact applies the title in a passive effect after the first render.
  await waitForView(() => globalThis.document.title === "Set up Bonito Drive - Bonito Drive");

  assert.equal(calls.length, 1);
  assert.equal(calls[0].url, "/v1/setup");
  assert.equal(calls[0].method, "GET");
  assert.equal(heading(), "Set up Bonito Drive");
  assert.equal(globalThis.document.title, "Set up Bonito Drive - Bonito Drive");
  assert.match(body.textContent, /connect an agent/i);
  assert.match(body.textContent, /BONITO_SETUP_CODE/);
  assert.match(body.textContent, /On Render, open your service and choose Environment/);
  assert.doesNotMatch(body.textContent, /shown by your server/i);

  const input = passwordInput();
  assert.ok(input);
  assert.equal(input.attributes.type, "password");
  assert.equal(input.attributes.autocomplete, "off");
  assert.equal(globalThis.document.activeElement, input);
  assert.ok(buttonByText("Claim drive"));

  const switchToLogin = buttonByText("Already set up? Sign in instead");
  assert.ok(switchToLogin);
  await send(switchToLogin, "click");
  assert.equal(heading(), "Sign in to Bonito Drive");
  assert.match(body.textContent, /Agents and devices/);
  assert.match(body.textContent, /bonito open/);
  assert.ok(buttonByText("Use a token instead"));

  const switchBack = buttonByText("Use a setup code instead");
  assert.ok(switchBack);
  await send(switchBack, "click");
  assert.equal(heading(), "Set up Bonito Drive");
  assert.equal(globalThis.document.activeElement, passwordInput());
});

test("SignInView falls back silently to normal sign-in when setup is unavailable or 404", async () => {
  for (const reply of [() => json({ available: false }), () => new Response("nope", { status: 404 })]) {
    render(null, body);
    calls = [];
    replies = [reply];
    render(h(SignInView, { onDone: async () => {} }), body);
    await waitForView(() => buttonByText("Use a token instead"));
    assert.equal(calls.length, 1);
    assert.equal(calls[0].url, "/v1/setup");
    assert.equal(heading(), "Sign in to Bonito Drive");
    assert.equal(buttonByText("Claim drive"), undefined);
    assert.equal(buttonByText("Use a setup code instead"), undefined);
    assert.equal(statusText(), undefined);
    assert.equal(buttonByText("Try again"), undefined);
    assert.ok(buttonByText("Use a token instead"));
  }
});

test("SignInView retries transient GET /v1/setup failures, then offers manual retry without blocking sign-in", async () => {
  replies = [
    () => new Response("err", { status: 503 }),
    () => { throw new TypeError("fetch failed"); },
    () => new Response("err", { status: 504 }),
    () => json({ available: true }),
  ];
  render(h(SignInView, { onDone: async () => {} }), body);
  await waitForView(() => buttonByText("Try again"));

  assert.equal(calls.filter((c) => c.url === "/v1/setup").length, 3);
  assert.equal(heading(), "Sign in to Bonito Drive");
  assert.ok(buttonByText("Use a token instead"));
  assert.match(statusText() ?? "", /Couldn’t check setup status/i);
  const retry = buttonByText("Try again");
  assert.ok(retry);

  await send(retry, "click");
  await waitForView(passwordInput);
  assert.equal(calls.filter((c) => c.url === "/v1/setup").length, 4);
  assert.equal(heading(), "Set up Bonito Drive");
  assert.ok(buttonByText("Claim drive"));
});

test("SignInView offers manual retry on non-transient 500 without auto-retry and clears silently when later unavailable", async () => {
  replies = [
    () => new Response("err", { status: 500 }),
    () => json({ available: false }),
  ];
  render(h(SignInView, { onDone: async () => {} }), body);
  await waitForView(() => buttonByText("Try again"));

  assert.equal(calls.filter((c) => c.url === "/v1/setup").length, 1);
  assert.equal(heading(), "Sign in to Bonito Drive");
  assert.ok(buttonByText("Use a token instead"));
  const retry = buttonByText("Try again");
  assert.ok(retry);

  await send(retry, "click");
  await waitForView(() => !buttonByText("Try again"));
  assert.equal(calls.filter((c) => c.url === "/v1/setup").length, 2);
  assert.equal(heading(), "Sign in to Bonito Drive");
  assert.equal(statusText(), undefined);
  assert.equal(buttonByText("Try again"), undefined);
});

test("SignInView skips setup check on device, ended, and one-use sign-in link routes", async () => {
  locationState.pathname = "/device";
  render(h(SignInView, { onDone: async () => {} }), body);
  await settle();
  assert.equal(calls.length, 0);
  assert.equal(heading(), "Sign in to Bonito Drive");

  render(null, body);
  locationState.pathname = "/";
  render(h(SignInView, { ended: true, onDone: async () => {} }), body);
  await settle();
  assert.equal(calls.length, 0);
  assert.equal(heading(), "You are signed out");

  render(null, body);
  locationState.pathname = "/signin";
  locationState.hash = "#one-time-link";
  replies = [() => json({ error: { code: "unauthorized", message: "No." } }, 401), () => json({ error: { code: "not_found", message: "Link expired." } }, 404)];
  render(h(SignInView, { code: "one-time-link", onDone: async () => {} }), body);
  await waitForView(heading);
  assert.ok(calls.every((call) => call.url !== "/v1/setup"));
  assert.equal(heading(), "That did not sign you in");
});

test("setup validates empty input and reports Bonito errors with accessible focus without leaking code", async () => {
  const secret = "claim-secret-4821";
  replies = [
    () => json({ available: true }),
    () => json({ error: { code: "unauthorized", message: "That setup code is not valid." } }, 401),
  ];
  render(h(SignInView, { onDone: async () => {} }), body);
  await waitForView(passwordInput);

  await send(form(), "submit");
  let input = passwordInput();
  assert.equal(calls.length, 1);
  assert.equal(alertText(), "Enter the setup code first.");
  assert.equal(input.attributes["aria-invalid"], "true");
  assert.equal(input.attributes["aria-describedby"], "setup-error");
  assert.equal(globalThis.document.activeElement, input);

  await send(input, "input", { target: { value: secret } });
  assert.equal(alertText(), undefined);

  await send(form(), "submit");
  input = passwordInput();
  assert.equal(calls.length, 2);
  assert.equal(calls[1].url, "/v1/setup");
  assert.equal(calls[1].method, "POST");
  assert.equal(calls[1].body, JSON.stringify({ code: secret }));
  assert.equal(alertText(), "That setup code is not valid.");
  assert.ok(calls.every((call) => call.url !== "/v1/me"));
  assert.equal(input.attributes["aria-invalid"], "true");
  assert.equal(input.attributes["aria-describedby"], "setup-error");
  assert.equal(globalThis.document.activeElement, input);
  assert.equal(leakedCode(secret), false);
});

test("successful setup clears the code, drops stale asked route, navigates home, and invokes onDone({ setup: true })", async () => {
  const secret = "owner-code-9917";
  const doneArgs = [];
  locationState.pathname = "/signin";
  sessionStore.setItem("bonito.asked", "/device");
  replies = [
    () => json({ available: true }),
    () => json({ ok: true }),
    () => json(OWNER_ME),
  ];
  render(h(SignInView, { onDone: async (arg) => void doneArgs.push(arg) }), body);
  await waitForView(passwordInput);

  await send(passwordInput(), "input", { target: { value: secret } });
  assert.equal(passwordInput().attributes.value, secret);
  await send(form(), "submit");

  assert.equal(calls[1].url, "/v1/setup");
  assert.equal(calls[1].method, "POST");
  assert.equal(calls[1].credentials, "same-origin");
  assert.equal(calls[1].body, JSON.stringify({ code: secret }));
  assert.equal(passwordInput().attributes.value, "");
  assert.equal(sessionStore.getItem("bonito.asked"), null);
  assert.equal(locationState.pathname, "/");
  assert.deepEqual(doneArgs, [{ setup: true }]);
  assert.equal(leakedCode(secret), false);
});

test("blocked cookies leave the claim form usable with recovery advice", async () => {
  const done = [];
  replies = [json({ available: true }), json({ ok: true }), json({ error: { code: "unauthorized" } }, 401)];
  render(h(SignInView, { onDone: async (arg) => done.push(arg) }), body);
  await waitForView(passwordInput);
  await send(passwordInput(), "input", { target: { value: "private-setup" } });
  await send(form(), "submit");
  await waitForView(() => alertText()?.includes("cookies"));
  assert.equal(done.length, 0);
  assert.equal(globalThis.document.activeElement, passwordInput());
  assert.equal(leakedCode("private-setup"), false);
});

test("setup rejects a 200 response that does not confirm { ok: true }", async () => {
  const doneArgs = [];
  replies = [
    () => json({ available: true }),
    () => json({ ok: false }),
  ];
  render(h(SignInView, { onDone: async (arg) => void doneArgs.push(arg) }), body);
  await waitForView(passwordInput);

  await send(passwordInput(), "input", { target: { value: "some-code" } });
  await send(form(), "submit");

  assert.equal(alertText(), "Setup did not finish. Try again.");
  assert.deepEqual(doneArgs, []);
  assert.equal(leakedCode("some-code"), false);
});

test("setup conflict checks account.me quietly and keeps error visible when no owner session exists", async () => {
  let signedOut = 0;
  onSignedOut(() => signedOut++);
  replies = [
    () => json({ available: true }),
    () => json({ error: { code: "conflict", message: "Bonito Drive has already been set up." } }, 409),
    () => json({ error: { code: "unauthorized", message: "No session." } }, 401),
  ];
  render(h(SignInView, { onDone: async () => {} }), body);
  await waitForView(passwordInput);

  await send(passwordInput(), "input", { target: { value: "already-used" } });
  await send(form(), "submit");

  assert.equal(calls[2].url, "/v1/me");
  assert.equal(signedOut, 0);
  assert.equal(alertText(), "Bonito Drive has already been set up.");
  assert.ok(buttonByText("Already set up? Sign in instead"));
  await send(buttonByText("Already set up? Sign in instead"), "click");
  assert.equal(heading(), "Sign in to Bonito Drive");
  assert.equal(leakedCode("already-used"), false);
});

test("dropped POST /v1/setup response recovers a genuine authenticated owner session via quiet account.me", async () => {
  const secret = "dropped-reply-owner-7319";
  const doneArgs = [];
  replies = [
    () => json({ available: true }),
    () => { throw new TypeError("network reset"); },
    () => json(OWNER_ME),
  ];
  render(h(SignInView, { onDone: async (arg) => void doneArgs.push(arg) }), body);
  await waitForView(passwordInput);

  await send(passwordInput(), "input", { target: { value: secret } });
  await send(form(), "submit");

  assert.equal(calls[1].url, "/v1/setup");
  assert.equal(calls[2].url, "/v1/me");
  assert.equal(passwordInput().attributes.value, "");
  assert.deepEqual(doneArgs, [{ setup: true }]);
  assert.equal(leakedCode(secret), false);
});

test("409 on POST /v1/setup recovers a genuine authenticated owner session via quiet account.me", async () => {
  const secret = "conflict-recovery-4412";
  const doneArgs = [];
  replies = [
    () => json({ available: true }),
    () => json({ error: { code: "exists", message: "Browser setup is unavailable." } }, 409),
    () => json(OWNER_ME),
  ];
  render(h(SignInView, { onDone: async (arg) => void doneArgs.push(arg) }), body);
  await waitForView(passwordInput);

  await send(passwordInput(), "input", { target: { value: secret } });
  await send(form(), "submit");

  assert.equal(calls[1].url, "/v1/setup");
  assert.equal(calls[2].url, "/v1/me");
  assert.equal(passwordInput().attributes.value, "");
  assert.deepEqual(doneArgs, [{ setup: true }]);
  assert.equal(leakedCode(secret), false);
});

test("dropped POST /v1/setup does not finish setup for unauthenticated, non-owner, restricted, agent, or offline /v1/me checks", async () => {
  const cases = [
    () => json({ error: { code: "unauthorized", message: "No." } }, 401),
    () => json({ user: { id: "u2", name: "Editor", admin: false }, token: { id: "t2", kind: "device" } }),
    () => json({ user: { id: "u1", name: "Owner", admin: true }, token: { id: "t3", kind: "device", grants: [{ drive: "d1" }] } }),
    () => json({ user: { id: "u1", name: "Owner", admin: true }, token: { id: "t4", kind: "agent" } }),
    () => { throw new TypeError("still offline"); },
  ];
  for (const meReply of cases) {
    render(null, body);
    calls = [];
    let signedOut = 0;
    onSignedOut(() => signedOut++);
    const doneArgs = [];
    replies = [
      () => json({ available: true }),
      () => new Response("", { status: 502 }),
      meReply,
    ];
    render(h(SignInView, { onDone: async (arg) => void doneArgs.push(arg) }), body);
    await waitForView(passwordInput);

    await send(passwordInput(), "input", { target: { value: "keep-secret-0001" } });
    await send(form(), "submit");

    assert.equal(signedOut, 0);
    assert.deepEqual(doneArgs, []);
    assert.equal(calls.filter((c) => c.url === "/v1/me").length, 1);
    assert.match(alertText() ?? "", /30 seconds/);
    assert.equal(globalThis.document.activeElement, passwordInput());
    assert.equal(leakedCode("keep-secret-0001"), false);
  }
});

test("markClaimed, isClaimed, and clearClaimed scope state to the owner session without secrets", () => {
  const other = { user: { id: "u-other" }, token: { id: "t-other" } };
  assert.equal(isClaimed(OWNER_ME), false);
  markClaimed(OWNER_ME);
  assert.equal(isClaimed(OWNER_ME), true);
  assert.equal(isClaimed(other), false);
  assert.equal(sessionStore.getItem("bonito.claimed"), "u-owner/t-owner");
  clearClaimed();
  assert.equal(isClaimed(OWNER_ME), false);
  assert.equal(sessionStore.getItem("bonito.claimed"), null);

  globalThis.sessionStorage = {
    getItem() { throw new Error("blocked"); },
    setItem() { throw new Error("blocked"); },
    removeItem() { throw new Error("blocked"); },
  };
  markClaimed(OWNER_ME);
  assert.equal(isClaimed(OWNER_ME), true);
  clearClaimed();
  assert.equal(isClaimed(OWNER_ME), false);
});

test("AccountButton warns newly claimed owners in the menu and preserves direct sign-out without extra modal", async () => {
  const prevElement = globalThis.Element;
  const prevHTMLElement = globalThis.HTMLElement;
  const prevShadowRoot = globalThis.ShadowRoot;
  const prevWindow = globalThis.window;
  const prevNode = globalThis.Node;
  const prevResizeObserver = globalThis.ResizeObserver;
  const prevOwnerDocument = globalThis.document.documentElement;
  const Ctor = body.constructor;
  globalThis.Element = Ctor;
  globalThis.HTMLElement = Ctor;
  globalThis.ShadowRoot = class {};
  globalThis.Node = Ctor;
  globalThis.window = {
    document: globalThis.document,
    Element: Ctor,
    Node: Ctor,
    HTMLElement: Ctor,
    ShadowRoot: globalThis.ShadowRoot,
    getComputedStyle: () => ({ display: "block", position: "static", transform: "none", overflow: "visible", overflowX: "visible", overflowY: "visible", getPropertyValue: () => "" }),
    innerWidth: 1024,
    innerHeight: 768,
    devicePixelRatio: 1,
    addEventListener() {},
    removeEventListener() {},
  };
  globalThis.document.nodeName = "#document";
  const assigned = [];
  locationState.assign = (url) => assigned.push(url);
  const trigger = () => body.all.find((el) => el.localName === "button" && el.attributes["aria-label"]?.startsWith("You are "));
  const prepTrigger = (el) => {
    el.getBoundingClientRect = () => ({ left: 0, right: 100, top: 0, bottom: 30, width: 100, height: 30 });
    el.getClientRects = () => [el.getBoundingClientRect()];
    el.ownerDocument = globalThis.document;
  };
  const prepMenu = () => {
    const menu = body.all.find((el) => el.attributes?.role === "menu");
    if (menu) menu.querySelectorAll = () => menu.all.filter((el) => el.localName === "button" && el.attributes?.role?.startsWith("menuitem") && el.attributes?.["aria-disabled"] !== "true");
    return menu;
  };
  const origCreateElement = globalThis.document.createElement;
  const docEl = origCreateElement("html");
  docEl.getBoundingClientRect = () => ({ left: 0, right: 1024, top: 0, bottom: 768, width: 1024, height: 768 });
  docEl.getClientRects = () => [docEl.getBoundingClientRect()];
  docEl.querySelectorAll = () => [];
  docEl.ownerDocument = globalThis.document;
  docEl.nodeName = "HTML";
  docEl.parentNode = globalThis.document;
  body.nodeName = "BODY";
  body.parentNode = docEl;
  body.ownerDocument = globalThis.document;
  body.getBoundingClientRect = () => ({ left: 0, right: 1024, top: 0, bottom: 768, width: 1024, height: 768 });
  body.getClientRects = () => [body.getBoundingClientRect()];
  globalThis.document.createElement = (name) => {
    const el = origCreateElement(name);
    el.nodeName = name.toUpperCase();
    el.getBoundingClientRect = () => ({ left: 0, right: 200, top: 0, bottom: 120, width: 200, height: 120 });
    el.getClientRects = () => [el.getBoundingClientRect()];
    el.querySelectorAll = () => [];
    el.ownerDocument = globalThis.document;
    return el;
  };
  globalThis.document.documentElement = docEl;
  globalThis.document.defaultView = globalThis.window;

  try {
    render(h(AccountButton, { me: OWNER_ME, drives: [{ id: "d1", name: "Drive" }] }), body);
    await settle();
    prepTrigger(trigger());
    await send(trigger(), "click");
    assert.ok(prepMenu());
    assert.doesNotMatch(body.textContent, /bonito login/i);
    render(null, body);

    markClaimed(OWNER_ME);
    replies = [() => new Response(null, { status: 204 })];
    render(h(AccountButton, { me: OWNER_ME, drives: [{ id: "d1", name: "Drive" }] }), body);
    await settle();
    prepTrigger(trigger());
    await send(trigger(), "click");
    assert.ok(prepMenu());
    assert.match(body.textContent, /Keep access before signing out/i);
    assert.match(body.textContent, /bonito login/i);

    const signOutItem = body.all.find((el) => el.localName === "button" && el.attributes.role === "menuitem" && el.textContent === "Sign out");
    assert.ok(signOutItem);
    await send(signOutItem, "click");
    assert.equal(calls.length, 1);
    assert.equal(calls[0].method, "DELETE");
    assert.equal(calls[0].url, "/v1/session");
    assert.deepEqual(assigned, ["/"]);
  } finally {
    globalThis.document.createElement = origCreateElement;
    globalThis.document.documentElement = prevOwnerDocument;
    delete globalThis.document.defaultView;
    delete globalThis.document.nodeName;
    globalThis.ResizeObserver = prevResizeObserver;
    if (prevElement === undefined) delete globalThis.Element;
    else globalThis.Element = prevElement;
    if (prevHTMLElement === undefined) delete globalThis.HTMLElement;
    else globalThis.HTMLElement = prevHTMLElement;
    if (prevShadowRoot === undefined) delete globalThis.ShadowRoot;
    else globalThis.ShadowRoot = prevShadowRoot;
    if (prevWindow === undefined) delete globalThis.window;
    else globalThis.window = prevWindow;
    if (prevNode === undefined) delete globalThis.Node;
    else globalThis.Node = prevNode;
  }
});
