const DELIMITERS = [",", ";", "\t", "|"];
const SAMPLE = 64 * 1024;

function fieldEnd(text, from, delimiter) {
  let i = from;
  while (i < text.length && text[i] !== delimiter && text[i] !== "\n" && text[i] !== "\r") i++;
  return i;
}

function ends(text, i, delimiter) {
  return i >= text.length || text[i] === delimiter || text[i] === "\n" || text[i] === "\r";
}

// The closing quote of a field opened at `from`, or where the search gave up.
function closing(text, from, delimiter) {
  for (let i = text.indexOf('"', from + 1); i >= 0; i = text.indexOf('"', i + 2)) {
    if (text[i + 1] === '"') continue;
    return { ok: ends(text, i + 1, delimiter), at: i };
  }
  return { ok: false, at: text.length };
}

function scan(text, delimiter, maxRows, protectedDelimiters) {
  const rows = [];
  let row = [];
  let i = 0;
  // Quotes before this point belong to a field that never closed properly.
  let broken = 0;
  while (i < text.length) {
    let field = null;
    if (text[i] === '"') {
      if (text[i + 1] === '"' && ends(text, i + 2, delimiter)) {
        field = "";
        i += 2;
      } else if (i >= broken) {
        const close = closing(text, i, delimiter);
        if (close.ok) {
          field = text.slice(i + 1, close.at).replaceAll('""', '"');
          i = close.at + 1;
        } else {
          broken = close.at;
        }
      }
    }
    if (field === null) {
      const end = fieldEnd(text, i, delimiter);
      field = text.slice(i, end);
      i = end;
    } else if (protectedDelimiters) {
      for (const other of DELIMITERS) {
        if (other !== delimiter && field.includes(other)) protectedDelimiters.add(other);
      }
    }
    row.push(field);
    if (text[i] === delimiter) {
      i++;
      if (i === text.length) row.push("");
      else continue;
    } else {
      i += text[i] === "\r" && text[i + 1] === "\n" ? 2 : 1;
    }
    rows.push(row);
    row = [];
    if (rows.length >= maxRows) break;
  }
  return { rows, truncated: i < text.length };
}

function sniff(text) {
  const sample = text.slice(0, SAMPLE);
  const candidates = [];
  for (const delimiter of DELIMITERS) {
    const protectedDelimiters = new Set();
    const { rows } = scan(sample, delimiter, 20, protectedDelimiters);
    const widths = new Map();
    for (const row of rows) widths.set(row.length, (widths.get(row.length) ?? 0) + 1);
    let width = 1, hits = 0;
    for (const [w, n] of widths) if (w > 1 && n > hits) [width, hits] = [w, n];
    if (width === 1) continue;
    candidates.push({ delimiter, consistency: hits / rows.length, width, protectedDelimiters });
  }
  candidates.sort((a, b) => b.consistency - a.consistency || b.width - a.width);
  const best = candidates[0];
  if (!best) return ",";
  // Only break a consistency tie if the extra columns split a quoted field.
  return candidates.find(c => c.consistency === best.consistency &&
    c.protectedDelimiters.has(best.delimiter))?.delimiter ?? best.delimiter;
}

/**
 * @param {string} text
 * @param {{delimiter?: string, maxRows?: number}} [options]
 * @returns {{rows: string[][], delimiter: string, truncated: boolean}}
 */
export function parseCSV(text, { delimiter, maxRows = Infinity } = {}) {
  const body = text.charCodeAt(0) === 0xfeff ? text.slice(1) : text;
  const used = delimiter || sniff(body);
  if (maxRows <= 0) return { rows: [], delimiter: used, truncated: body.length > 0 };
  const { rows, truncated } = scan(body, used, maxRows);
  return { rows, delimiter: used, truncated };
}

const NUMBER = /^[-+(]?[$€£¥]?[-+]?(\d+([ ,.']\d{3})*([.,]\d+)?|[.,]\d+)([eE][-+]?\d+)? ?[%€]?\)?$/;

/** @param {string[]} column values without the header @returns {boolean} */
export function looksNumeric(column) {
  let seen = false;
  for (const value of column) {
    const text = (value ?? "").trim();
    if (!text) continue;
    if (text.length > 40 || !NUMBER.test(text)) return false;
    seen = true;
  }
  return seen;
}
