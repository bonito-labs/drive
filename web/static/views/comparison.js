import { html, useMemo, useState } from "../lib/html.js";
import { openDrive, request } from "../lib/api.js";
import { plural, visibleName } from "../lib/format.js";
import { navigate, urlFor } from "../lib/router.js";
import { StoreProvider } from "../lib/store.js";
import { Button, Loading, Name, Notice, Select, cause, openDialog, useLoad } from "../lib/ui.js";

// Pair moved files by identity first. Independent additions at the same path
// have different IDs and can be paired only after those matches are reserved.
export function pairChanges(left, right) {
  const ids = new Map(right.map((change) => [change.entry.id, change]));
  const rows = left.map((change) => {
    const match = ids.get(change.entry.id);
    ids.delete(change.entry.id);
    return [change, match];
  });
  const paths = new Map([...ids.values()].map((change) => [change.entry.path, change]));
  for (const row of rows) {
    if (row[1]) continue;
    const path = row[0].entry.path;
    row[1] = paths.get(path);
    if (row[1]) ids.delete(row[1].entry.id);
    paths.delete(path);
  }
  for (const change of ids.values()) rows.push([undefined, change]);
  const rank = ([a, b]) => a && b ? 0 : 1;
  const path = ([a, b]) => (a ?? b).entry.path;
  return rows.sort((a, b) => rank(a) - rank(b) || path(a).localeCompare(path(b)));
}

function pathLabel([a, b]) {
  if (!a || !b) return visibleName((a ?? b).entry.path) + (a ? " (first only)" : " (second only)");
  return [...new Set([a.entry.path, b.entry.path])].map((path) => visibleName(path)).join(" / ");
}

function Side({ review, id, change, Change, close }) {
  const draft = useMemo(() => openDrive(id), [id]);
  const [open, setOpen] = useState(true);
  return html`<section class="comparison-side" aria-label=${visibleName(review.name)}>
    <header>
      <div><h3><${Name}>${review.name}<//></h3>
        <p class="muted">${plural(review.changed.length, "change")} · Version ${review.seq}</p></div>
      <${Button} aria-label=${`Review ${visibleName(review.name)}`} onClick=${() => close(id)}>Review<//>
    </header>
    ${change ? html`<${Change} draft=${draft} change=${change} reason=${change.reason}
      write=${false} open=${open} onToggle=${setOpen} onSize=${() => {}} />`
      : html`<p class="change-note muted">No matching change in this draft.</p>`}
  </section>`;
}

function Pair({ store, ids, close, Change }) {
  const [selected, setSelected] = useState(null);
  const { data, error, loading, reload } = useLoad(async (signal) => {
    // A comparison is read-only, even for editors. Do not update either draft.
    const reviews = await Promise.all(ids.map((id) => request("GET", `/v1/drives/${encodeURIComponent(id)}/review`, { signal })));
    if (reviews.some((review) => review.drive !== store.info.id)) throw new Error("These drafts belong to different drives.");
    return { reviews, rows: pairChanges(reviews[0].changed, reviews[1].changed) };
  }, ids);
  if (error) return html`<${Notice} tone="error" action=${html`<${Button} onClick=${reload}>Try again<//>`}>${cause(error)}<//>`;
  if (loading) return html`<${Loading} label="Comparing drafts" />`;
  const { reviews, rows } = data;
  // Refresh can reorder rows or pair a previously one-sided change.
  // Keep the current file selected by identity, including the initial row.
  const choose = (i) => setSelected(rows[i]?.map((change) => change?.entry.id));
  const index = selected ? Math.max(0, rows.findIndex((row) =>
    row.some((change, side) => change && change.entry.id === selected[side]))) : 0;
  const behind = reviews.some((review) => review.behind > 0) || reviews[0].base !== reviews[1].base;
  return html`
    <div class="comparison-note">
      <span class="muted">Each column shows changes against its own starting version.</span>
      <${Button} tone="quiet" onClick=${() => { choose(index); reload(); }}>Refresh<//>
    </div>
    ${behind && html`<${Notice} tone="warn">The drive has moved ahead of at least one draft. Check the latest changes in Review.<//>`}
    ${rows.length > 0 && html`<label class="field">File
      <${Select} value=${index} onChange=${(event) => choose(Number(event.currentTarget.value))}>
        ${rows.map((row, i) => html`<option key=${i} value=${i}>${pathLabel(row)}</option>`)}
      <//>
    </label>`}
    <${StoreProvider} value=${store}>
      <div class="comparison-columns">${reviews.map((review, i) => html`
        <${Side} key=${`${ids[i]}/${index}`} id=${ids[i]} review=${review} close=${close} Change=${Change} change=${rows[index]?.[i]} />`)}
      </div>
    <//>`;
}

export async function compareDrafts(store, id, alternatives, Change, reopen) {
  const selected = await openDialog(({ close }) => {
    const [other, setOther] = useState(alternatives[0].id);
    return html`<h2>Compare drafts</h2>
      <div class="draft-comparison">
        <label class="field">Compare with
          <${Select} value=${other} onChange=${(event) => setOther(event.currentTarget.value)}>
            ${alternatives.map((draft) => html`<option key=${draft.id} value=${draft.id}>${visibleName(draft.name)}</option>`)}
          <//>
        </label>
        <${Pair} key=${other} store=${store} ids=${[id, other]} close=${close} Change=${Change} />
      </div>
      <div class="actions"><${Button} onClick=${() => close()}>Close<//></div>`;
  }, { label: "Compare drafts", wide: true });
  if (!selected) return;
  // The first column may have advanced beyond the review under the dialog.
  // Pin even an automatically opened review, and reload it on the same route.
  if (selected === id) reopen();
  navigate(urlFor("needs", store.info.id, `draft/${selected}`));
}
