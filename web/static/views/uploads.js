import { html, useEffect, useId, useLayoutEffect, useRef, useState } from "../lib/html.js";
import { plural, size, visibleName } from "../lib/format.js";
import { Link, isPlainClick, navigate, urlFor } from "../lib/router.js";
import { useStore } from "../lib/store.js";
import { summary } from "../lib/upload.js";
import { Button, Icon, IconButton, Name, toastError } from "../lib/ui.js";

const reported = new WeakSet();
const minimized = new WeakSet();
const onTheWay = new Map();
let told = 0;

const ongoing = (batch) => batch.status === "waiting" || batch.status === "sending";

function warn(event) {
  event.preventDefault();
  event.returnValue = "";
}

// The Mac app wants to know while files are still going up, also for a drive that is no longer open.
function tellApp() {
  const n = [...onTheWay.values()].reduce((sum, count) => sum + count, 0);
  if (n === told) return;
  told = n;
  try {
    window.webkit?.messageHandlers?.bonito?.postMessage({ uploads: n });
  } catch {
    // An app that cannot be told must not stop an upload.
  }
}

/** @param {import("../lib/upload.js").Uploader} uploader followed from the first call on */
export function reportUploads(uploader) {
  if (reported.has(uploader)) return;
  reported.add(uploader);
  const report = (batches) => {
    if (!batches.length) minimized.delete(uploader);
    const busy = batches.filter(ongoing);
    if (busy.length) {
      if (!onTheWay.size) globalThis.addEventListener?.("beforeunload", warn);
      onTheWay.set(uploader, busy.reduce((sum, batch) => sum + batch.files.filter((file) => file.status === "waiting").length, 0));
    } else if (onTheWay.delete(uploader) && !onTheWay.size) {
      globalThis.removeEventListener?.("beforeunload", warn);
    }
    tellApp();
  };
  uploader.subscribe(report);
  report(uploader.batches);
}

/** A running transfer can coexist with an earlier failure. Count only the active bytes. */
export function summarizeUploads(batches) {
  let total = 0, sent = 0, files = 0, choosing = 0, copies = 0, skipped = 0;
  const attention = [];
  for (const batch of batches) {
    if (ongoing(batch)) {
      total += batch.bytesTotal;
      sent += batch.bytesDone;
      choosing += batch.choosing || 0;
      for (const file of batch.files) if (file.status === "waiting") files++;
    } else if (batch.status !== "done") attention.push(batch);
    for (const result of batch.results) {
      if (result.outcome === "copied") copies++;
      if (result.outcome === "skipped") skipped++;
    }
  }
  const busy = batches.some(ongoing);
  const one = attention.length === 1 ? attention[0] : null;
  const retry = !busy && one && !one.split && !one.inTrash && !copies ? one : null;
  const warning = attention.length > 0 || copies > 0;
  const other = [attention.length && `${plural(attention.length, "upload")} to review`,
    copies && plural(copies, "conflict copy", "conflict copies"), skipped && `${skipped} skipped`].filter(Boolean).join(" · ");
  let title, detail;
  if (choosing) {
    title = "Choice needed";
    detail = `${plural(choosing, "name")} in use`;
  } else if (busy) {
    const verb = batches.some((batch) => batch.status === "sending" && batch.retried) ? "Retrying" : "Uploading";
    title = files ? `${verb} ${plural(files, "file")}` : verb;
    detail = other;
  } else if (one && !copies) {
    const failed = one.files.filter((file) => file.status === "failed").length;
    const saved = one.files.filter((file) => file.status === "done").length;
    if (one.status === "cancelled") title = "Stopped";
    else if (one.retried) title = "Retry failed";
    else title = failed ? `${failed} failed` : "Check upload";
    if (one.split) detail = "Folder changed";
    else if (one.inTrash) detail = "Folder in Trash";
    else detail = [saved && `${saved} saved`, skipped && `${skipped} skipped`].filter(Boolean).join(" · ");
  } else {
    const allSkipped = skipped && batches.every((batch) => batch.results.every((item) => item.outcome === "skipped"));
    if (warning) title = "Review uploads";
    else if (allSkipped) title = "Skipped";
    else title = batches.some((batch) => batch.retried) && !skipped ? "Done after retry" : "Done";
    detail = allSkipped && !warning ? "" : other;
  }
  return { busy, title, detail, retry, warning, total, sent };
}

/** What is on its way up. It stays until everything has arrived or the person closes it. */
export function UploadPanel() {
  const store = useStore();
  const uploader = store.uploads;
  const toggle = useRef();
  const listID = useId();
  const [, redraw] = useState(0);
  useLayoutEffect(() => store.uploads.subscribe(() => redraw((n) => n + 1)), [store]);
  useLayoutEffect(() => reportUploads(store.uploads), [store]);
  const { batches } = uploader;
  const collapsed = minimized.has(uploader);
  const changeSize = () => {
    if (collapsed) minimized.delete(uploader);
    else minimized.add(uploader);
    redraw((n) => n + 1);
    toggle.current.focus();
  };
  const onKey = (event) => {
    if (event.key !== "Escape" || collapsed || event.defaultPrevented) return;
    event.stopPropagation();
    event.preventDefault();
    changeSize();
  };

  const dismissThrough = batches.every((batch) => batch.status === "done" && !batch.results.some((result) => result.outcome === "copied"))
    ? batches.at(-1)?.id : undefined;
  useEffect(() => {
    if (!dismissThrough) return;
    const timer = setTimeout(() => store.uploads.dismiss(dismissThrough), 6000);
    return () => clearTimeout(timer);
  }, [store, dismissThrough]);

  if (!batches.length) return null;
  const { busy, title, detail, retry, warning, total, sent } = summarizeUploads(batches);
  // Keep the transfer in progress, warnings and ways to recover in view.
  const shown = [], waiting = [], done = [];
  for (const batch of batches) {
    if (batch.status === "sending") shown.unshift(batch);
    else if (batch.status === "waiting") waiting.push(batch);
    else if (batch.status === "done" && !batch.results.some(({ outcome }) => outcome === "copied" || outcome === "skipped")) done.push(batch);
    else shown.push(batch);
  }
  const more = [...waiting, ...done];
  const count = [waiting.length && `${waiting.length} waiting`, done.length && `${done.length} done`].filter(Boolean).join(", ");
  const row = (batch) => html`<${Batch} key=${batch.id} batch=${batch} store=${store} toggle=${toggle} />`;
  // Avoid speaking each file as it leaves the queue.
  const announcement = busy && !warning && !batches.some((batch) => batch.choosing) ? "Uploading" : title;
  return html`<section class=${collapsed ? "uploads is-collapsed" : "uploads"} aria-label="Uploads" onKeyDown=${onKey}>
    <header>
      <h2 aria-label=${busy ? "Uploading" : "Uploads"}>
        <button type="button" ref=${toggle} class="uploads-toggle" onClick=${changeSize}
          aria-expanded=${!collapsed} aria-controls=${listID} aria-label=${collapsed ? "Expand uploads" : "Collapse uploads"}>
          <span>${collapsed ? title : busy ? "Uploading" : "Uploads"}</span>
          <${Icon} name=${collapsed ? "up" : "down"} />
        </button>
      </h2>
      ${!busy && (!collapsed || !warning) && html`<${IconButton} name="close" label="Close" onClick=${() => uploader.dismiss(batches.at(-1).id)} />`}
    </header>
    <span class="offscreen" role="status">${announcement}${warning && detail ? `. ${detail}` : ""}</span>
    ${collapsed && html`
      ${busy && total > 0 && html`<progress max=${total} value=${sent} aria-label="Upload progress" title=${`${size(sent)} of ${size(total)}`}></progress>`}
      ${(detail || retry) && html`<div class="batch-state">
        <span class=${warning && !retry ? "field-error" : "muted"}>${detail || html`<${Name}>${nameOf(retry)}<//>`}</span>
        ${retry && html`<${Button} tone="quiet" onClick=${() => {
          toggle.current.focus();
          uploader.retry(retry.id);
        }}>${retry.status === "failed" ? "Try again" : "Continue"}<//>`}
      </div>`}`}
    <div class="upload-list" id=${listID} hidden=${collapsed}>
      ${!collapsed && shown.map(row)}
      ${!collapsed && (more.length > 1 ? html`<details><summary>${count}</summary>${more.map(row)}</details>` : more.map(row))}
    </div>
  </section>`;
}

function Destination({ batch, store }) {
  const { folder, folderID, inTrash } = batch;
  const place = html`<${Name}>${folder ? folder.split("/").at(-1) : store.info.name}<//>`;
  if (inTrash) return place;
  const href = urlFor("files", store.info.id, folder);
  const open = async (event) => {
    if (!folderID || !isPlainClick(event)) return;
    event.preventDefault();
    const here = () => location.pathname + location.search === href;
    if (!here()) return navigate(href, { editID: folderID });
    // The router skips the current URL, but the user may be looking at a replacement.
    try {
      const current = await store.api.statID(folderID);
      if (!here()) return;
      if (!current.deleted) return navigate(urlFor("files", store.info.id, current.path), { editID: folderID });
    } catch (error) {
      if (!here()) return;
      if (error.code !== "not_found") return toastError(error);
    }
    navigate(urlFor("trash", store.info.id));
  };
  return html`<${Link} href=${href} title=${visibleName(folder || store.info.name)} onClick=${open}>${place}<//>`;
}

const nameOf = ({ files }) => !files.length ? "Folders" : files.length === 1 ? files[0].path.split("/").at(-1) : plural(files.length, "file");

function Batch({ batch, store, toggle }) {
  const { files, status, bytesDone, bytesTotal, split, inTrash } = batch;
  const active = ongoing(batch);
  const failed = files.filter((file) => file.status === "failed");
  const saved = !active && status !== "done" && files.filter((file) => file.status === "done").length;
  const [errorLimit, setErrorLimit] = useState(5);
  const name = nameOf(batch);
  const act = (event) => {
    if (event.currentTarget === document.activeElement) toggle.current.focus({ preventScroll: true });
    if (active) store.uploads.cancel(batch.id);
    else store.uploads.retry(batch.id, split);
  };
  return html`<div class="batch" role="group" aria-label=${visibleName(name)}>
    <div class="batch-name" title=${visibleName(name)}><${Name}>${name}<//> <span class="muted">to <${Destination} batch=${batch} store=${store} /></span></div>
    ${status === "sending" && html`<progress max=${bytesTotal || 1} value=${bytesDone} aria-label=${`Uploading ${name}`}></progress>`}
    <div class="batch-state">
      <span class=${status === "failed" || failed.length ? "field-error" : "muted"}>${status === "waiting" ? "Waiting" : status === "sending" ? `${size(bytesDone)} of ${size(bytesTotal)}`
        : status === "cancelled" ? "Stopped" : failed.length && !split && !inTrash ? `${plural(failed.length, "file")} did not arrive` : status === "failed" ? "Failed" : summary(batch.results)}</span>
      ${saved > 0 && html`<span class="muted">${saved} saved</span>`}
      ${status !== "done" && html`<${Button} tone="quiet" title=${saved ? "Retry only unfinished files" : undefined} onClick=${act}>
        ${active ? "Stop" : status === "failed" ? "Try again" : "Continue"}<//>`}
      ${status === "failed" && (!failed.length || split || inTrash) && html`<span class="muted">${batch.error}</span>`}
    </div>
    ${inTrash && status === "failed" && html`<${Link} href=${urlFor("trash", store.info.id)}>Open the trash<//>`}
    ${failed.length > 0 && html`<ul class="batch-errors">${failed.slice(0, errorLimit).map((file) => html`<li><${Name}>${file.path.split("/").at(-1)}<//>: ${file.error}</li>`)}</ul>`}
    ${failed.length > errorLimit && html`<button type="button" class="link" onClick=${() => setErrorLimit((n) => n + 20)}>Show more errors</button>`}
  </div>`;
}
