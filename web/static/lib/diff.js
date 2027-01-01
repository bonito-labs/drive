import { EMOJI } from "./format.js";

const WORK_LIMIT = 4_000_000;
const WORD_LIMIT = 4000;

/** @typedef {{kind: "same"|"add"|"del", a?: number, b?: number, text: string}} Row */
/** @typedef {{kind: "fold", count: number, rows: Row[]}} Fold */

function splitLines(text) {
  const lines = text.split("\n");
  const ended = lines[lines.length - 1] === "";
  if (ended) lines.pop();
  let crlf = 0;
  for (let i = 0; i < lines.length; i++) {
    if ((ended || i < lines.length - 1) && lines[i].endsWith("\r")) {
      lines[i] = lines[i].slice(0, -1);
      crlf++;
    }
  }
  return { lines, ended, crlf, breaks: lines.length - (ended ? 0 : 1) };
}

function trim(a, b, r, emit) {
  let [a0, a1, b0, b1] = r;
  while (a0 < a1 && b0 < b1 && a[a0] === b[b0]) emit(a0++, b0++);
  let tail = 0;
  while (a0 < a1 && b0 < b1 && a[a1 - 1] === b[b1 - 1]) {
    a1--;
    b1--;
    tail++;
  }
  return { a0, a1, b0, b1, tail };
}

// Myers' middle snake, giving up once the shared work budget is spent.
function middle(a, b, a0, a1, b0, b1, budget) {
  const n = a1 - a0, m = b1 - b0;
  const delta = n - m;
  const odd = (delta & 1) !== 0;
  const max = Math.min((n + m + 1) >> 1, Math.ceil(Math.sqrt(2 * budget.left)) + 1);
  const off = max + 1;
  const fwd = new Int32Array(2 * max + 3);
  const back = new Int32Array(2 * max + 3);
  for (let d = 0; d <= max && budget.left > 0; d++) {
    for (let k = -d; k <= d; k += 2) {
      let x = k === -d || (k !== d && fwd[off + k - 1] < fwd[off + k + 1]) ? fwd[off + k + 1] : fwd[off + k - 1] + 1;
      let y = x - k;
      const x0 = x;
      while (x < n && y < m && a[a0 + x] === b[b0 + y]) {
        x++;
        y++;
      }
      fwd[off + k] = x;
      budget.left -= 1 + x - x0;
      const other = delta - k;
      if (odd && other >= 1 - d && other <= d - 1 && x + back[off + other] >= n) return [a0 + x, b0 + y];
    }
    for (let k = -d; k <= d; k += 2) {
      let x = k === -d || (k !== d && back[off + k - 1] < back[off + k + 1]) ? back[off + k + 1] : back[off + k - 1] + 1;
      let y = x - k;
      const x0 = x;
      while (x < n && y < m && a[a1 - 1 - x] === b[b1 - 1 - y]) {
        x++;
        y++;
      }
      back[off + k] = x;
      budget.left -= 1 + x - x0;
      const other = delta - k;
      if (!odd && other >= -d && other <= d && x + fwd[off + other] >= n) return [a1 - x, b1 - y];
    }
  }
  return null;
}

// Lines that occur once on each side, in the longest run that keeps both orders.
function anchors(a, b, a0, a1, b0, b1) {
  const seen = new Map();
  for (let i = a0; i < a1; i++) seen.set(a[i], seen.has(a[i]) ? -1 : i);
  const inB = new Map();
  for (let j = b0; j < b1; j++) inB.set(b[j], inB.has(b[j]) ? -1 : j);
  const pairs = [];
  for (const [value, i] of seen) {
    const j = inB.get(value);
    if (i >= 0 && j >= 0) pairs.push([i, j]);
  }
  pairs.sort((x, y) => x[0] - y[0]);
  const tops = [];
  const prev = [];
  for (let p = 0; p < pairs.length; p++) {
    let lo = 0, hi = tops.length;
    while (lo < hi) {
      const mid = (lo + hi) >> 1;
      if (pairs[tops[mid]][1] < pairs[p][1]) lo = mid + 1;
      else hi = mid;
    }
    prev[p] = lo ? tops[lo - 1] : -1;
    tops[lo] = p;
  }
  const out = [];
  for (let p = tops.length ? tops[tops.length - 1] : -1; p >= 0; p = prev[p]) out.push(pairs[p]);
  return out.reverse();
}

function solve(a, b, range, budget, emit) {
  const { a0, a1, b0, b1, tail } = trim(a, b, range, emit);
  if (a0 < a1 && b0 < b1) {
    const split = budget.left > 0 ? middle(a, b, a0, a1, b0, b1, budget) : null;
    if (split) {
      solve(a, b, [a0, split[0], b0, split[1]], budget, emit);
      solve(a, b, [split[0], a1, split[1], b1], budget, emit);
    } else {
      coarse(a, b, [a0, a1, b0, b1], emit);
    }
  }
  for (let t = 0; t < tail; t++) emit(a1 + t, b1 + t);
}

function coarse(a, b, [a0, a1, b0, b1], emit) {
  let x = a0, y = b0;
  for (const [i, j] of [...anchors(a, b, a0, a1, b0, b1), [a1, b1]]) {
    if (i < x || j < y) continue;
    const gap = trim(a, b, [x, i, y, j], emit);
    for (let t = 0; t < gap.tail; t++) emit(gap.a1 + t, gap.b1 + t);
    if (i < a1) emit(i, j);
    x = i + 1;
    y = j + 1;
  }
}

/** Index pairs of equal items, in order. Items found on one side only are set aside first. */
function matches(a, b) {
  const inA = new Set(a), inB = new Set(b);
  const ai = [], bi = [];
  for (let i = 0; i < a.length; i++) if (inB.has(a[i])) ai.push(i);
  for (let j = 0; j < b.length; j++) if (inA.has(b[j])) bi.push(j);
  const x = ai.map((i) => a[i]), y = bi.map((j) => b[j]);
  const pairs = [];
  solve(x, y, [0, x.length, 0, y.length], { left: WORK_LIMIT }, (i, j) => pairs.push([ai[i], bi[j]]));
  return pairs;
}

/** @param {string} a old text @param {string} b new text @returns {Row[]} */
export function diffLines(a, b) {
  const x = splitLines(a).lines, y = splitLines(b).lines;
  const rows = [];
  let i = 0, j = 0;
  for (const [mi, mj] of [...matches(x, y), [x.length, y.length]]) {
    for (; i < mi; i++) rows.push({ kind: "del", a: i + 1, text: x[i] });
    for (; j < mj; j++) rows.push({ kind: "add", b: j + 1, text: y[j] });
    if (mi < x.length) rows.push({ kind: "same", a: ++i, b: ++j, text: y[mj] });
  }
  return rows;
}

/**
 * Differences the rows cannot show: line endings and the final newline.
 * @param {string} a
 * @param {string} b
 * @param {boolean} [cut] only the start of one or both files was read
 * @returns {string[]}
 */
export function diffNotes(a, b, cut = false) {
  if (a === b) return [];
  const x = splitLines(a), y = splitLines(b);
  const notes = [];
  const style = (s) => (s.crlf === 0 ? "LF" : s.crlf === s.breaks ? "CRLF" : "mixed");
  const restyled = x.crlf !== y.crlf && x.breaks && y.breaks && style(x) !== style(y);
  if (restyled) {
    notes.push(`Line endings changed from ${style(x)} to ${style(y)}.`);
  }
  if (!cut && x.ended !== y.ended && x.lines.length && y.lines.length) {
    notes.push(y.ended ? "A newline was added at the end of the file." : "The new version has no newline at the end of the file.");
  }
  const sameLines = x.lines.length === y.lines.length && x.lines.every((line, i) => line === y.lines[i]);
  if (!cut && !notes.length && sameLines) notes.push("Only line endings differ.");
  else if (!restyled && (style(x) === "mixed" || style(y) === "mixed") && endingsChanged(a, b)) notes.push("Some line endings changed.");
  return notes;
}

// Match complete lines with their endings intact, so inserting a line beside
// an otherwise identical one does not count as changing the original.
function endingsChanged(a, b) {
  const x = a.split("\n").slice(0, -1), y = b.split("\n").slice(0, -1);
  const cr = (line) => line.endsWith("\r");
  let i = 0, j = 0;
  for (const [mi, mj] of [...matches(x, y), [x.length, y.length]]) {
    if (i < mi && j < mj) {
      const gone = x.slice(i, mi), came = y.slice(j, mj);
      if (gone.length === came.length) {
        if (gone.some((line, n) => cr(line) !== cr(came[n]))) return true;
      } else {
        // When lengths differ, check the styles in use and any lines
        // whose text stayed the same, without guessing which others pair.
        if (gone.some(cr) !== came.some(cr) || gone.every(cr) !== came.every(cr)) return true;
        const had = new Set(gone);
        if (came.some((line) => had.has(cr(line) ? line.slice(0, -1) : line + "\r"))) return true;
      }
    }
    i = mi + 1;
    j = mj + 1;
  }
  return false;
}

/**
 * @param {Row[]} rows
 * @param {number} [context] equal lines kept on each side of a change
 * @returns {(Row|Fold)[]}
 */
export function foldSame(rows, context = 3) {
  const out = [];
  for (let i = 0; i < rows.length; ) {
    if (rows[i].kind !== "same") {
      out.push(rows[i++]);
      continue;
    }
    let end = i;
    while (end < rows.length && rows[end].kind === "same") end++;
    const from = i === 0 ? i : Math.min(end, i + context);
    const to = end === rows.length ? end : Math.max(from, end - context);
    for (; i < from; i++) out.push(rows[i]);
    if (to - from > 1) {
      out.push({ kind: "fold", count: to - from, rows: rows.slice(from, to) });
      i = to;
    }
    for (; i < end; i++) out.push(rows[i]);
  }
  return out;
}

/** @param {Row[]} rows */
export function counts(rows) {
  let added = 0, removed = 0;
  for (const row of rows) {
    if (row.kind === "add") added++;
    else if (row.kind === "del") removed++;
  }
  return { added, removed };
}

function segments(tokens, kept) {
  const out = [];
  for (let i = 0; i < tokens.length; i++) {
    const changed = !kept.has(i);
    const last = out[out.length - 1];
    if (last && last.changed === changed) last.text += tokens[i];
    else out.push({ text: tokens[i], changed });
  }
  return out;
}

// Stop a word before a digit keycap so the emoji alternative can match it whole.
const WORD = new RegExp(EMOJI.source + "|" + /(?:(?![0-9]\uFE0F\u20E3)[\p{L}\p{M}\p{N}_])+|\s+|[^]/u.source, "gu");

/**
 * @param {string} oldLine
 * @param {string} newLine
 * @returns {{text: string, changed: boolean}[][]} segments of the old line, then of the new
 */
export function diffWords(oldLine, newLine) {
  const tokens = (line) => line.match(WORD) ?? [];
  const x = tokens(oldLine), y = tokens(newLine);
  if (x.length > WORD_LIMIT || y.length > WORD_LIMIT) {
    return [oldLine, newLine].map((text) => [{ text, changed: oldLine !== newLine }]);
  }
  const pairs = matches(x, y);
  return [segments(x, new Set(pairs.map((p) => p[0]))), segments(y, new Set(pairs.map((p) => p[1])))];
}
