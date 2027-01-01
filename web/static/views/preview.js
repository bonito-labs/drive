import { html, useEffect, useMemo, useState } from "../lib/html.js";
import { request } from "../lib/api.js";
import { ICONS } from "../lib/entry.js";
import { markdown } from "../lib/markdown.js";
import { highlightLines } from "../lib/highlight.js";
import { looksNumeric, parseCSV } from "../lib/csv.js";
import { decodeText, kindOf, langOf } from "../lib/kinds.js";
import { plural, size } from "../lib/format.js";
import { navigate, urlFor } from "../lib/router.js";
import { useStore } from "../lib/store.js";
import { Button, Empty, Icon, Loading, Notice, cause, useLoad } from "../lib/ui.js";
import { PicturePreview } from "./picture.js";
import { SoundPreview } from "./sound.js";

const TEXT_LIMIT = 512 << 10;
const CSV_ROWS = 1000;
const CSV_COLUMNS = 200;
const CSV_CELLS = 100_000;
const CHUNK = 200;
// Keep wide glyphs and the last character of a wrapped run visible in WebKit.
const TEXT_RUN = 4 * 1024;

/** @returns {Promise<{text: string|null, cut: boolean, wide?: boolean}>} the start of a file; text is null when it is not text, wide when it is UTF-16 */
export async function readText(store, entry, rev, signal, limit = TEXT_LIMIT) {
  if (!entry.size) return { text: "", cut: false };
  const url = store.api.fileURL(entry.path, { rev, id: entry.id });
  const bytes = await request("GET", url, { signal, raw: "bytes", headers: { Range: `bytes=0-${limit - 1}` } });
  const cut = entry.size > limit;
  const text = decodeText(bytes.subarray(0, limit), { cut });
  return { text, cut, wide: (bytes[0] === 0xff && bytes[1] === 0xfe) || (bytes[0] === 0xfe && bytes[1] === 0xff) };
}

/* The last few texts, so that going back and forth through a list shows each at once. A new name is not new text. */
const texts = new Map();
const TEXTS = 40;

async function keptText(store, entry, rev, signal) {
  const key = `${store.info.id}/${entry.cid ?? `${entry.id}/${rev}`}`;
  const known = texts.get(key);
  if (known) return known;
  const text = await readText(store, entry, rev, signal);
  texts.set(key, text);
  if (texts.size > TEXTS) texts.delete(texts.keys().next().value);
  return text;
}

/** Whether this kind of file has a rendered view next to its source. */
export const hasSource = (entry) => ["markdown", "html", "svg", "table"].includes(kindOf(entry)) || langOf(entry.name) === "json";

/** @param {{entry: object, rev?: number, source: boolean}} props rev is set for an earlier version, whose entry it is.
 * onText hears whether the file turned out to be text that can be edited. */
export function Preview({ entry, rev, source, onText }) {
  const store = useStore();
  const kind = kindOf(entry);
  const url = store.api.fileURL(entry.path, { rev: rev ?? entry.rev, id: entry.id });
  const media = ["image", "audio", "video"].includes(kind) || (kind === "svg" && !source);
  const htmlPage = kind === "html" && !source;
  if (entry.size === 0 && (media || htmlPage || kind === "pdf")) return html`<${NoPreview} entry=${entry} />`;
  if (media) {
    return html`<${MediaPreview} key=${url} url=${url} entry=${entry} kind=${kind} />`;
  }
  if (kind === "pdf") return html`<iframe key=${url} class="page" title=${entry.name} src=${url} />`;
  if (htmlPage) {
    return html`<iframe key=${url} class="page paper" title=${entry.name} sandbox="" src=${url} />`;
  }
  if (kind === "archive") return html`<${NoPreview} entry=${entry} />`;
  return html`<${TextPreview} key=${url} entry=${entry} rev=${rev ?? entry.rev} kind=${kind} source=${source} onText=${onText} />`;
}

function NoPreview({ entry, title = entry.size === 0 ? "This file is empty" : "No preview for this kind of file", children }) {
  const store = useStore();
  const href = store.api.fileURL(entry.path, { rev: entry.rev, id: entry.id, download: true });
  return html`<${Empty} icon=${ICONS[kindOf(entry)]} title=${title} action=${html`<a class="button" download href=${href}>Download ${size(entry.size)}</a>`}>${children}<//>`;
}

function MediaPreview({ url, entry, kind }) {
  const [failed, setFailed] = useState(false);
  const fail = () => setFailed(true);
  const player = kind === "audio" || kind === "video";
  if (failed) return html`<${NoPreview} entry=${entry} title=${player ? "This file did not play" : "This picture did not open"}>The file may be damaged, or your browser may not support this format.<//>`;
  if (kind === "audio") return html`<${SoundPreview} url=${url} entry=${entry} onError=${fail} />`;
  if (player) return html`<div class="media"><video controls preload="metadata" playsinline src=${url} aria-label=${entry.name} onError=${fail} /></div>`;
  return html`<${PicturePreview} url=${url} entry=${entry} onError=${fail} />`;
}

function TextPreview({ entry, rev, kind, source, onText }) {
  const store = useStore();
  const { data, error, loading, reload } = useLoad((signal) => keptText(store, entry, rev, signal), [entry.id, rev, entry.path]);
  useEffect(() => {
    if (data && !loading) onText?.(data.text !== null && !data.wide);
  }, [data, loading]);
  if (error) return html`<${Empty} icon="text" title="This file did not open" action=${html`<${Button} onClick=${reload}>Try again<//>`}>${cause(error)}<//>`;
  if (!data) return html`<${Loading} label="Opening the file" />`;
  if (data.text === null || entry.size === 0) return html`<${NoPreview} entry=${entry} />`;
  return html`<div class=${loading ? "refreshing" : ""}>
    ${data.cut && html`<${Notice} action=${html`<a class="button" download href=${store.api.fileURL(entry.path, { rev, id: entry.id, download: true })}>Download</a>`}>
      Showing the first ${size(TEXT_LIMIT)} of ${size(entry.size)}.<//>`}
    <${Body} text=${data.text} entry=${entry} kind=${source ? "source" : kind} cut=${data.cut} />
  </div>`;
}

export function Body({ text, entry, kind, cut }) {
  const store = useStore();
  const folder = entry.path.split("/").slice(0, -1);
  return useMemo(() => {
    if (kind === "markdown" && !cut) {
      const resolve = (href) => relative(folder, href, (path) => urlFor("files", store.info.id, path));
      const resolveImage = (href) => relative(folder, href, (path) => store.api.fileURL(path));
      try {
        return html`<article class="prose" onClick=${followInApp}>${markdown(text, { resolve, resolveImage })}</article>`;
      } catch {
        // Too large or too strange to lay out. The source below is still readable.
      }
    }
    if (kind === "table") return html`<${Table} text=${text} />`;
    const lang = langOf(entry.name);
    if (lang === "json" && kind !== "source" && !cut) {
      if (/\.(jsonl|ndjson)$/i.test(entry.name)) {
        const rows = jsonRows(text);
        if (rows) return html`<${Table} rows=${rows} />`;
      } else {
        const formatted = formattedJSON(text);
        if (formatted) return html`<${Lines} key="formatted" label="Formatted JSON" text=${formatted} lang=${lang} />`;
      }
    }
    return html`<${Lines} text=${text} lang=${lang} />`;
  }, [text, kind, cut, entry.path, store]);
}

function relative(folder, href, make) {
  const [raw] = href.split(/[?#]/);
  const parts = raw.startsWith("/") ? [] : [...folder];
  let decoded;
  try {
    decoded = decodeURIComponent(raw);
  } catch {
    decoded = raw;
  }
  for (const part of decoded.split("/")) {
    if (part === "..") {
      if (!parts.length) return null;
      parts.pop();
    } else if (part && part !== ".") parts.push(part);
  }
  return parts.length ? make(parts.join("/")) : null;
}

function followInApp(event) {
  const link = event.target.closest("a[href]");
  if (!link || event.metaKey || event.ctrlKey || event.shiftKey || event.button) return;
  const href = link.getAttribute("href");
  if (href.startsWith("#")) {
    event.preventDefault();
    let id = href.slice(1);
    try { id = decodeURIComponent(id); } catch { /* a stray % stands for itself */ }
    document.getElementById(id)?.scrollIntoView();
  } else if (href.startsWith("/")) {
    event.preventDefault();
    navigate(href);
  }
}

// WebKit loses the positions of characters near the end of very long text
// nodes. Break between graphemes without adding anything to the copied text.
function textRuns(text) {
  if (text.length <= TEXT_RUN || !Intl.Segmenter) return text;
  const graphemes = new Intl.Segmenter().segment(text);
  const runs = [];
  let start = 0;
  while (start + TEXT_RUN < text.length) {
    const { index, segment } = graphemes.containing(start + TEXT_RUN - 1);
    const end = index + segment.length;
    runs.push(text.slice(start, end));
    start = end;
  }
  runs.push(text.slice(start));
  return runs;
}

// A short log can contain hundreds of thousands of lines. Keep the entire
// range searchable, but lay out dense text in blocks with a matching gutter.
export function Lines({ text, lang, label = "Source" }) {
  const { chunks, count } = useMemo(() => {
    const code = text.replace(/\n$/, "");
    const raw = code.split("\n");
    const count = raw.length;
    const lines = count <= 5000 ? highlightLines(code, lang).map((line, i) => raw[i].length > TEXT_RUN ? textRuns(raw[i]) : line) : null;
    const chunks = [];
    for (let i = 0; i < count; i += CHUNK) {
      const end = Math.min(i + CHUNK, count);
      const style = { containIntrinsicSize: `auto 0px auto ${(end - i) * 18}px` };
      if (lines) {
        chunks.push(html`<div class="code-chunk" key=${i} style=${style}>
          ${lines.slice(i, end).map((line, j) => html`<div class="line"><span class="no" data-no=${i + j + 1}></span><span class="src">${line}${"\n"}</span></div>`)}
        </div>`);
      } else {
        chunks.push(html`<div class="line code-chunk" key=${i} style=${{ ...style, width: "max-content", minWidth: "100%" }}>
          <span class="no" style=${{ whiteSpace: "pre" }} data-no=${Array.from({ length: end - i }, (_, j) => i + j + 1).join("\n")}></span>
          <span class="src" style=${{ whiteSpace: "pre", flex: "none" }}>${textRuns(raw.slice(i, end).join("\n"))}${"\n"}</span>
        </div>`);
      }
    }
    return { chunks, count };
  }, [text, lang]);
  return html`<div class="code" role="region" aria-label=${label} tabindex="0" style=${{ "--digits": String(count).length }}>${chunks}</div>`;
}

// Validate with the browser, but lay out the original tokens. Reserializing
// would round large IDs, reorder numeric keys and drop repeated keys.
const jsonTokens = /"(?:[^"\\]|\\.)*"|[{}[\],:]|[^\s{}[\],:"]+/gu;

function formattedJSON(text) {
  try {
    JSON.parse(text);
  } catch {
    return null;
  }
  let depth = 0, previous = "", output = "";
  for (const [token] of text.matchAll(jsonTokens)) {
    const closing = token === "}" || token === "]";
    const opened = previous === "{" || previous === "[";
    if (closing) depth--;
    if (previous === "," || opened !== closing) output += "\n" + "  ".repeat(depth);
    if (previous === ":") output += " ";
    output += token;
    if (token === "{" || token === "[") depth++;
    if (depth > 48 || output.length > TEXT_LIMIT) return null;
    previous = token;
  }
  return output;
}

// Split only at the outer object's commas. Nested objects and arrays stay
// together in one cell. A row with duplicate fields needs the source view.
function record(line) {
  if (!line.startsWith("{")) return null;
  JSON.parse(line);
  const fields = new Map();
  let depth = 0, key, start;
  for (const match of line.matchAll(jsonTokens)) {
    const token = match[0];
    if (depth === 1) {
      if (token === "," || token === "}") {
        if (key === undefined || fields.has(key)) return null;
        fields.set(key, line.slice(start, match.index).trim());
        key = undefined;
      } else if (key === undefined) key = JSON.parse(token);
      else if (token === ":") start = match.index + 1;
    }
    if (token === "{" || token === "[") depth++;
    if (token === "}" || token === "]") depth--;
  }
  return fields;
}

function jsonRows(text) {
  const keys = new Set(), rows = [];
  try {
    for (const line of text.split("\n")) {
      if (!line.trim()) continue;
      const fields = record(line.trim());
      if (!fields) return null;
      for (const key of fields.keys()) keys.add(key);
      rows.push(fields);
      if (keys.size > CSV_COLUMNS || rows.length > 5000 || rows.length * keys.size > 25000) return null;
    }
  } catch {
    return null;
  }
  const head = [...keys];
  return head.length ? [head, ...rows.map((row) => head.map((key) => row.get(key) ?? ""))] : null;
}

function Table({ text, rows }) {
  const [limit, setLimit] = useState(CSV_ROWS);
  const { head, body, wide, columns, truncated } = useMemo(() => {
    const parsed = rows ? { rows: rows.slice(0, limit + 1), truncated: rows.length > limit + 1 } : parseCSV(text, { maxRows: limit + 1 });
    const wide = parsed.rows.reduce((most, row) => Math.max(most, row.length), 0);
    const columns = Math.min(wide, CSV_COLUMNS);
    const [head = [], ...body] = parsed.rows;
    // The page grows with the cells, so a wide table shows fewer rows at a time.
    const most = Math.ceil(limit / CSV_ROWS * CSV_CELLS / Math.max(1, columns));
    return { head, body: body.slice(0, most), wide, columns, truncated: parsed.truncated || body.length > most };
  }, [text, rows, limit]);
  const numeric = useMemo(() => Array.from({ length: columns }, (_, c) => looksNumeric(body.map((row) => row[c] ?? ""))), [body]);
  const cells = Array.from({ length: columns }, (_, c) => c);
  return html`<div class="sheet" tabindex="0"><table aria-label=${rows ? "JSON Lines" : "Data"}>
      <thead><tr>${cells.map((c) => html`<th class=${numeric[c] ? "num" : ""}>${head[c]}</th>`)}</tr></thead>
      <tbody>${body.map((row, i) => html`<tr key=${i}>${cells.map((c) => html`<td class=${numeric[c] ? "num" : ""} title=${row[c]?.length > (c ? 40 : 16) ? row[c] : undefined}>${row[c]}</td>`)}</tr>`)}</tbody>
    </table></div>
    <p class="footnote">${wide > columns && `The first ${columns} of ${plural(wide, "column")}. `}${plural(body.length, "row")}${truncated && html` shown. <button type="button" class="link" onClick=${() => setLimit(limit * 5)}>Show more</button>`}</p>`;
}
