import { h } from "../vendor/preact.js";
import { lexer } from "../vendor/marked.js";
import { highlight } from "./highlight.js";

const LIMIT = 512 * 1024;
const MAX_NESTING = 100;
const MAX_MARKS = 2000;
const MAX_MARK_COST = 20_000_000;
const MAX_CELLS = 200_000;

// Block containers opened by one line. Deep nesting overflows the parser.
function nesting(line) {
  let i = 0, spaces = 0, depth = 0;
  while (i < line.length) {
    const c = line[i];
    if (c === " " || c === "\t") {
      spaces += c === "\t" ? 4 : 1;
      i++;
      continue;
    }
    if (c === ">") i++;
    else if ((c === "-" || c === "+" || c === "*") && (line[i + 1] === " " || line[i + 1] === "\t")) i++;
    else {
      const marker = /\d{1,9}[.)](?=[ \t])/y;
      marker.lastIndex = i;
      if (!marker.test(line)) break;
      i = marker.lastIndex;
    }
    depth++;
  }
  return depth ? depth + (spaces >> 1) : 0;
}

// These lines end the paragraph before them.
const NEW_BLOCK = /^\s*$|^ {0,3}(?:[-+*][ \t]+\S|1[.)][ \t]+\S|#{1,6}[ \t])/;

// Emphasis marks that could pair up. The parser's time grows with their square per paragraph.
function emphasisMarks(line) {
  let count = 0;
  for (const { 0: run, index } of line.matchAll(/\*+|_+|~+/g)) {
    const before = line[index - 1] ?? " ", after = line[index + run.length] ?? " ";
    const lonely = /\s/.test(before) && /\s/.test(after);
    const inWord = run[0] === "_" && /[\p{L}\p{N}]/u.test(before) && /[\p{L}\p{N}]/u.test(after);
    if (!lonely && !inWord) count++;
  }
  return count;
}

function tooComplex(text) {
  const lines = text.split("\n");
  let marks = 0, cost = 0, columns = 0, fence = "";
  for (const line of lines) {
    if (nesting(line) > MAX_NESTING) return true;
    const mark = /^ {0,3}(```|~~~)/.exec(line)?.[1];
    if (mark && (!fence || fence === mark)) fence = fence ? "" : mark;
    if (fence) continue;
    if (NEW_BLOCK.test(line)) marks = 0;
    const added = emphasisMarks(line);
    cost += added * (2 * marks + added);
    marks += added;
    if (marks > MAX_MARKS || cost > MAX_MARK_COST) return true;
    if (line.includes("-") && line.includes("|") && /^[ \t>|:-]+$/.test(line)) {
      columns = Math.max(columns, line.split("|").length - 1);
    }
  }
  return columns * lines.length > MAX_CELLS;
}

const FULL_LINE = 60;

const NAMED = new Map(Object.entries({
  amp: "&", lt: "<", gt: ">", quot: '"', apos: "'", nbsp: "\u00A0", copy: "©", reg: "®", trade: "™",
  mdash: "—", ndash: "–", hellip: "…", lsquo: "‘", rsquo: "’", ldquo: "“", rdquo: "”", laquo: "«", raquo: "»",
  middot: "·", bull: "•", deg: "°", plusmn: "±", times: "×", divide: "÷", frac12: "½", frac14: "¼", frac34: "¾",
  sup2: "²", sup3: "³", micro: "µ", para: "¶", sect: "§", cent: "¢", pound: "£", yen: "¥", euro: "€",
  larr: "←", uarr: "↑", rarr: "→", darr: "↓", harr: "↔", rArr: "⇒", lArr: "⇐", le: "≤", ge: "≥", ne: "≠",
  asymp: "≈", infin: "∞", sum: "∑", minus: "−", check: "✓", iexcl: "¡", iquest: "¿", shy: "\u00AD",
  ensp: "\u2002", emsp: "\u2003", thinsp: "\u2009", dagger: "†", permil: "‰", prime: "′",
  agrave: "à", aacute: "á", acirc: "â", atilde: "ã", auml: "ä", aring: "å", aelig: "æ", ccedil: "ç",
  egrave: "è", eacute: "é", ecirc: "ê", euml: "ë", iacute: "í", icirc: "î", iuml: "ï", ntilde: "ñ",
  oacute: "ó", ocirc: "ô", ouml: "ö", oslash: "ø", uacute: "ú", ucirc: "û", uuml: "ü", szlig: "ß",
  Auml: "Ä", Ouml: "Ö", Uuml: "Ü", Eacute: "É",
}));

function decode(text) {
  return text.replace(/&(#[xX][0-9a-fA-F]{1,6}|#\d{1,7}|[A-Za-z][A-Za-z0-9]{1,31});/g, (whole, name) => {
    if (name[0] !== "#") return NAMED.get(name) ?? whole;
    const code = /^#x/i.test(name) ? parseInt(name.slice(2), 16) : Number(name.slice(1));
    return code > 0 && code <= 0x10ffff && (code < 0xd800 || code > 0xdfff) ? String.fromCodePoint(code) : "\uFFFD";
  });
}

function dropComments(text) {
  let out = "", from = 0;
  for (;;) {
    const open = text.indexOf("<!--", from);
    const close = open < 0 ? -1 : text.indexOf("-->", open + 4);
    if (close < 0) return out + text.slice(from);
    out += text.slice(from, open);
    from = close + 3;
  }
}

function rawHTML(text) {
  const parts = dropComments(text).split(/<br[ \t]{0,8}\/?>/i);
  return parts.flatMap((part, i) => (i ? [h("br", null), part] : [part]));
}

// Returns how a link from content may be followed, or null to show it as text.
function target(href) {
  // Browsers ignore these, so the scheme is read without them.
  const url = href.replace(/[\t\n\r]/g, "").replace(/^[\u0000- ]+|[\u0000- ]+$/g, "");
  if (/^(https?|mailto):/i.test(url)) return { url, kind: "remote" };
  if (url.startsWith("#")) return { url, kind: "anchor" };
  if (!url || /^[A-Za-z][A-Za-z0-9+.-]*:/.test(url) || /^[\\/]{2}/.test(url)) return null;
  return { url, kind: "relative" };
}

function anchor(url, children, title) {
  const remote = target(url)?.kind === "remote";
  return h("a", {
    href: url,
    title: title || undefined,
    rel: remote ? "noopener noreferrer" : undefined,
    target: remote ? "_blank" : undefined,
  }, children);
}

function link(token, ctx) {
  const children = inline(token.tokens, { ...ctx, inLink: true });
  const to = target(decode(token.href));
  if (!to || ctx.inLink) return children;
  const title = token.title && decode(token.title);
  if (to.kind === "anchor") return anchor(`#md-${to.url.slice(1).replace(/^md-/, "")}`, children, title);
  if (to.kind === "remote") return anchor(to.url, children, title);
  const url = ctx.resolve?.(to.url);
  return url && target(url) ? anchor(url, children, title) : children;
}

function image(token, ctx) {
  const alt = decode(token.text ?? "");
  const to = target(decode(token.href));
  if (to?.kind === "remote") return ctx.inLink ? alt || to.url : anchor(to.url, alt || to.url);
  const url = to?.kind === "relative" ? ctx.resolveImage?.(to.url) : null;
  if (!url || !(target(url) || /^(blob:|data:image\/)/i.test(url))) return alt;
  return h("img", { src: url, alt, title: token.title ? decode(token.title) : undefined, loading: "lazy" });
}

const INLINE_TAGS = { strong: "strong", em: "em", del: "del" };

function inlineToken(token, ctx) {
  switch (token.type) {
    case "text": {
      if (token.tokens) return inline(token.tokens, ctx);
      const lines = ctx.breaks ? token.text.split("\n") : [token.text];
      return lines.flatMap((line, i) => (i ? [h("br", null), decode(line)] : [decode(line)]));
    }
    case "escape":
      return token.text;
    case "codespan":
      return h("code", null, token.text);
    case "br":
      return h("br", null);
    case "link":
      return link(token, ctx);
    case "image":
      return image(token, ctx);
    case "checkbox":
      return [h("input", { type: "checkbox", checked: token.checked, disabled: true, "aria-label": token.checked ? "Done" : "To do" }), " "];
    case "html":
      return rawHTML(token.text);
    default:
      if (Object.hasOwn(INLINE_TAGS, token.type)) return h(INLINE_TAGS[token.type], null, inline(token.tokens, ctx));
      return token.raw;
  }
}

function inline(tokens, ctx) {
  return tokens.map((token) => inlineToken(token, ctx));
}

function plainText(tokens) {
  return tokens.map((t) => {
    if (t.tokens) return plainText(t.tokens);
    if (t.type === "html") return "";
    if (t.type === "codespan") return t.text;
    return decode(t.text ?? "");
  }).join("");
}

function slug(text, ctx) {
  const base = text.toLowerCase().replace(/[^\p{L}\p{M}\p{N}\s_-]/gu, "").trim().replace(/\s/g, "-") || "section";
  let id = base;
  let n = ctx.counts.get(base) ?? 0;
  while (ctx.ids.has(id)) id = `${base}-${++n}`;
  ctx.counts.set(base, n);
  ctx.ids.add(id);
  return `md-${id}`;
}

function list(token, ctx) {
  const items = token.items.map((item) =>
    h("li", { class: item.task ? "task" : undefined }, blocks(item.tokens, ctx)));
  if (!token.ordered) return h("ul", null, items);
  return h("ol", { start: token.start === 1 ? undefined : token.start }, items);
}

function table(token, ctx) {
  const cell = (tag, c, i) => {
    const align = token.align[i];
    return h(tag, { style: align ? { textAlign: align } : undefined }, inline(c.tokens, ctx));
  };
  const short = [token.header, ...token.rows].every(([first]) => first.text.length <= 20);
  return h("div", { class: "md-table", tabindex: "0", role: "group", "aria-label": "Table" }, h("table", { class: short ? "short-names" : undefined },
    h("thead", null, h("tr", null, token.header.map((c, i) => cell("th", c, i)))),
    h("tbody", null, token.rows.map((row) => h("tr", null, row.map((c, i) => cell("td", c, i)))))));
}

function code(token) {
  const lang = (token.lang ?? "").trim().split(/\s+/)[0];
  const safe = /^[\w+-]{1,20}$/.test(lang) ? lang : "";
  return h("pre", null, h("code", { class: safe ? `lang-${safe}` : undefined }, highlight(token.text, safe)));
}

/** Whether each line ended though the next word had room, as in an address. Text that was wrapped flows together. */
function brokenOnPurpose(text) {
  const lines = text.split("\n");
  return lines.every((line, i) => i === lines.length - 1 || line.length + 1 + lines[i + 1].trimStart().split(" ", 1)[0].length <= FULL_LINE);
}

function block(token, ctx) {
  switch (token.type) {
    case "space":
    case "def":
      return null;
    case "heading":
      return h(`h${token.depth}`, { id: slug(plainText(token.tokens), ctx) }, inline(token.tokens, ctx));
    case "paragraph":
      return h("p", null, inline(token.tokens, { ...ctx, breaks: brokenOnPurpose(token.text) }));
    case "text":
      return inlineToken(token, ctx);
    case "code":
      return code(token);
    case "blockquote":
      return h("blockquote", null, blocks(token.tokens, ctx));
    case "list":
      return list(token, ctx);
    case "table":
      return table(token, ctx);
    case "hr":
      return h("hr", null);
    case "html": {
      const text = dropComments(token.text).trim();
      return text ? h("p", { class: "md-raw" }, rawHTML(text)) : null;
    }
    default:
      return inlineToken(token, ctx);
  }
}

function blocks(tokens, ctx) {
  return tokens.map((token) => block(token, ctx));
}

function frontMatter(text) {
  const match = /^---[ \t]*\n([\s\S]*?)\n(?:---|\.\.\.)[ \t]*(?:\n|$)/.exec(text);
  if (!match) return null;
  const fields = [];
  for (const line of match[1].split("\n")) {
    const field = /^([^\s:#-][^:]*):(?:[ \t]+|$)(.*)$/.exec(line);
    if (field) fields.push([field[1], field[2]]);
    else if (!line.trim() || line.startsWith("#")) continue;
    else if (fields.length && /^[\s-]/.test(line)) {
      const last = fields[fields.length - 1];
      last[1] = last[1] ? `${last[1]}\n${line.trim()}` : line.trim();
    } else return null;
  }
  return fields.length ? { fields, rest: text.slice(match[0].length) } : null;
}

const plain = (text) => h("pre", { class: "md-plain" }, text);

function render(text, ctx) {
  if (tooComplex(text)) return plain(text);
  try {
    return blocks(lexer(text), ctx);
  } catch (error) {
    if (error instanceof RangeError) return plain(text);
    throw error;
  }
}

/**
 * Renders markdown as vnodes. Nothing in the source becomes markup.
 * @param {string} text
 * @param {{resolve?: (href: string) => string|null, resolveImage?: (href: string) => string|null}} [options]
 * @returns {any}
 * @throws {RangeError} when the text is over 512 KiB
 */
export function markdown(text, options = {}) {
  if (text.length > LIMIT || new TextEncoder().encode(text).length > LIMIT) {
    throw new RangeError("This file is too large to show as a document.");
  }
  const source = text.replace(/^\uFEFF/, "").replace(/\r\n?/g, "\n");
  const ctx = { ...options, ids: new Set(), counts: new Map() };
  const front = frontMatter(source);
  const rows = front?.fields.map(([key, value]) => h("tr", null, h("th", null, key), h("td", null, value)));
  return h("div", { class: "md" },
    rows && h("table", { class: "front" }, h("tbody", null, rows)),
    render(front ? front.rest : source, ctx));
}
