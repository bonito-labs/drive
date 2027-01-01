const POLL_MS = 5000;
const MAX_WAIT_MS = 15000;
const POLL_AFTER = 3;
const FETCH_TIMEOUT_MS = 30000;

/**
 * Keeps up with a drive: an event stream says when to fetch, the change feed says what happened.
 * Pages arrive in order, each once. It stops with onClosed when the drive is gone or no longer open to this person. The options after `signal` are for tests.
 * @param {object} drive from openDrive
 * @param {number} after the last seq already shown
 * @param {{onChanges: (changes: object[], seq: number) => void, onState?: (state: "live"|"reconnecting") => void,
 *   onClosed?: () => void,
 *   signal?: AbortSignal, EventSource?: Function, timers?: {setTimeout: Function, clearTimeout: Function},
 *   random?: () => number, document?: EventTarget, window?: EventTarget}} options
 * @returns {() => void} stop
 */
export function follow(drive, after, {
  onChanges,
  onHolds,
  onState,
  onClosed,
  signal,
  EventSource = globalThis.EventSource,
  timers = globalThis,
  random = Math.random,
  document = globalThis.document,
  window = globalThis.window,
}) {
  let seq = after;
  let target = after;
  let source = null;
  let failures = 0;
  let pullFailures = 0;
  let polling = false;
  let stopped = false;
  let pulling = false;
  let again = false;
  let fetching = null;
  let woke = false;
  let state = "";
  let reconnectTimer;
  let pollTimer;
  let retryTimer;

  const later = (fn, ms) => timers.setTimeout.call(timers, fn, ms);
  const cancel = (timer) => timers.clearTimeout.call(timers, timer);
  const wait = (n) => Math.min(MAX_WAIT_MS, 500 * 2 ** (n - 1)) * (0.5 + random() / 2);

  function setState(next) {
    if (stopped || state === next) return;
    state = next;
    onState?.(next);
  }

  function deliver(page) {
    const fresh = page.changes.filter((change) => change.seq > seq);
    if (!fresh.length && page.next <= seq) return false;
    seq = Math.max(seq, page.next);
    try {
      onChanges(fresh, seq);
    } catch (error) {
      queueMicrotask(() => { throw error; });
    }
    return true;
  }

  async function fetchPage() {
    const controller = new AbortController();
    const timer = later(() => controller.abort(), FETCH_TIMEOUT_MS);
    fetching = controller;
    try {
      return await drive.changes(seq, { signal: controller.signal });
    } finally {
      cancel(timer);
    }
  }

  async function pull() {
    if (stopped) return;
    if (pulling) {
      again = true;
      return;
    }
    pulling = true;
    cancel(retryTimer);
    try {
      for (let more = true; more && !stopped;) {
        again = woke = false;
        const known = target;
        let page;
        try {
          page = await fetchPage();
        } catch (error) {
          if (woke) continue;
          throw error;
        }
        if (stopped) return;
        const moved = deliver(page);
        more = again || target > known || (moved && (page.more || target > seq));
      }
      pullFailures = 0;
      if (polling || source?.readyState === 1) setState("live");
    } catch (error) {
      if (stopped) return;
      if (error?.status === 403 || error?.status === 404) {
        stop();
        onClosed?.();
        return;
      }
      setState("reconnecting");
      if (stopped) return;
      pullFailures++;
      retryTimer = later(pull, wait(pullFailures));
    } finally {
      pulling = false;
    }
  }

  function poll() {
    cancel(pollTimer);
    if (stopped || !polling) return;
    pull();
    pollTimer = later(poll, POLL_MS);
  }

  function connect() {
    cancel(reconnectTimer);
    source?.close();
    source = null;
    if (stopped) return;
    let stream;
    try {
      stream = new EventSource(drive.eventsURL(seq));
    } catch {
      lost();
      return;
    }
    source = stream;
    stream.onopen = () => {
      if (stream !== source) return;
      failures = 0;
      polling = false;
      cancel(pollTimer);
      setState("live");
      pull();
    };
    stream.addEventListener("seq", (event) => {
      if (stream !== source) return;
      let next;
      try {
        next = JSON.parse(event.data).seq;
      } catch {
        return;
      }
      if (!(next > seq)) return;
      target = Math.max(target, next);
      if (!pulling) pull();
    });
    stream.addEventListener("holds", () => stream === source && onHolds?.());
    stream.addEventListener("access", () => {
      if (stream === source) window?.dispatchEvent(new Event("bonito-access"));
    });
    stream.onerror = () => {
      if (stream === source) lost();
    };
  }

  function lost() {
    source?.close();
    source = null;
    failures++;
    if (!polling) setState("reconnecting");
    if (stopped) return;
    reconnectTimer = later(connect, wait(failures));
    if (failures >= POLL_AFTER && !polling) {
      polling = true;
      poll();
    }
  }

  // After sleep or a hidden tab the stream and any open request may be dead without saying so.
  function wake() {
    if (stopped || document?.visibilityState === "hidden") return;
    failures = 0;
    woke = true;
    fetching?.abort();
    connect();
    pull();
  }

  function stop() {
    if (stopped) return;
    stopped = true;
    source?.close();
    source = null;
    fetching?.abort();
    cancel(reconnectTimer);
    cancel(pollTimer);
    cancel(retryTimer);
    document?.removeEventListener("visibilitychange", wake);
    window?.removeEventListener("online", wake);
    signal?.removeEventListener("abort", stop);
  }

  if (signal?.aborted) {
    stopped = true;
    return stop;
  }
  signal?.addEventListener("abort", stop, { once: true });
  document?.addEventListener("visibilitychange", wake);
  window?.addEventListener("online", wake);
  connect();
  return stop;
}
