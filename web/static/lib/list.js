import { html, memo, useEffect, useLayoutEffect, useMemo, useRef, useState } from "./html.js";
import { useRowSpacing, useWidths } from "./preferences.js";
import { Icon, IconButton } from "./ui.js";
import { visibleName } from "./format.js";

/* The one list: files, search results, activity, the trash and what needs a person. It behaves like a list on a Mac.
   Only the rows on screen exist, so 10,000 of them scroll as smoothly as ten. */

const HEAD = 28;
const SECTION = 36;
/** The part of a heading that stays at the top, as tall as the column titles. */
const PINNED = 28;
const SPARE = 16;
const STEP = 8;
const NARROW = 400;
const TYPING = 900;
const RENAME_AFTER = 550;

/** What was selected and how far the list was scrolled, by a key of the caller's. */
const places = new Map();
export const placeOf = (key) => places.get(key);
export const setPlace = (key, value) => places.set(key, value);

function widthOf(width, otherwise) {
  return Number.isInteger(width) && width >= 48 && width <= 360 ? width : otherwise;
}

// Saved positions are in rows, including a fraction of the first visible row.
// Section labels stay short even when the entries use two lines.
function rowPositions(rows) {
  if (!rows.some((row) => row.heading !== undefined)) {
    return { y: (index, height) => index * height, atY: (px, height) => px / height };
  }
  const sections = new Uint32Array(rows.length + 1);
  rows.forEach((row, i) => { sections[i + 1] = sections[i] + Number(row.heading !== undefined); });
  const y = (index, height) => {
    const i = Math.max(0, Math.min(Math.floor(index), rows.length));
    const top = i * height - sections[i] * (height - SECTION);
    return top + (index - i) * (rows[i]?.heading === undefined ? height : SECTION);
  };
  const atY = (px, height) => {
    let lo = 0, hi = rows.length;
    while (lo + 1 < hi) {
      const mid = Math.floor((lo + hi) / 2);
      if (y(mid, height) <= px) lo = mid;
      else hi = mid;
    }
    return lo + (px - y(lo, height)) / (y(lo + 1, height) - y(lo, height));
  };
  return { y, atY };
}

/**
 * @param {{
 *   label: string, rows: {id: string, heading?: string}[],
 *   columns: {id: string, label: string | object, width?: number, min?: number, end?: boolean, sort?: "ascending" | "descending", cell: (row: any, editing: boolean, two: boolean) => any}[],
 *   picked: Set<string>, onPick: (ids: Set<string>, options?: {all: boolean}) => void, nameOf: (row: any) => string,
 *   sort?: {by: string, reversed: boolean}, onSort?: (sort: object) => void,
 *   onOpen?: (row: any) => void, onLook?: (row: any) => void, onMenu?: (rows: any[], place: any) => void, onRename?: (row: any) => void,
 *   useRow?: (row: any) => [string, object], editing?: string,
 *   place?: string, handle?: {current: any}, single?: boolean, openOnClick?: boolean, steady?: boolean, sections?: boolean, tall?: boolean | "always", onEnd?: () => void, onWindow?: (from: number, to: number) => void, class?: string,
 * }} props
 *   The first column takes the room that is left. `min` hides a column in a list narrower than that. Rows are drawn again when `columns` is another array. `openOnClick` opens on a single click. `useRow` is a hook that adds to a row.
 *   `steady` keeps the rows in view where they are when others arrive above them. `sections` keeps the heading of the rows in view at the top. `tall` gives a row two lines in a narrow list, or always, and tells the cells so: what the hidden columns said goes under the name, in `Lines`. `onEnd` hears that the last rows are near.
 */
export function List({
  label, rows, columns, picked, onPick, nameOf, sort, onSort, onOpen, onLook, onMenu, onRename, useRow, editing, place = "", handle,
  single = false, openOnClick = false, steady = false, sections = false, tall = false, onEnd, onWindow, class: extra = "",
}) {
  const head = columns.some((column) => column.label) ? HEAD : 0;
  const scroller = useRef();
  const [size, setSize] = useState({ width: 0, height: 800 });
  const two = tall === "always" || tall && size.width > 0 && size.width < NARROW;
  const height = (two ? 48 : 32) + useRowSpacing();
  const { y, atY } = useMemo(() => rowPositions(rows), [rows]);
  const scroll = useRef({ offset: 0, height });
  const [first, setFirst] = useState(0);
  const [active, setActive] = useState(() => places.get(place)?.active);
  const [widths, setWidths] = useWidths("bonito.columns");
  const [, resized] = useState(0);
  const anchor = useRef(places.get(place)?.anchor ?? active);
  const typed = useRef({ text: "", at: 0 });
  const wantsFocus = useRef(false);
  const restored = useRef(false);
  const indexes = useMemo(() => new Map(rows.map((row, i) => [row.id, i])), [rows]);
  const start = useMemo(() => Math.max(0, rows.findIndex((row) => row.heading === undefined)), [rows]);
  const headings = useMemo(() => (sections ? rows.flatMap((row, i) => (row.heading === undefined ? [] : [i])) : []), [rows, sections]);
  const pinned = headings.length ? PINNED : 0;
  const last = useRef(0);
  // Keep the edited row mounted even if F2 came before the first arrow key.
  // When a row goes away, its successor takes the same position.
  const at = indexes.get(editing || active) ?? Math.max(start, Math.min(last.current, rows.length - 1));
  last.current = at;

  useLayoutEffect(() => {
    const el = scroller.current;
    const measure = () => setSize((old) => (old.width === el.clientWidth && old.height === el.clientHeight ? old : { width: el.clientWidth, height: el.clientHeight }));
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(el);
    return () => observer.disconnect();
  }, []);

  useLayoutEffect(() => {
    if (restored.current || !rows.length) return;
    restored.current = true;
    const known = places.get(place);
    if (known?.offset) restoreScroll(known);
    else if (known?.active) inView(at);
    else onScroll();
  }, [rows.length]);
  // Before the page can change, since the click that selects may also open.
  useLayoutEffect(() => {
    if (!picked.size) anchor.current = active;
    if (place && restored.current) places.set(place, { ...places.get(place), picked, active, anchor: anchor.current });
  }, [place, picked, active]);

  const onScroll = () => {
    if (!scroller.current) return; // The row may have opened before the browser delivered the scroll.
    const offset = atY(scroller.current.scrollTop, height);
    scroll.current = { offset, height };
    if (place && restored.current) places.set(place, { ...places.get(place), offset, height });
    setFirst(Math.floor(offset / STEP) * STEP);
  };

  const from = Math.max(0, Math.min(first, rows.length - 1) - SPARE);
  const to = Math.min(rows.length, Math.ceil(atY(y(first, height) + size.height, height)) + STEP + SPARE);
  const shown = useMemo(() => {
    const out = [];
    for (let i = from; i < to; i++) out.push(i);
    if (rows.length && at < from) out.unshift(at);
    else if (at >= to && at < rows.length) out.push(at);
    const section = headings.findLast((i) => i <= from);
    if (section < from) out.unshift(section);
    return out;
  }, [from, to, at, rows.length, headings]);

  const top = useRef(null);
  useLayoutEffect(() => {
    const el = scroller.current;
    const index = steady && el.scrollTop > 0 && top.current ? indexes.get(top.current.id) : undefined;
    if (index !== undefined && height === top.current.height) {
      const shift = y(index, height) - top.current.y;
      if (shift) el.scrollTop += shift;
    }
  }, [rows]);
  useLayoutEffect(() => {
    const index = Math.min(rows.length - 1, Math.floor(atY(scroller.current?.scrollTop ?? 0, height)));
    top.current = rows[index] ? { id: rows[index].id, y: y(index, height), height } : null;
  });
  useEffect(() => { onWindow?.(from, to); }, [onWindow, from, to]);
  useEffect(() => { if (rows.length && to >= rows.length - 20) onEnd?.(); }, [to, rows.length]);

  const inView = (index) => {
    const el = scroller.current;
    const start = y(index, height), end = y(index + 1, height) + head;
    if (start - pinned < el.scrollTop) el.scrollTop = start - (pinned && rows[index - 1]?.heading !== undefined ? SECTION : pinned);
    else if (end > el.scrollTop + el.clientHeight) el.scrollTop = end - el.clientHeight + 6;
    onScroll();
  };

  // Spacing can change here or while a file is open. Keep a visible selection in view.
  const restoreScroll = (before) => {
    const el = scroller.current;
    const visible = at >= before.offset && y(at + 1, before.height) - y(before.offset, before.height) + head <= el.clientHeight;
    el.scrollTop = y(before.offset, height);
    if (before.height !== height && visible && picked.has(active)) inView(at);
    else onScroll();
  };
  useLayoutEffect(() => {
    if (scroll.current.height !== height) restoreScroll(scroll.current);
  }, [height]);

  const previousSort = useRef(sort);
  useLayoutEffect(() => {
    if (previousSort.current !== sort && picked.has(active)) inView(at);
    previousSort.current = sort;
  }, [sort]);

  // A row that was deleted or moved takes the focus with it. The row now in its place gets it.
  const held = scroller.current?.contains(document.activeElement);
  useLayoutEffect(() => {
    if (!wantsFocus.current && !(held && !scroller.current.contains(document.activeElement))) return;
    wantsFocus.current = false;
    const row = scroller.current.querySelector(`[data-index="${at}"]`);
    // Reordering a row can blur its input while the rename is still saving.
    const field = editing && row?.querySelector("input");
    if (field) field.focus();
    else row?.focus({ preventScroll: true });
  });
  const focusActive = () => {
    wantsFocus.current = true;
    // Moving to the row already active still needs a render to give it focus.
    resized((n) => n + 1);
  };

  const between = (a, b) => {
    const ids = new Set();
    for (let i = Math.min(a, b); i <= Math.max(a, b); i++) if (rows[i].heading === undefined) ids.add(rows[i].id);
    return ids;
  };
  const choose = (index, { extend = false, toggle = false } = {}) => {
    const row = rows[index];
    if (!row || row.heading !== undefined) return;
    if (extend && !single) {
      // The first Shift, or a missing anchor, starts a range at the active row.
      const fixed = indexes.get(anchor.current) ?? at;
      anchor.current = rows[fixed].id;
      onPick(between(fixed, index));
    } else {
      anchor.current = row.id;
      if (toggle && !single) {
        const next = new Set(picked);
        if (!next.delete(row.id)) next.add(row.id);
        onPick(next);
      } else if (picked.size !== 1 || !picked.has(row.id)) onPick(new Set([row.id]));
    }
    setActive(row.id);
  };
  const move = (index, extend = false) => {
    choose(index, { extend });
    inView(index);
  };
  /** Moves by rows, skipping headings. */
  const step = (by, extend = false) => {
    let next = picked.size || by > 1 || by < -1 ? Math.max(0, Math.min(rows.length - 1, at + by)) : at;
    const way = by < 0 ? -1 : 1;
    while (rows[next]?.heading !== undefined && rows[next + way]) next += way;
    while (rows[next]?.heading !== undefined && rows[next - way]) next -= way;
    move(next, extend);
    return rows[next];
  };
  const selection = () => rows.filter((row) => picked.has(row.id));
  const menuAt = (index, anchor) => {
    const row = rows[index];
    if (!picked.has(row.id)) choose(index);
    else setActive(row.id);
    onMenu(picked.has(row.id) ? selection() : [row], anchor);
  };

  if (handle) {
    handle.current = {
      step,
      focus: () => scroller.current.focus({ preventScroll: true }),
      focusRow: (id) => {
        const index = indexes.get(id);
        const el = scroller.current;
        if (index !== undefined) {
          // Center the returning row so nearby entries are visible.
          el.scrollTop = y(index + 0.5, height) - (el.clientHeight - head) / 2;
          onScroll();
        }
        const firstVisible = Math.max(0, Math.ceil(atY(el.scrollTop + pinned, height)));
        const visible = at >= firstVisible && y(at + 1, height) + head <= el.scrollTop + el.clientHeight;
        const row = rows[index ?? (visible ? at : firstVisible)];
        if (!row) return;
        setActive(row.id);
        focusActive();
      },
      reveal: (id, focus = true) => {
        const index = indexes.get(id);
        if (index === undefined) return false;
        choose(index);
        inView(index);
        wantsFocus.current = focus;
        return true;
      },
    };
  }

  const onKeyDown = (event) => {
    if (event.target.closest("button, input") || !rows.length) return;
    events.cancelRename();
    const command = event.metaKey || event.ctrlKey;
    const { key } = event;
    const row = rows[at];
    const page = Math.max(1, Math.floor((size.height - head) / height) - 1);
    const by = { ArrowDown: 1, ArrowUp: -1, PageDown: page, PageUp: -page, Home: -rows.length, End: rows.length }[key];
    // A key that moves or acts ends the word being typed, so that Space looks again.
    if (key.length > 1 && key !== "Shift") typed.current = { text: "", at: 0 };
    if (by !== undefined && !command && !event.altKey) {
      step(by, event.shiftKey);
      focusActive();
    } else if ((key === "Enter" && !command) || (key === "ArrowDown" && command)) onOpen?.(row);
    else if (key === " " && !typed.current.text && onLook) onLook(row);
    else if (command && key.toLowerCase() === "a" && !single) onPick(between(0, rows.length - 1), { all: true });
    else if (key === "Escape" && picked.size) onPick(new Set());
    else if (key === "F2" && onRename) onRename(row);
    else if ((key === "ContextMenu" || (event.shiftKey && key === "F10")) && onMenu) {
      const box = scroller.current.querySelector(`[data-index="${at}"]`).getBoundingClientRect();
      menuAt(at, { x: box.left + 24, y: box.bottom });
    } else if (key.length === 1 && !command && !event.altKey && key !== "/") {
      const fresh = event.timeStamp - typed.current.at > TYPING;
      const text = (fresh ? "" : typed.current.text) + key;
      typed.current = { text, at: event.timeStamp };
      setTimeout(() => { if (typed.current.text === text) typed.current = { text: "", at: 0 }; }, TYPING);
      const prefix = text.toLocaleLowerCase();
      const match = rows.findIndex((one) => one.heading === undefined && nameOf(one).toLocaleLowerCase().startsWith(prefix));
      if (match >= 0) {
        move(match);
        focusActive();
      }
    } else return;
    event.preventDefault();
  };

  // One object for all rows, so that a row is drawn again only when it changed.
  const act = useRef({}).current;
  Object.assign(act, { choose, openOnClick, rows, picked, onOpen, onRename, menuAt: onMenu && menuAt });
  const events = useMemo(() => rowEvents(act), []);
  const visible = useMemo(() => columns.filter((column) => !column.min || size.width >= column.min)
    .map((column) => column.id === "changed" ? { ...column, end: true } : column), [columns, size.width]);
  // A width saved on a wide display is a preference. Keep the name readable as the pane narrows.
  const descending = (column) => column.sort === (sort.reversed ? "ascending" : "descending");
  const template = visible.map((column, i) => i
    ? `minmax(48px, ${widthOf(widths?.[column.id], column.width)}px)`
    : "minmax(clamp(112px, 50%, 180px), 1fr)").join(" ");

  return html`<div class=${`list ${extra} ${two ? "tall" : ""} ${pinned ? "sections" : ""} ${onMenu ? "with-actions" : ""}`} role="grid" aria-label=${label} aria-multiselectable=${!single} aria-rowcount=${rows.length + (head ? 1 : 0)} tabindex="-1"
      ref=${scroller} style=${{ "--template": template, "--row": `${height}px` }} onScroll=${onScroll} onKeyDown=${onKeyDown}
      onPointerDown=${(event) => !event.target.closest(".row, .columns") && picked.size && event.button === 0 && onPick(new Set())}>
    ${head > 0 && html`<div class="columns" role="row" aria-rowindex="1">${visible.map((column, i) => html`<div role="columnheader" key=${column.id} class=${column.end ? "end" : ""}
        aria-sort=${!column.sort ? undefined : sort.by !== column.id ? "none" : descending(column) ? "descending" : "ascending"}>
      ${i > 0 && html`<${Grip} onWidth=${(width) => setWidths({ ...widths, [column.id]: width })} />`}
      ${column.sort ? html`<button type="button" onClick=${() => onSort({ by: column.id, reversed: sort.by === column.id && !sort.reversed })}><span>${column.label}</span>${sort.by === column.id && html`<${Icon} name=${descending(column) ? "down" : "up"} />`}</button>`
        : html`<span>${column.label}</span>`}</div>`)}</div>`}
    <div class="rows" role="rowgroup" style=${{ height: `${y(rows.length, height)}px` }}>
      ${shown.map((index) => html`<${Row} key=${rows[index].id} row=${rows[index]} index=${index} top=${y(index, height)} columns=${visible} picked=${picked.has(rows[index].id)}
        section=${pinned && rows[index].heading !== undefined ? y(headings.find((i) => i > index) ?? rows.length, height) - y(index, height) : 0}
        tab=${index === at} editing=${editing === rows[index].id} events=${events} useRow=${useRow} two=${two}
        actionName=${onMenu && rows[index].heading === undefined && (picked.size > 1 && picked.has(rows[index].id)
          ? "Actions for selected items" : `Actions for ${visibleName(nameOf(rows[index]))}`)} />`)}
    </div>
  </div>`;
}

/** On a Mac, Control-click opens the context menu. Let that menu choose its own targets. */
export function mouseSelection(event, platform = navigator.platform) {
  if (event.pointerType !== "mouse" || event.button !== 0 || (event.ctrlKey && platform.startsWith("Mac"))) return null;
  return { extend: event.shiftKey, toggle: event.metaKey || event.ctrlKey };
}

function rowEvents(act) {
  let fresh = false;
  let timer;
  const rowAt = (event) => Number(event.currentTarget.dataset.index);
  const inner = (event) => event.target.closest("button, input");
  return {
    // The selection follows the press, not the release, as everywhere on a Mac.
    onPointerDown(event) {
      clearTimeout(timer);
      const mods = mouseSelection(event);
      if (!mods || inner(event)) return;
      const index = rowAt(event);
      fresh = !act.picked.has(act.rows[index].id);
      if (fresh || mods.extend || mods.toggle) act.choose(index, mods);
    },
    onClick(event) {
      if (inner(event)) return;
      event.preventDefault();
      const index = rowAt(event);
      const row = act.rows[index];
      const mods = event.shiftKey || event.metaKey || event.ctrlKey;
      if (act.openOnClick && !mods) return act.onOpen?.(row);
      if (mods) return;
      const named = event.target.closest("a");
      if (!act.picked.has(row.id) || act.picked.size > 1) act.choose(index);
      else if (!fresh && event.detail === 1 && named && act.onRename) {
        const element = event.currentTarget;
        timer = setTimeout(() => {
          if (document.activeElement === element && act.picked.size === 1 && act.picked.has(row.id)) act.onRename(row);
        }, RENAME_AFTER);
      }
    },
    onDblClick(event) {
      clearTimeout(timer);
      if (inner(event) || act.openOnClick) return;
      act.onOpen?.(act.rows[rowAt(event)]);
    },
    onContextMenu(event) {
      if (!act.menuAt || event.target.closest("input")) return;
      event.preventDefault();
      clearTimeout(timer);
      act.menuAt(rowAt(event), { x: event.clientX, y: event.clientY });
    },
    onActions(event) {
      clearTimeout(timer);
      const button = event.currentTarget;
      const row = button.closest('[role="row"]');
      row.focus({ preventScroll: true });
      act.menuAt(Number(row.dataset.index), button);
    },
    onFocusIn(event) {
      if (event.target.tagName === "A") event.currentTarget.focus({ preventScroll: true });
    },
    cancelRename() { clearTimeout(timer); },
  };
}

const Row = memo(({ row, index, top, section, columns, picked, tab, editing, events, useRow, two, actionName }) => {
  const [extra, { onDragStart, ...props }] = useRow ? useRow(row) : ["", {}];
  const style = { transform: `translateY(${top}px)` };
  if (row.heading !== undefined) {
    const heading = (place) => html`<div class="row heading" role="row" style=${{ ...place, height: `${SECTION}px` }}><div role="gridcell">${row.heading}</div></div>`;
    // Sticky positioning does not see a transform.
    return section ? html`<div class="section" role="presentation" style=${{ top: `${top}px`, height: `${section}px` }}>${heading()}</div>` : heading(style);
  }
  return html`<div class=${`row ${picked ? "picked" : ""} ${extra}`} role="row" aria-rowindex=${index + 2} aria-selected=${picked} data-index=${index}
      tabindex=${tab ? 0 : -1} style=${style} ...${props} onPointerDown=${events.onPointerDown} onClick=${events.onClick} onDblClick=${events.onDblClick}
      onContextMenu=${events.onContextMenu} onFocusIn=${events.onFocusIn} onDragStart=${(event) => { events.cancelRename(); onDragStart?.(event); }}>
    ${columns.map((column, i) => html`<div role="gridcell" class=${`cell cell-${column.id} ${column.end ? "end" : ""}`}>
      ${column.cell(row, editing, two)}
      ${i === 0 && actionName && !editing && html`<${IconButton} class="row-menu" name="more" label=${actionName}
        aria-haspopup="menu" tabindex="-1" onClick=${events.onActions} />`}
    </div>`)}
  </div>`;
});

/** A name with what the other columns would say under it. */
export const Lines = ({ under, children }) => html`<span class="lines">${children}<span class="under">${under}</span></span>`;

/** The line between two column titles, which can be dragged. */
function Grip({ onWidth }) {
  const drag = (event) => {
    if (event.buttons !== 1) return;
    const { x, width } = event.currentTarget.start;
    onWidth(Math.round(Math.max(48, Math.min(360, width - (event.clientX - x)))));
  };
  return html`<i class="grip" aria-hidden="true" onPointerMove=${drag} onDblClick=${() => onWidth(undefined)}
    onPointerDown=${(event) => {
      event.currentTarget.setPointerCapture(event.pointerId);
      event.currentTarget.start = { x: event.clientX, width: event.currentTarget.parentElement.clientWidth };
    }}></i>`;
}
