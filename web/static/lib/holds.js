import { useEffect, useRef, useState } from "./html.js";
import { request } from "./api.js";

const EVERY = 5 * 60_000;

/**
 * The changes that wait for a person. The server says when to ask again, and a slow check covers a time without the event stream.
 * @returns {{holds: any[], answering: Map<string, {busy?: string, failure?: Error, turn: number}>,
 *   settle: (id: string, approve: boolean, mark?: string) => Promise<{applied: number, stale: number}|undefined>}}
 */
export function useHolds(store) {
  const [holds, setHolds] = useState([]);
  const [answering, setAnswering] = useState(() => new Map());
  const attempts = useRef(new Map()).current;
  const checkID = useRef(0);
  const base = `/v1/drives/${encodeURIComponent(store.info.id)}/holds`;
  const { write } = store.info;

  const refresh = async () => {
    const id = ++checkID.current;
    try {
      const answer = await request("GET", base);
      // A check started before a decision must not put it back in the queue.
      if (id !== checkID.current) return;
      const holds = answer.holds ?? [];
      setHolds(holds);
      const before = attempts.size;
      for (const [key, state] of attempts) {
        if (!state.busy && !holds.some((hold) => hold.id === key)) attempts.delete(key);
      }
      if (attempts.size !== before) setAnswering(new Map(attempts));
    } catch { /* the next check will try again */ }
  };
  useEffect(() => {
    if (!write) return;
    const check = () => document.visibilityState === "visible" && refresh();
    check();
    const stop = store.onHolds(refresh);
    const timer = setInterval(check, EVERY);
    addEventListener("focus", check);
    document.addEventListener("visibilitychange", check);
    return () => {
      checkID.current++;
      stop();
      clearInterval(timer);
      removeEventListener("focus", check);
      document.removeEventListener("visibilitychange", check);
    };
  }, [store, write]);

  const settle = async (id, approve, mark) => {
    // Switching rows or closing the preview can unmount both buttons during a save.
    const previous = attempts.get(id);
    if (previous?.busy) return;
    const turn = previous?.turn ?? 0;
    attempts.set(id, { busy: approve ? "yes" : "no", turn });
    setAnswering(new Map(attempts));
    try {
      const result = await request("POST", `${base}/${encodeURIComponent(id)}`, { body: { approve, mark } });
      attempts.delete(id);
      setHolds((old) => old.filter((hold) => hold.id !== id));
      refresh();
      return result;
    } catch (failure) {
      attempts.set(id, { failure, turn: failure.code === "stale" ? turn + 1 : turn });
    } finally {
      setAnswering(new Map(attempts));
    }
  };
  return { holds: write ? holds : [], answering, settle };
}
