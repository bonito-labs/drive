const UNITS = ["KB", "MB", "GB", "TB", "PB", "EB"];

/** Short references use public invite or link IDs only. Expand ambiguous pairs. */
export function shareReferences(items = []) {
  const pair = (part) => (part.slice(0, 4) + "\u2011" + part.slice(4)).toUpperCase();
  const seen = new Map();
  for (const { id } of items) {
    const prefix = id.slice(4, 12);
    seen.set(prefix, seen.has(prefix) ? null : id);
  }
  return (id) => {
    const prefix = id.slice(4, 12);
    const shared = seen.has(prefix) && seen.get(prefix) !== id;
    return shared ? `${pair(prefix)} ${pair(id.slice(12))}` : pair(prefix);
  };
}

/** @param {number} bytes @returns {string} decimal units, as Finder shows them */
export function size(bytes) {
  if (!Number.isFinite(bytes) || bytes < 0) return "";
  if (bytes === 1) return "1 byte";
  if (bytes < 1000) return `${bytes} bytes`;
  let value = bytes / 1000;
  let unit = 0;
  const round = (v) => (v < 100 ? Math.round(v * 10) / 10 : Math.round(v));
  while (round(value) >= 1000 && unit < UNITS.length - 1) {
    value /= 1000;
    unit++;
  }
  return `${round(value)} ${UNITS[unit]}`;
}

const formats = new Map();

function format(date, locale, options) {
  const key = `${locale}|${JSON.stringify(options)}`;
  let formatter = formats.get(key);
  if (!formatter) formats.set(key, (formatter = new Intl.DateTimeFormat(locale, options)));
  return formatter.format(date);
}

const dayNumber = (date) => Date.UTC(date.getFullYear(), date.getMonth(), date.getDate()) / 86_400_000;

/**
 * @param {Date|string|number} date
 * @param {Date|string|number} [now]
 * @param {string} [locale]
 * @returns {string}
 */
export function when(date, now = Date.now(), locale) {
  const then = new Date(date), today = new Date(now);
  const ago = today.getTime() - then.getTime();
  if (Number.isNaN(ago)) return "";
  if (ago < 60_000) return "now";
  if (ago < 3_600_000) return `${Math.floor(ago / 60_000)} min ago`;
  const days = dayNumber(today) - dayNumber(then);
  if (days === 0) {
    const hours = Math.floor(ago / 3_600_000);
    return `${plural(hours, "hour")} ago`;
  }
  const time = () => format(then, locale, { hour: "numeric", minute: "2-digit" });
  if (days === 1) return `Yesterday, ${time()}`;
  if (days < 7) return `${format(then, locale, { weekday: "short" })}, ${time()}`;
  const year = then.getFullYear() === today.getFullYear() ? undefined : "numeric";
  return format(then, locale, { day: "numeric", month: "short", year });
}

/** A time from `when` as it stands inside a sentence. @param {string} text */
export const midSentence = (text) => (text === "now" ? "just now" : text.replace(/^Yesterday/, "yesterday"));

/** Like when, short enough for a column. @param {Date|string|number} date @param {Date|string|number} [now] @param {string} [locale] */
export function whenShort(date, now = Date.now(), locale) {
  const then = new Date(date);
  const days = dayNumber(new Date(now)) - dayNumber(then);
  if (days === 1) return "Yesterday";
  if (days > 1 && days < 7) return format(then, locale, { weekday: "long" });
  return when(date, now, locale).replace(/^now$/, "Just now").replace(/ hours? ago$/, " hr ago");
}

/** The time of day with seconds, and the day unless it is today. @param {Date|string|number} date @param {Date|string|number} [now] @param {string} [locale] */
export function whenClock(date, now = Date.now(), locale) {
  const then = new Date(date);
  if (Number.isNaN(then.getTime())) return "";
  const day = dayNumber(then) === dayNumber(new Date(now)) ? {} : { day: "numeric", month: "short" };
  return format(then, locale, { ...day, hour: "numeric", minute: "2-digit", second: "2-digit" });
}

/** @param {Date|string|number} date @param {string} [locale] @returns {string} */
export function whenExact(date, locale) {
  const then = new Date(date);
  if (Number.isNaN(then.getTime())) return "";
  return format(then, locale, {
    weekday: "long", day: "numeric", month: "long", year: "numeric",
    hour: "2-digit", minute: "2-digit", second: "2-digit", timeZoneName: "short",
  });
}

/** @param {number} n @param {string} one @param {string} [many] @returns {string} like "3 files" */
export function plural(n, one, many = `${one}s`) {
  return `${n.toLocaleString("en-US")} ${n === 1 ? one : many}`;
}

// Emoji sequences are matched first so their joiners stay as they are.
export const EMOJI = /\p{Extended_Pictographic}[\uFE0F\u{1F3FB}-\u{1F3FF}]*(?:\u200D\p{Extended_Pictographic}[\uFE0F\u{1F3FB}-\u{1F3FF}]*)*|[#*0-9]\uFE0F\u20E3/u;
const HIDDEN = new RegExp("(" + EMOJI.source + ")|" + /[\p{Cc}\p{Bidi_Control}\p{Default_Ignorable_Code_Point}\u2028\u2029\uFFF9-\uFFFB]/u.source, "gu");

function escaped(char) {
  const code = char.codePointAt(0).toString(16).toUpperCase();
  return code.length > 4 ? `\\u{${code}}` : `\\u${code.padStart(4, "0")}`;
}

/** @param {string} name @returns {string} the name with invisible characters spelled out */
export function visibleName(name) {
  return name.replace(HIDDEN, (char, emoji) => emoji ?? escaped(char));
}

/**
 * Splits a text at its invisible characters, so that they can be shown. Those that follow each other are one part.
 * @param {string} text
 * @returns {(string | {unseen: string[]})[]}
 */
export function unseenParts(text) {
  const parts = [];
  let from = 0;
  for (const { 0: char, 1: emoji, index } of text.matchAll(HIDDEN)) {
    if (emoji || char === "\t" || char === "\r") continue;
    const code = `U+${char.codePointAt(0).toString(16).toUpperCase().padStart(4, "0")}`;
    if (index > from) parts.push(text.slice(from, index));
    if (index === from && parts.at(-1)?.unseen) parts.at(-1).unseen.push(code);
    else parts.push({ unseen: [code] });
    from = index + char.length;
  }
  if (from < text.length) parts.push(text.slice(from));
  return parts;
}

function variants(char) {
  const out = new Set([char]);
  for (const other of [char.toLowerCase(), char.toUpperCase()]) {
    for (const next of [other, other.toLowerCase(), other.toUpperCase()]) {
      if ([...next].length === 1) out.add(next);
    }
  }
  // Lower- and uppercasing alone do not reach every single-letter variant.
  if (out.has("S")) out.add("ſ");
  if (out.has("ß")) out.add("ẞ");
  if (out.has("Σ")) out.add("σ").add("ς");
  return [...out];
}

function globChar(char) {
  if (char === "*" || char === "?" || char === "[") return `[${char}]`;
  const all = variants(char);
  return all.length > 1 ? `[${all.join("")}]` : char;
}

/** @param {string} text @returns {string} a glob for names containing the text in any case */
export function globForSearch(text) {
  const body = Array.from(text.normalize("NFC"), globChar).join("");
  if (!body) return "*";
  return body.includes("/") ? `**${body}*` : `*${body}*`;
}
