import { html, useLayoutEffect, useRef, useState } from "../lib/html.js";
import { request } from "../lib/api.js";
import { diffLines, diffNotes } from "../lib/diff.js";
import { LastChange } from "../lib/entry.js";
import { decodeText, kindOf } from "../lib/kinds.js";
import { plural, size, visibleName } from "../lib/format.js";
import { Modes } from "../lib/page.js";
import { isPlainClick, navigate, urlFor } from "../lib/router.js";
import { useChanges, useNow } from "../lib/store.js";
import { Button, Loading, Name, Notice, cause, openDialog, useLoad } from "../lib/ui.js";
import { Diff, isProse } from "./file.js";
import { Lines } from "./preview.js";

/* What a version of a file was made from, and what of that changed since. */

const nameOf = (path) => path.slice(path.lastIndexOf("/") + 1);
const nameOfInput = (input) => (input.path ? visibleName(nameOf(input.path)) : "a file you cannot see");

export const changedInputs = (origin) => origin?.inputs.filter((input) => input.state !== "current") ?? [];

/** @returns {string} the notice, or "" when everything is as it was read */
export function staleText(origin) {
  if (origin?.incomplete) return "The original writer and source files for this restored version are unknown.";
  const changed = changedInputs(origin);
  if (!changed.length) return "";
  if (changed.some(({ path, state, id, now }) => !path || !["changed", "gone"].includes(state) || (now && now.id !== id))) {
    return changed.length === 1 ? "A source file is unavailable." : "Some source files have changed or are unavailable.";
  }
  if (changed.length > 1) return `${plural(changed.length, "file")} this was made from have changed since.`;
  const [one] = changed;
  return `${nameOfInput(one)}, which this was made from, ${one.state === "gone" ? "was deleted" : "has changed"} since.`;
}

/** @returns {string} like "Made from numbers.csv and 2 others" */
export function madeFromText(origin) {
  if (!origin || origin.incomplete || !origin.inputs.length || changedInputs(origin).length) return "";
  const { inputs } = origin;
  const rest = inputs.length - 1;
  return `Made from ${nameOfInput(inputs[0])}${rest ? ` and ${plural(rest, "other")}` : ""}`;
}

/** Whether any of these changes can have altered what an input is now. */
export function touches(changes, inputs) {
  return changes.some(({ entry, from }) => inputs.some((input) => input.id === entry.id
    || (entry.kind === "folder" && [entry.path, from].some((folder) => folder && input.path?.startsWith(`${folder}/`)))));
}

/**
 * Checks the version shown, on opening its sources and when an input changes.
 * @param {number|undefined} rev unset while the content has not arrived
 * @returns {any} the origin, or null when there is nothing to say
 */
export function useOrigin(store, { id, path }, rev) {
  const [state, setState] = useState({});
  const [turn, setTurn] = useState(0);
  const missed = useRef(null);
  const dialog = useRef();
  const key = `${store.info.id} ${id} ${rev}`;
  const refresh = () => {
    // Retain the list and keyboard focus, but retire the old comparison immediately.
    dialog.current?.update(({ data }) => ({ data, loading: true }));
    setTurn((n) => n + 1);
  };

  // The dialog lives outside the viewer. Keep it on the same lookup and close it with this version.
  useLayoutEffect(() => () => dialog.current?.close(), [store, id, path, rev]);
  useLayoutEffect(() => {
    if (!rev) return;
    const controller = new AbortController();
    missed.current = [];
    const load = async () => {
      const data = await request("GET", `/v1/drives/${encodeURIComponent(store.info.id)}/inputs`, { query: { id, rev }, signal: controller.signal });
      // A move or restore may refer back to an earlier writer of this file.
      if (data.entry?.id !== id || !Number.isSafeInteger(data.entry.rev) || data.entry.rev <= 0 || data.entry.rev > rev) {
        throw new Error("The server returned sources for a different file or version.");
      }
      return data;
    };
    load().then(
      (data) => {
        if (controller.signal.aborted) return;
        const meanwhile = missed.current;
        missed.current = null;
        if (touches(meanwhile, data.inputs)) return refresh();
        setState({ key, data });
        dialog.current?.update({ data });
      },
      (error) => {
        if (controller.signal.aborted) return;
        missed.current = null;
        setState({ key, error });
        dialog.current?.update({ error });
      },
    );
    return () => {
      controller.abort();
      missed.current = null;
    };
  }, [store, id, rev, turn]);

  const data = state.key === key ? state.data : null;
  useChanges(store, (changes) => {
    if (missed.current) missed.current.push(...changes);
    else if (data && touches(changes, data.inputs)) refresh();
  });
  if (state.key === key && state.error) return { inputs: [], error: state.error, refresh };
  if (!data?.incomplete && !data?.inputs.length) return null;
  return { ...data, show: () => showOrigin(store, data, dialog, refresh, { path, rev }) };
}

export function StaleNotice({ origin }) {
  if (origin?.error) return html`<${Notice} tone="warn" action=${html`<${Button} onClick=${origin.refresh}>Try again<//>`}>
    Could not check the sources for this version.<//>`;
  const text = staleText(origin);
  if (!text) return null;
  if (origin.incomplete) return html`<${Notice} tone="warn">${text}<//>`;
  return html`<${Notice} tone="warn" action=${html`<${Button} aria-haspopup="dialog" onClick=${origin.show}>See what changed<//>`}>
    <bdi>${text}</bdi><//>`;
}

export function MadeFrom({ origin }) {
  const text = madeFromText(origin);
  if (!text) return null;
  return html`<button type="button" class="made-from muted" aria-haspopup="dialog" onClick=${origin.show}>
    <bdi>${text}</bdi></button>`;
}

function showOrigin(store, origin, dialog, refresh, report) {
  const title = changedInputs(origin).length ? "What changed" : "What this was made from";
  return openDialog(({ close }) => {
    const [{ data, error, loading }, update] = useState({});
    useLayoutEffect(() => {
      dialog.current = { close, update };
      refresh(); // A source may have moved before its change reached the viewer.
      return () => { dialog.current = null; };
    }, []);
    return html`<h2>${title}</h2>
      ${error ? html`<${Notice} tone="error" action=${html`<${Button} onClick=${refresh}>Try again<//>`}>${cause(error)}<//>`
        : !data ? html`<${Loading} label="Checking sources" />`
        : html`<${Inputs} origin=${data} report=${report} store=${store} onLeave=${close} refresh=${refresh} loading=${loading} />`}
      <div class="actions"><${Button} autofocus onClick=${() => close()}>Close<//></div>`;
  }, { label: title, wide: true });
}

function Inputs({ origin, report, refresh, loading, ...props }) {
  const now = useNow();
  const [chosen, setChosen] = useState();
  const [compared, setCompared] = useState([]);
  if (origin.incomplete) return html`<p>${staleText(origin)}</p>`;
  if (!origin.inputs.length) return html`<p>No sources are available for this version.</p>`;
  const changed = changedInputs(origin);
  const rest = origin.inputs.length - changed.length;
  // One report can name a thousand inputs. Only load a pair on demand in long lists.
  const available = changed.filter(knownInput);
  const many = available.length > 2;
  const shown = many ? available.filter((input) => input.id === chosen) : available;
  const ready = !loading && shown.length > 0 && shown.every((input) => compared.includes(input));
  const choose = (id) => {
    setChosen(id);
    if (id) refresh();
  };
  return html`<ul class="inputs">${(changed.length ? changed : origin.inputs).map((input) => html`
    <${Input} key=${input.id} input=${input} ...${props} now=${now} refresh=${refresh}
      loading=${loading} setCompared=${setCompared} expanded=${!many || chosen === input.id} choose=${many && choose} />`)}</ul>
    ${changed.length > 0 && rest > 0 && html`<p class="muted">${plural(rest, "other file")} did not change.</p>`}
    ${ready && html`<${RefreshRequest} report=${report} inputs=${shown}
      others=${available.length - shown.length} unavailable=${changed.length - available.length} />`}`;
}

function knownInput({ state, id, path, rev, now: current }) {
  return path && id && current?.id === id && current.path === path && !current.deleted && current.kind === "file"
    && Number.isSafeInteger(rev) && rev > 0 && Number.isSafeInteger(current.rev)
    && (state === "current" ? current.rev >= rev : state === "changed" && current.rev > rev);
}

function RefreshRequest({ report, inputs, others, unavailable }) {
  const field = useRef();
  const [status, setStatus] = useState("");
  const quote = (path) => visibleName(JSON.stringify(String(path)));
  const lines = [`Recheck ${quote(report.path)} (revision ${report.rev}).`];
  for (const { path, was, rev, now } of inputs) {
    const source = was ? `${quote(was)} moved to ${quote(path)} and` : quote(path);
    lines.push(`${source} changed from revision ${rev} to ${now.rev}.`);
  }
  if (others) lines.push(`${plural(others, "other source")} also changed.`);
  if (unavailable) lines.push(`${plural(unavailable, "source")} ${unavailable === 1 ? "is" : "are"} unavailable.`);
  const text = lines.join("\n");
  const copying = status === "Copying…";
  const copy = async () => {
    if (copying) return;
    setStatus("Copying…");
    try {
      await navigator.clipboard.writeText(text);
      if (field.current) setStatus("Copied");
    } catch {
      // A late rejection must not copy an old request or select a new one.
      if (!field.current) return;
      field.current.focus();
      field.current.select();
      setStatus("Copy the selected request manually.");
    }
  };
  return html`<div class="field">
    <div class="input-head"><h3>Refresh request</h3><span class="muted" role="status">${status}</span>
      <${Button} aria-disabled=${copying} onClick=${copy}>Copy request<//></div>
    <textarea ref=${field} aria-label="Refresh request" readonly rows=${lines.length + 1} value=${text} />
  </div>`;
}

function Input({ input, store, now, onLeave, refresh, loading, expanded, choose, setCompared }) {
  const { state, id, path, rev, now: current } = input;
  if (!knownInput(input)) {
    return html`<li><h3>${path ? html`<${Name}>${path}<//>` : "A file you cannot see"}</h3>
      <p class="muted">${state === "gone" && path ? "deleted" : "This source is unavailable."}</p></li>`;
  }

  // A new tab needs a pinned URL too. A path alone could already name another file.
  const open = (event) => {
    if (!isPlainClick(event)) return;
    event.preventDefault();
    onLeave();
    navigate(urlFor("files", store.info.id, path), { editID: id });
  };
  return html`<li>
    <div class="input-head">
      <div>
        <h3><a href=${store.api.fileURL(path, { id, rev: current.rev })} onClick=${open}><${Name}>${path}<//></a></h3>
        ${input.was && html`<p class="muted">Previously <${Name}>${input.was}<//></p>`}
        ${state === "current" ? html`<p class="muted">Not changed</p>`
          : html`<p class="input-who muted"><${LastChange} actor=${current.actor} time=${current.mod_time} me=${store.me} now=${now} /></p>`}
      </div>
      ${state === "changed" && choose && html`<${Button} aria-expanded=${expanded} onClick=${() => choose(expanded ? null : id)}>
        ${expanded ? "Hide comparison" : "Compare versions"}<//>`}
    </div>
    ${state === "changed" && expanded && (loading ? html`<${Loading} label="Checking source" />`
      : html`<${InputDiff} key=${`${rev}/${current.rev}`} input=${input} store=${store} refresh=${refresh} setCompared=${setCompared} />`)}
  </li>`;
}

const textual = (entry) => !["image", "pdf", "audio", "video", "archive"].includes(kindOf(entry));
const VIEWS = [["diff", "Compare"], ["recorded", "Recorded"], ["latest", "Latest"]];

// A source path may now refer to another file with the same revision and bytes.
async function readSource(store, entry, signal) {
  if (!entry.size) return { text: "", cut: false };
  const limit = 512 << 10;
  const url = store.api.fileURL(entry.path, { id: entry.id, rev: entry.rev });
  const reply = await request("GET", url, { signal, raw: true, headers: { Range: `bytes=0-${limit - 1}` } });
  if (reply.headers.get("Bonito-Id") !== entry.id || reply.headers.get("Bonito-Rev") !== String(entry.rev)) {
    throw new Error("The server returned a different file or version.");
  }
  const bytes = new Uint8Array(await reply.arrayBuffer());
  if (bytes.length !== Math.min(entry.size, limit)) throw new Error("The source length does not match this version.");
  const cut = entry.size > limit;
  return { text: decodeText(bytes, { cut }), cut };
}

function InputDiff({ input, store, refresh, setCompared }) {
  const { id, rev, path, now: current } = input;
  const [view, setView] = useState("diff");
  const { data, error } = useLoad(async (signal) => {
    const { entry } = await store.api.manifest(id, rev, signal);
    if (entry?.id !== id || entry.rev !== rev || entry.deleted || entry.kind !== "file") throw new Error("The recorded version is unavailable.");
    if (!textual(current)) return { entry, binary: true };
    const [recorded, latest] = await Promise.all([entry, current].map((one) => readSource(store, one, signal)));
    const a = recorded.text, b = latest.text;
    if (a === null || b === null) return { entry, binary: true };
    const cut = recorded.cut || latest.cut;
    return { entry, recorded, latest, rows: a === b ? [] : diffLines(a, b), notes: diffNotes(a, b, cut), cut };
  }, [id, rev, current.rev]);
  // Only include revision pairs that finished loading for this exact inputs response.
  useLayoutEffect(() => {
    if (!data) return;
    setCompared((list) => [...list, input]);
    return () => setCompared((list) => list.filter((one) => one !== input));
  }, [input, data]);
  if (error) return html`<${Notice} tone="error" action=${html`<${Button} onClick=${refresh}>Try again<//>`}>
    Could not compare these versions. ${error.message}<//>`;
  if (!data) return html`<${Loading} label="Comparing" />`;
  const download = (label, version) => html`<a download href=${store.api.fileURL(path, { id, rev: version, download: true })}>${label}</a>`;
  const shown = data[view];
  return html`
    <p class="muted">Recorded v${rev} · Latest v${current.rev}</p>
    ${(data.binary || data.cut) && html`<p class="downloads">${download("Download recorded", rev)}${download("Download latest", current.rev)}</p>`}
    ${!data.binary && html`<${Modes} label="View source versions" modes=${VIEWS} value=${view} onChange=${setView} />`}
    ${data.binary ? html`<p>Not a text file. The size went from ${size(data.entry.size)} to ${size(current.size)}.</p>`
      : shown ? html`${shown.cut && html`<p>Only the start of this version is shown.</p>`}
        <${Lines} text=${shown.text} label=${view === "recorded" ? "Recorded version" : "Latest version"} />`
      : html`
        ${data.notes.map((note) => html`<p class="muted">${note}</p>`)}
        ${data.cut && html`<p>Only the start of the file is compared.</p>`}
        <${Diff} rows=${data.rows} cut=${data.cut} words=${isProse(current)} />`}`;
}
