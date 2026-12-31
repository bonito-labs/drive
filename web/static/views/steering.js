import { html, useEffect, useState } from "../lib/html.js";
import { request } from "../lib/api.js";
import { EntryIcon, LastChange } from "../lib/entry.js";
import { visibleName } from "../lib/format.js";
import { Lines } from "../lib/list.js";
import { Bar } from "../lib/page.js";
import { Link, urlFor } from "../lib/router.js";
import { useNow, useStore } from "../lib/store.js";
import { Button, Name, toast, toastError } from "../lib/ui.js";
import { folderOf } from "./activity.js";

const EVERY = 5 * 60_000;
const NONE = { changes: [], seq: 0 };

/**
 * The files that agents and programs follow and that somebody else changed since this person last looked.
 * @returns {{news: {changes: {entry: any, time: string}[], more?: boolean, seq: number}, saw: () => Promise<void>}}
 */
export function useSteering(store) {
  const [news, setNews] = useState(NONE);
  const path = `/v1/drives/${encodeURIComponent(store.info.id)}/steering`;
  const refresh = () => request("GET", path).then(setNews, () => { /* the next check will try again */ });
  useEffect(() => {
    const check = () => document.visibilityState === "visible" && refresh();
    check();
    const timer = setInterval(check, EVERY);
    addEventListener("focus", check);
    document.addEventListener("visibilitychange", check);
    return () => {
      clearInterval(timer);
      removeEventListener("focus", check);
      document.removeEventListener("visibilitychange", check);
    };
  }, [store]);
  const saw = async () => {
    await request("PUT", path, { body: { seq: news.seq } });
    await refresh();
  };
  return { news, saw };
}

export function steeringTitle({ changes }) {
  const more = changes.length - 1;
  return `${visibleName(changes[0].entry.name)}${more ? ` and ${more} more` : ""}`;
}

export function SteeringDetail({ steering: { news, saw }, onDone }) {
  const store = useStore();
  const now = useNow();
  const [busy, setBusy] = useState(false);
  const seen = async () => {
    setBusy(true);
    try {
      await saw();
      toast("Marked as seen.");
      onDone();
    } catch (error) {
      toastError(error);
    }
    setBusy(false);
  };
  return html`<${Bar} class="review-bar"><div class="bar-about"><h2 class="bar-title">${steeringTitle(news)}</h2>
      <p>Changed by others since you last looked</p></div>
      <div class="review-actions"><${Button} busy=${busy} onClick=${seen}>I have seen this<//></div><//>
    <div class="detail-body">
      <p class="said">Agents and programs do what ${news.changes.length > 1 ? "these files say" : "this file says"}. Read ${news.changes.length > 1 ? "them" : "it"} before you let one work here.</p>
      <ul class="short" aria-label="Changed by others">
        ${news.changes.map(({ entry, time }) => html`<li key=${entry.id}><${EntryIcon} entry=${entry} />
          <${Lines} under=${html`${folderOf(entry.path) && html`<${Name}>${folderOf(entry.path)}<//>, `}<${LastChange} actor=${entry.actor} time=${time} me=${store.me} now=${now} />`}>
            <${Link} href=${urlFor("files", store.info.id, entry.path)} title=${visibleName(entry.path)}><${Name}>${entry.name}<//><//><//></li>`)}
      </ul>
      ${news.more && html`<p class="said muted">There can be more. <code>bonito find --steering</code> shows all of them.</p>`}
    </div>`;
}
