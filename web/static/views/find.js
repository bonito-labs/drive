import { html, useLayoutEffect, useRef, useState } from "../lib/html.js";
import { IconButton } from "../lib/ui.js";

// Avoid constructing an unbounded pattern if a whole document is pasted.
const MAX_QUERY = 4096;

function matchesOf(text, query) {
  if (!query || query.length > MAX_QUERY) return [];
  const pattern = new RegExp(query.replace(/[\\^$.*+?()[\]{}|]/g, "\\$&"), "giu");
  const offsets = [];
  for (let match; (match = pattern.exec(text));) offsets.push(match.index);
  return offsets;
}

// Even a short file can have thousands of matches for a single letter.
function atOrAfter(offsets, start) {
  let lo = 0;
  let hi = offsets.length;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if (offsets[mid] < start) lo = mid + 1;
    else hi = mid;
  }
  return lo;
}

const MIRRORED = ["direction", "font", "fontKerning", "fontVariantLigatures", "letterSpacing", "lineHeight", "overflowWrap", "padding", "tabSize", "textAlign", "textIndent", "textRendering", "textTransform", "whiteSpace", "wordBreak", "wordSpacing"];

/** Measure only through the requested match. Later steps reuse the prefix. */
function fill(mirror, value, through) {
  if (mirror.value !== value) {
    mirror.value = value;
    mirror.textContent = "";
    mirror.next = 0;
  }
  for (let start = mirror.next; start <= through && start <= value.length;) {
    let end = value.indexOf("\n", start + 4096);
    if (end < 0) end = value.length;
    const text = value.slice(start, end);
    const block = mirror.appendChild(document.createElement("div"));
    // A last line that is empty takes no room without a newline of its own.
    block.textContent = !text || text.endsWith("\n") ? `${text}\n` : text;
    block.start = start;
    start = end + 1;
    mirror.next = start;
  }
}

/** A textarea cannot say where its characters are, nor show a selection without focus. A hidden copy laid out the same way can. */
function placesIn(area, mirror, [from, to]) {
  const style = getComputedStyle(area);
  for (const name of MIRRORED) mirror.style[name] = style[name];
  mirror.style.width = `${area.clientWidth}px`;
  // A textarea rounds each line down to the layout grid. Without the same, a long file drifts.
  const line = parseFloat(style.lineHeight);
  if (line) mirror.style.lineHeight = `${Math.floor(line * 64) / 64}px`;
  const { value } = area;
  fill(mirror, value, to);
  const at = (offset) => {
    const block = [...mirror.children].findLast((child) => child.start <= offset);
    return [block.firstChild, offset - block.start];
  };
  const range = document.createRange();
  range.setStart(...at(from));
  range.setEnd(...at(to));
  const origin = mirror.getBoundingClientRect();
  return Array.from(range.getClientRects(), (rect) => ({ x: rect.left - origin.left, y: rect.top - origin.top, width: rect.width, height: rect.height }));
}

/** Scrolls only as far as it must, and then leaves some of the text around the place in sight. */
function reveal(area, { x, y, width, height }) {
  if (y < area.scrollTop + 4 || y + height > area.scrollTop + area.clientHeight - 4) area.scrollTop = y - area.clientHeight / 3;
  if (x < area.scrollLeft || x + width > area.scrollLeft + area.clientWidth) {
    area.scrollLeft = x + width < area.clientWidth ? 0 : x - area.clientWidth / 3;
  }
}

export function Find({ doc, area, ask, handle, onKeys, onClose }) {
  const [query, setQuery] = useState(doc.query ?? "");
  const [, setTurn] = useState(0);
  const input = useRef();
  const layer = useRef();
  const found = useRef({ text: null, query: null, matches: [] });
  /** The match that is marked, and the selection a new search starts from. */
  const shown = useRef(null);
  const origin = useRef();
  const redraw = () => setTurn((n) => n + 1);

  const remember = () => {
    const el = area.current;
    origin.current = { range: [el.selectionStart, el.selectionEnd, el.selectionDirection], top: el.scrollTop, left: el.scrollLeft };
  };

  const matches = (wanted = query) => {
    const text = area.current?.value ?? doc.text;
    const last = found.current;
    if (last.text !== text || last.query !== wanted) {
      if (last.text !== text) shown.current = null;
      found.current = { text, query: wanted, matches: matchesOf(text, wanted) };
    }
    return found.current.matches;
  };

  /** Marks stand where they are in the whole text, so scrolling only has to shift them together. */
  const follow = () => {
    const sheet = layer.current.lastChild;
    if (sheet) sheet.style.transform = `translate(${-area.current.scrollLeft}px, ${-area.current.scrollTop}px)`;
  };

  const draw = (scroll) => {
    const el = area.current;
    const box = layer.current;
    if (!box || !el) return;
    if (!box.firstChild) {
      box.appendChild(document.createElement("div")).className = "find-mirror";
      box.appendChild(document.createElement("div"));
    }
    const [mirror, sheet] = box.children;
    let places = [];
    if (shown.current) {
      Object.assign(box.style, { top: `${el.offsetTop}px`, left: `${el.offsetLeft}px`, width: `${el.clientWidth}px`, height: `${el.clientHeight}px` });
      places = placesIn(el, mirror, shown.current);
      if (scroll && places[0]) reveal(el, places[0]);
    }
    while (sheet.children.length > places.length) sheet.lastChild.remove();
    places.forEach(({ x, y, width, height }, i) => {
      const mark = sheet.children[i] ?? sheet.appendChild(document.createElement("div"));
      mark.className = "find-mark";
      Object.assign(mark.style, { left: `${x}px`, top: `${y}px`, width: `${width}px`, height: `${height}px` });
    });
    follow();
  };

  const go = (match) => {
    shown.current = match;
    const el = area.current;
    el.setSelectionRange(...(match ?? origin.current.range));
    if (!match) {
      el.scrollTop = origin.current.top;
      el.scrollLeft = origin.current.left;
    }
    draw(true);
    redraw();
  };

  const search = (wanted) => {
    doc.query = wanted.length > MAX_QUERY ? "" : wanted;
    setQuery(wanted);
    const all = matches(wanted);
    const from = all[atOrAfter(all, origin.current.range[0])] ?? all[0];
    go(from == null ? null : [from, from + wanted.length]);
  };

  const step = (by) => {
    const all = matches();
    if (!all.length) return;
    const { selectionStart, selectionEnd } = area.current;
    const i = by > 0 ? atOrAfter(all, selectionEnd) : atOrAfter(all, selectionStart) - 1;
    const from = all[(i + all.length) % all.length];
    go([from, from + query.length]);
    remember();
  };

  useLayoutEffect(() => {
    handle.current = {
      step,
      leave() {
        const el = area.current;
        const { selectionStart, selectionEnd, selectionDirection } = el;
        el.focus({ preventScroll: true });
        el.setSelectionRange(selectionStart, selectionEnd, selectionDirection);
      },
    };
  });

  useLayoutEffect(() => {
    const el = area.current;
    const { selectionStart: from, selectionEnd: to } = el;
    remember();
    const picked = el.value.slice(from, to);
    const wanted = picked && picked.length <= 200 && !picked.includes("\n") ? picked : doc.query ?? "";
    input.current.value = wanted;
    input.current.focus();
    input.current.select();
    search(wanted);
  }, [ask]);

  useLayoutEffect(() => {
    const el = area.current;
    // Typing in the text leaves the mark behind. The next step starts from the caret.
    const forget = () => {
      shown.current = null;
      remember();
      draw();
      redraw();
    };
    const watch = new ResizeObserver(() => draw());
    watch.observe(el);
    el.addEventListener("input", forget);
    el.addEventListener("focus", forget);
    el.addEventListener("scroll", follow);
    return () => {
      watch.disconnect();
      el.removeEventListener("input", forget);
      el.removeEventListener("focus", forget);
      el.removeEventListener("scroll", follow);
    };
  }, []);

  // A newer version or a notice can change the text or move it.
  useLayoutEffect(() => {
    matches();
    draw();
  });

  const all = matches();
  const at = shown.current ? atOrAfter(all, shown.current[0]) : -1;
  const count = !query ? "" : query.length > MAX_QUERY ? "Shorten search" : !all.length ? "No matches"
    : at >= 0 ? `${at + 1} of ${all.length}` : `${all.length} ${all.length === 1 ? "match" : "matches"}`;
  // The buttons leave focus where it was, so the keys keep working after a click.
  const stay = (event) => event.preventDefault();

  return html`<div class="find" role="search" aria-label="Find in text" onKeyDown=${onKeys}>
      <label class="find-field"><input ref=${input} type="text" aria-label="Find in text" placeholder="Find" autocomplete="off" autocapitalize="off" autocorrect="off" spellcheck=${false}
        onFocus=${remember}
        onInput=${(event) => search(event.target.value)}
        onKeyDown=${(event) => {
          if (event.key !== "Enter" || event.isComposing) return;
          event.preventDefault();
          step(event.shiftKey ? -1 : 1);
        }} />
      <span class="find-count" role="status">${count}</span></label>
      <${IconButton} name="up" label="Previous match" disabled=${!all.length} onMouseDown=${stay} onClick=${() => step(-1)} />
      <${IconButton} name="down" label="Next match" disabled=${!all.length} onMouseDown=${stay} onClick=${() => step(1)} />
      <${IconButton} name="close" label="Close find" onClick=${onClose} />
    </div>
    <div ref=${layer} class="find-layer" aria-hidden="true"></div>`;
}
