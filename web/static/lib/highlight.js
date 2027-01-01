import { h } from "../vendor/preact.js";

const LONG_LINE = 2000;

const words = (list) => new Set(list.split(" "));

const BLOCK = String.raw`/\*[\s\S]*?(?:\*/|$)`;
const SLASH = String.raw`//[^\n]*`;
const HASH = String.raw`(?<![^\s;(])#[^\n]*`;
const DOUBLE = String.raw`"(?:[^"\\\n]|\\[\s\S])*"?`;
const SINGLE = String.raw`'(?:[^'\\\n]|\\[\s\S])*'?`;
const RAW = String.raw`'[^'\n]*'?`;
const TICK = "`(?:[^`\\\\]|\\\\[\\s\\S])*`?";
const TRIPLE = String.raw`"""[\s\S]*?(?:"""|$)|'''[\s\S]*?(?:'''|$)`;
const NUM = String.raw`\b\d[\w.]*`;

const C_WORDS = "if else for while do switch case default break continue return goto sizeof struct union enum typedef static const extern volatile void char short int long float double signed unsigned bool true false NULL auto inline";
const JS_WORDS = "as async await break case catch class const continue debugger default delete do else export extends false finally for from function if import in instanceof let new null of return static super switch this throw true try typeof undefined var void while with yield";

function lang(comments, strings, keywords, extra = {}) {
  const word = extra.word ?? String.raw`[A-Za-z_$][\w$]*`;
  const tag = extra.tag ? `|(?<key>${extra.tag})` : "";
  const source = `(?<com>${comments || "(?!)"})|(?<str>${strings || "(?!)"})${tag}|(?<num>${NUM})|(?<word>${word})`;
  return { re: new RegExp(source, "g"), keywords: words(keywords), fold: extra.fold, isKey: extra.isKey };
}

const cLike = (keywords, strings = `${DOUBLE}|${SINGLE}`) => lang(`${SLASH}|${BLOCK}`, strings, keywords);

const followedBy = (mark) => (code, start, end) => {
  let i = end;
  while (code[i] === " " || code[i] === "\t") i++;
  return code[i] === mark;
};

const startsLine = (mark) => (code, start, end) => {
  if (!followedBy(mark)(code, start, end)) return false;
  let i = start - 1;
  while (i >= 0 && " \t-[{,".includes(code[i])) i--;
  return i < 0 || code[i] === "\n";
};

const DASHED = String.raw`[A-Za-z_@!-][\w.-]*`;

const LANGS = {
  js: lang(`${SLASH}|${BLOCK}`, `${DOUBLE}|${SINGLE}|${TICK}`, JS_WORDS),
  ts: lang(`${SLASH}|${BLOCK}`, `${DOUBLE}|${SINGLE}|${TICK}`, `${JS_WORDS} any boolean declare enum implements interface keyof namespace never number private protected public readonly string type unknown`),
  go: lang(`${SLASH}|${BLOCK}`, `${DOUBLE}|${SINGLE}|\`[^\`]*\`?`, "any break case chan const continue default defer else error fallthrough false for func go goto if import interface map nil package range return select string struct switch true type var int int64 byte rune bool"),
  python: lang(String.raw`#[^\n]*`, `${TRIPLE}|${DOUBLE}|${SINGLE}`, "False None True and as assert async await break class continue def del elif else except finally for from global if import in is lambda nonlocal not or pass raise return try while with yield match case self"),
  rust: lang(`${SLASH}|${BLOCK}`, String.raw`r#"[\s\S]*?(?:"#|$)|"(?:[^"\\]|\\[\s\S])*"?|'(?:\\[^'\n]{1,8}|[^'\\\n])'`, "as async await break const continue crate dyn else enum extern false fn for if impl in let loop match mod move mut pub ref return self Self static struct super trait true type unsafe use where while"),
  java: cLike("abstract boolean break byte case catch char class continue default do double else enum extends false final finally float for if implements import instanceof int interface long new null package private protected public record return short static super switch synchronized this throw throws true try var void volatile while"),
  c: cLike(C_WORDS),
  cpp: cLike(`${C_WORDS} catch class constexpr delete explicit friend namespace new noexcept nullptr operator override private protected public template this throw try typename using virtual`),
  swift: cLike("actor as async await break case catch class continue default defer do else enum extension false fileprivate for func guard if import in init inout internal is let nil private protocol public repeat return self Self static struct super switch throw throws true try typealias var where while", `${TRIPLE}|${DOUBLE}`),
  ruby: lang(HASH, `${DOUBLE}|${SINGLE}`, "alias and begin break case class def defined do else elsif end ensure false for if in module next nil not or redo rescue retry return self super then true undef unless until when while yield require"),
  sh: lang(HASH, `${DOUBLE}|${RAW}`, "if then else elif fi for while until do done case esac in function return local export readonly set unset shift exit source"),
  sql: lang(`--[^\\n]*|${BLOCK}`, `${RAW}|${DOUBLE}`, "add all alter and as asc begin between by case check column commit constraint create cross default delete desc distinct drop else end exists foreign from full group having in index inner insert into is join key left like limit not null offset on or order outer primary references returning right rollback select set table then transaction trigger union unique update values view when where with", { fold: true }),
  json: lang("", DOUBLE, "true false null"),
  yaml: lang(HASH, `${DOUBLE}|${RAW}`, "true false null yes no on off", { word: DASHED, isKey: startsLine(":") }),
  toml: lang(HASH, `${TRIPLE}|${DOUBLE}|${RAW}`, "true false", { word: DASHED, isKey: startsLine("=") }),
  css: lang(BLOCK, `${DOUBLE}|${SINGLE}`, "@media @import @supports @keyframes @font-face !important", { word: DASHED, isKey: followedBy(":") }),
  html: lang(String.raw`<!--[\s\S]*?(?:-->|$)`, String.raw`(?<==)(?:"[^"]*"?|'[^']*'?)`, "", { tag: String.raw`</?[A-Za-z][\w:-]*|/?>` }),
};

const ALIASES = new Map(Object.entries({
  javascript: "js", jsx: "js", mjs: "js", cjs: "js", typescript: "ts", tsx: "ts", golang: "go", py: "python",
  rs: "rust", "c++": "cpp", cc: "cpp", h: "c", hpp: "cpp", rb: "ruby", bash: "sh", shell: "sh", zsh: "sh",
  yml: "yaml", htm: "html", xml: "html", svg: "html", patch: "diff", jsonc: "js",
}));

const DIFF_LINE = /^(?:(?<com>\+\+\+ |--- |diff |index )|(?<add>\+)|(?<del>-)|(?<key>@@))/;

function diffSpans(code) {
  const spans = [];
  let at = 0;
  for (const line of code.split("\n")) {
    const groups = DIFF_LINE.exec(line)?.groups;
    const kind = groups && Object.keys(groups).find((name) => groups[name] !== undefined);
    if (kind) spans.push([at, at + line.length, kind]);
    at += line.length + 1;
  }
  return spans;
}

function classOf(spec, code, match) {
  const { com, str, key, num, word } = match.groups;
  if (com !== undefined) return "com";
  if (str !== undefined) return "str";
  if (key !== undefined) return "key";
  if (num !== undefined) return "num";
  if (spec.keywords.has(spec.fold ? word.toLowerCase() : word)) return "key";
  return spec.isKey?.(code, match.index, match.index + word.length) ? "key" : null;
}

function spansOf(code, name) {
  const id = String(name ?? "").toLowerCase();
  const known = ALIASES.get(id) ?? id;
  if (known === "diff") return diffSpans(code);
  if (!Object.hasOwn(LANGS, known)) return [];
  const spec = LANGS[known];
  const spans = [];
  for (const match of code.matchAll(spec.re)) {
    const kind = classOf(spec, code, match);
    if (kind) spans.push([match.index, match.index + match[0].length, kind]);
  }
  return spans;
}

/**
 * One array of text and spans per line of the code.
 * @param {string} code
 * @param {string} lang
 * @returns {any[][]}
 */
export function highlightLines(code, lang) {
  const spans = spansOf(code, lang);
  let next = 0;
  let start = 0;
  return code.split("\n").map((line) => {
    const end = start + line.length;
    const out = [];
    let at = start;
    while (next < spans.length && spans[next][0] < end) {
      const [from, to, kind] = spans[next];
      const a = Math.max(from, start), b = Math.min(to, end);
      if (a < b && line.length <= LONG_LINE) {
        if (a > at) out.push(code.slice(at, a));
        out.push(h("span", { class: `t-${kind}` }, code.slice(a, b)));
        at = b;
      }
      if (to > end) break;
      next++;
    }
    if (at < end) out.push(code.slice(at, end));
    start = end + 1;
    return out;
  });
}

/** @param {string} code @param {string} lang @returns {any[]} */
export function highlight(code, lang) {
  return highlightLines(code, lang).flatMap((line, i) => (i ? ["\n", ...line] : line));
}
