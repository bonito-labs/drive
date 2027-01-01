import { test } from "node:test";
import assert from "node:assert/strict";
import { follow } from "../static/lib/live.js";

const tick = () => new Promise((resolve) => setImmediate(resolve));

function world({ random = () => 1, onState } = {}) {
  let now = 0;
  let nextTimer = 1;
  const timers = new Map();
  const w = {
    seq: 0,
    sources: [],
    asked: [],
    got: [],
    states: [],
    mostFetching: 0,
    fetching: 0,
    hold: null,
    broken: false,
    pageSize: 1000,
    overlap: 0,
    document: Object.assign(new EventTarget(), { visibilityState: "visible" }),
    window: new EventTarget(),
    waits: [],
    async advance(ms) {
      const end = now + ms;
      for (;;) {
        const due = [...timers].filter(([, t]) => t.at <= end).sort((a, b) => a[1].at - b[1].at)[0];
        if (!due) break;
        timers.delete(due[0]);
        now = due[1].at;
        due[1].fn();
        await tick();
      }
      now = end;
      await tick();
    },
    timerCount: () => timers.size,
  };
  class Source {
    constructor(url) {
      this.url = url;
      this.readyState = 0;
      this.listeners = {};
      w.sources.push(this);
    }
    addEventListener(type, listener) {
      this.listeners[type] = listener;
    }
    open() {
      this.readyState = 1;
      this.onopen();
    }
    send(seq) {
      this.listeners.seq({ data: JSON.stringify({ seq }) });
    }
    close() {
      this.readyState = 2;
    }
  }
  const drive = {
    eventsURL: (after) => `/events?after=${after}`,
    async changes(after, { signal }) {
      w.asked.push(after);
      w.mostFetching = Math.max(w.mostFetching, ++w.fetching);
      const head = w.seq;
      try {
        if (w.hold) {
          await new Promise((resolve, reject) => {
            w.hold.push(resolve);
            signal.addEventListener("abort", () => reject(new Error("aborted")));
          });
        }
        if (w.broken) throw Object.assign(new Error("offline"), { status: w.broken });
        const from = Math.max(0, after - w.overlap);
        const all = Array.from({ length: Math.max(0, head - from) }, (_, i) => ({ seq: from + i + 1 }));
        const changes = all.slice(0, w.pageSize);
        const more = all.length > changes.length;
        return { changes, more, next: more ? changes.at(-1).seq : Math.max(head, after) };
      } finally {
        w.fetching--;
      }
    },
  };
  w.release = async () => {
    w.hold.shift()();
    await tick();
  };
  w.controller = new AbortController();
  w.stop = follow(drive, 0, {
    onChanges: (changes) => w.got.push(...changes.map((c) => c.seq)),
    onHolds: () => w.states.push("holds"),
    onState: onState ?? ((state) => w.states.push(state)),
    onClosed: () => w.states.push("closed"),
    signal: w.controller.signal,
    EventSource: Source,
    timers: {
      setTimeout: (fn, ms) => {
        w.waits.push(ms);
        timers.set(nextTimer, { fn, at: now + ms });
        return nextTimer++;
      },
      clearTimeout: (id) => timers.delete(id),
    },
    random,
    document: w.document,
    window: w.window,
  });
  w.source = () => w.sources.at(-1);
  return w;
}

test("catches up on open and delivers every page in order", async () => {
  const w = world();
  w.seq = 5;
  w.pageSize = 2;
  w.source().open();
  await tick();
  assert.deepEqual(w.got, [1, 2, 3, 4, 5]);
  assert.deepEqual(w.states, ["live"]);
  assert.equal(w.source().url, "/events?after=0");
});

test("a burst of events makes one fetch at a time and nothing twice", async () => {
  const w = world();
  w.hold = [];
  w.source().open();
  for (let seq = 1; seq <= 20; seq++) {
    w.seq = seq;
    w.source().send(seq);
  }
  await w.release();
  await w.release();
  assert.equal(w.mostFetching, 1);
  assert.equal(w.asked.length, 2);
  assert.deepEqual(w.got, Array.from({ length: 20 }, (_, i) => i + 1));
  w.source().send(7);
  await tick();
  assert.equal(w.asked.length, 2);
});

test("a fetch that left before the news arrived is followed by another", async () => {
  const w = world();
  w.hold = [];
  w.source().open();
  w.seq = 1;
  w.source().send(1);
  await w.release();
  assert.deepEqual(w.got, []);
  await w.release();
  assert.deepEqual(w.got, [1]);
});

test("reconnects with growing, capped waits, then polls, then comes back", async () => {
  const w = world();
  w.source().open();
  await tick();
  w.source().onerror();
  assert.equal(w.states.at(-1), "reconnecting");
  await w.advance(500);
  assert.equal(w.sources.length, 2);
  w.source().onerror();
  await w.advance(1000);
  w.source().onerror();
  w.seq = 1;
  await w.advance(5000);
  assert.deepEqual(w.got, [1]);
  assert.equal(w.states.at(-1), "live");
  for (let i = 0; i < 8; i++) {
    w.source().onerror();
    await w.advance(15000);
  }
  assert.equal(Math.max(...w.waits.filter((ms) => ms !== 30000)), 15000);
  w.source().open();
  await tick();
  const asked = w.asked.length;
  await w.advance(20000);
  assert.equal(w.asked.length, asked);
});

test("waits are jittered", async () => {
  const w = world({ random: () => 0 });
  w.source().onerror();
  assert.deepEqual(w.waits, [250]);
});

test("a failed fetch is tried again", async () => {
  const w = world();
  w.broken = true;
  w.seq = 2;
  w.source().open();
  await tick();
  assert.equal(w.states.at(-1), "reconnecting");
  w.broken = false;
  await w.advance(500);
  assert.deepEqual(w.got, [1, 2]);
  assert.equal(w.states.at(-1), "live");
});

test("coming back to the tab or online drops a hung fetch and catches up", async () => {
  for (const name of ["visibilitychange", "online"]) {
    const w = world();
    w.hold = [];
    w.source().open();
    w.seq = 3;
    w.hold = null;
    (name === "online" ? w.window : w.document).dispatchEvent(new Event(name));
    await tick();
    assert.deepEqual(w.got, [1, 2, 3], name);
    assert.equal(w.sources.length, 2);
    assert.equal(w.sources[0].readyState, 2);
    assert.equal(w.source().url, "/events?after=0");
  }
});

test("polling does not start a second fetch over a slow one", async () => {
  const w = world();
  w.hold = [];
  for (let i = 0; i < 3; i++) {
    w.source().onerror();
    await w.advance(2000);
  }
  await w.advance(12000);
  assert.equal(w.asked.length, 1);
  assert.equal(w.mostFetching, 1);
});

test("changes already delivered are not delivered again", async () => {
  const w = world();
  w.overlap = 1;
  w.seq = 2;
  w.source().open();
  await tick();
  w.seq = 3;
  w.source().send(3);
  await tick();
  assert.deepEqual(w.got, [1, 2, 3]);
});

test("stopping closes everything and calls nothing more", async () => {
  const w = world();
  w.hold = [];
  w.source().open();
  w.seq = 1;
  w.controller.abort();
  await tick();
  assert.equal(w.source().readyState, 2);
  w.source().onerror();
  w.window.dispatchEvent(new Event("online"));
  await w.advance(60000);
  assert.deepEqual([w.sources.length, w.asked.length, w.got.length, w.timerCount()], [1, 1, 0, 0]);
  assert.deepEqual(w.states, ["live"]);
});

test("stopping from the reconnecting callback leaves no retry timers", async () => {
  for (const failure of ["stream", "fetch"]) {
    const w = world({
      onState(state) {
        if (state === "reconnecting") w.stop();
      },
    });
    if (failure === "stream") {
      w.source().onerror();
    } else {
      w.broken = 500;
      w.source().open();
    }
    await tick();
    assert.equal(w.source().readyState, 2, failure);
    assert.equal(w.timerCount(), 0, failure);
  }
});

test("a drive that is gone or closed to this person ends it", async () => {
  for (const status of [403, 404]) {
    const w = world();
    w.source().open();
    await tick();
    w.broken = status;
    for (let lost = 0; lost < 3; lost++) {
      w.source().onerror();
      await w.advance(4000);
    }
    assert.equal(w.states.at(-1), "closed");
    assert.equal(w.states.filter((state) => state === "closed").length, 1);
    assert.equal(w.timerCount(), 0);
  }
});

test("passes on that something waits for a person", async () => {
  const w = world();
  w.source().open();
  await tick();
  w.source().listeners.holds({ data: "{}" });
  assert.deepEqual(w.states, ["live", "holds"]);
});
