import { html, useEffect, useLayoutEffect, useRef, useState } from "./html.js";
import { midSentence, plural, size, visibleName, when, whenExact, whenShort } from "./format.js";
import { isConflictCopy, kindOf } from "./kinds.js";
import { useStore } from "./store.js";
import { Actor, Icon, Name, describeActor, reason, toast } from "./ui.js";

/* How a file or folder looks in any list. */

export const ICONS = { folder: "folder", markdown: "text", text: "text", table: "table", code: "code", html: "code", image: "image", svg: "image", pdf: "pdf", audio: "audio", video: "video", archive: "archive", other: "other" };

export const EntryIcon = ({ entry }) => {
  const icon = ICONS[kindOf(entry)];
  return html`<${Icon} name=${icon} kind=${icon} />`;
};

const SMALL = /\.(png|jpe?g|gif)$/i;
const DRAWN = 256 << 10;

const isPicture = (entry) => entry.kind === "file" && ["image", "svg"].includes(kindOf(entry));

/** Where a small picture of an entry comes from, or "" when only its icon can be shown. */
export function thumbnailOf(api, entry) {
  if (!isPicture(entry) || !entry.size || !(entry.rev > 0)) return "";
  if (SMALL.test(entry.name)) return api.thumbnailURL(entry.id, entry.rev);
  // The server does not read these kinds. The browser can, so a light file is its own thumbnail.
  return entry.size <= DRAWN ? api.fileURL(entry.path, { rev: entry.rev, id: entry.id }) : "";
}

/** The picture itself in place of its icon. The name beside it says what it is. */
export function Thumbnail({ entry }) {
  const { api } = useStore();
  const url = thumbnailOf(api, entry);
  const [failed, setFailed] = useState("");
  if (!url || failed === url) return html`<${EntryIcon} entry=${entry} />`;
  return html`<span class="thumbnail"><img key=${url} src=${url} alt="" loading="lazy" decoding="async" draggable=${false} onError=${() => setFailed(url)} /></span>`;
}

/** The pictures of a folder where they say more than the names do, or null. */
export function albumOf(entries) {
  const pictures = entries.filter(isPicture);
  return pictures.length > 1 && pictures.length * 2 >= entries.length ? pictures : null;
}

/** A time that says more when pointed at. */
export const Time = ({ at, now, short = false }) => html`<time datetime=${at} title=${whenExact(at)}>${(short ? whenShort : when)(at, now)}</time>`;

/** "Priya Nair changed it 14 min ago". */
export function LastChange({ actor, time, me, now, verb = "changed it" }) {
  return html`<${Actor} actor=${actor} me=${me} /> ${verb} <time datetime=${time} title=${whenExact(time)}>${midSentence(when(time, now))}</time>`;
}

/** The mark on something an agent is writing right now. */
export const Live = ({ name }) => html`<i class="live" title=${`${name} is changing this`}><span class="offscreen">${name} is changing this</span></i>`;

export const actorName = (actor, me) => describeActor(actor, me).name;

/** The name in a list while it is being changed. */
export function RenameField({ entry, onRename, onDone }) {
  const field = useRef();
  // As it was when the person began, so that a name given by someone else meanwhile is noticed.
  const began = useRef(entry);
  const [busy, setBusy] = useState(false);
  const finished = useRef(false);
  useLayoutEffect(() => {
    const dot = entry.kind === "file" ? entry.name.lastIndexOf(".") : -1;
    field.current.focus();
    field.current.setSelectionRange(0, dot > 0 ? dot : entry.name.length);
  }, []);
  useEffect(() => () => { finished.current = true; }, []);
  const finish = (after) => {
    if (finished.current) return;
    finished.current = true;
    onDone(after);
  };
  const save = async () => {
    if (finished.current || busy) return;
    const name = field.current.value.trim();
    if (!name || name === began.current.name) return finish();
    setBusy(true);
    try {
      finish(await onRename(began.current, name));
    } catch (error) {
      // The list can be ahead of the warning or still catching up to it.
      if (error.renamed) began.current = error.renamed;
      setBusy(false);
      toast(reason(error), { tone: "error" });
      field.current?.focus();
    }
  };
  return html`<input class="rename" ref=${field} defaultValue=${entry.name} aria-label=${`New name for ${entry.name}`} autocomplete="off" spellcheck=${false} readonly=${busy}
    onKeyDown=${(event) => {
      event.stopPropagation();
      if (event.isComposing) return;
      if (event.key === "Enter") { event.preventDefault(); save(); }
      if (event.key === "Escape") { event.preventDefault(); finish(); }
    }}
    onBlur=${save} />`;
}

export function EntryName({ entry, href, children }) {
  const copy = entry.kind === "file" && (entry.copy_of || isConflictCopy(entry.name));
  return html`<${Thumbnail} entry=${entry} />
    <a class="name" href=${href} title=${visibleName(entry.name)} tabindex="-1" draggable=${false}><${Name}>${entry.name}<//></a>
    ${copy && html`<span class="second" title="Second version"><span class="muted">second version</span><${Icon} name="versions" /></span>`}${children}`;
}

const PICKED = 100;

/** What a group of selected items holds, so that a wrong one is noticed before they are moved or deleted. */
export function PickedList({ entries }) {
  const more = entries.length - PICKED;
  return html`<ul class="short picked-list" aria-label="Selected items">
    ${entries.slice(0, PICKED).map((entry) => html`<li key=${entry.id}><${EntryIcon} entry=${entry} /><${Name}>${entry.name}<//>
      <span class="look-size">${entry.kind === "file" && size(entry.size)}</span></li>`)}
    ${more > 0 && html`<li class="muted">and ${plural(more, "more item")}</li>`}</ul>`;
}
