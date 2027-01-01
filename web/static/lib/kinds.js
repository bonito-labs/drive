const table = (groups) => new Map(Object.entries(groups).flatMap(([value, list]) => list.split(" ").map((ext) => [ext, value])));

const KINDS = table({
  markdown: "md markdown mdx",
  table: "csv tsv",
  text: "txt text log ini cfg conf env lock srt vtt tex rst org",
  image: "png jpg jpeg gif webp avif bmp ico",
  svg: "svg",
  html: "html htm",
  pdf: "pdf",
  audio: "mp3 wav m4a aac ogg oga flac opus",
  video: "mp4 m4v mov webm mkv ogv",
  archive: "zip tar gz tgz bz2 xz zst 7z rar jar dmg iso",
});

const LANGS = table({
  js: "js jsx mjs cjs",
  ts: "ts tsx mts cts",
  go: "go",
  python: "py pyi",
  rust: "rs",
  java: "java",
  c: "c h",
  cpp: "cpp cc cxx hpp hh hxx",
  swift: "swift",
  ruby: "rb rake gemspec",
  sh: "sh bash zsh",
  sql: "sql",
  json: "json jsonl ndjson geojson",
  yaml: "yaml yml",
  toml: "toml",
  css: "css",
  html: "html htm xml svg plist",
  diff: "diff patch",
});

const NAMED = new Map([
  ["dockerfile", "sh"], ["makefile", "sh"], ["gemfile", "ruby"], ["rakefile", "ruby"],
  [".bashrc", "sh"], [".zshrc", "sh"], [".profile", "sh"],
]);

function extension(name) {
  const dot = name.lastIndexOf(".");
  return dot > 0 ? name.slice(dot + 1).toLowerCase() : "";
}

/** @param {string} name @returns {string} a highlight language, or "" */
export function langOf(name) {
  return NAMED.get(name.toLowerCase()) ?? LANGS.get(extension(name)) ?? "";
}

/**
 * @param {{name: string, kind: string}} entry
 * @returns {"folder"|"markdown"|"table"|"code"|"text"|"image"|"svg"|"html"|"pdf"|"audio"|"video"|"archive"|"other"}
 */
export function kindOf({ name, kind }) {
  if (kind === "folder") return "folder";
  const known = KINDS.get(extension(name));
  if (known) return /** @type {any} */ (known);
  if (langOf(name)) return "code";
  const plain = name.startsWith(".") ? extension(name) === "" : /^(readme|license|licence|notice|changelog|authors|copying)$/i.test(name);
  return plain ? "text" : "other";
}

/**
 * Text of a file, or null for binary content. Only a prefix may end inside a character.
 * @param {Uint8Array} bytes
 * @param {{cut?: boolean}} [options] Set cut to false when the whole file is present.
 * @returns {string|null}
 */
export function decodeText(bytes, { cut = true } = {}) {
  const encoding = bytes[0] === 0xff && bytes[1] === 0xfe ? "utf-16le"
    : bytes[0] === 0xfe && bytes[1] === 0xff ? "utf-16be" : "utf-8";
  try {
    const text = new TextDecoder(encoding, { fatal: true }).decode(bytes, { stream: cut });
    return text.includes("\0") ? null : text;
  } catch {
    return null;
  }
}

/** @param {Uint8Array} bytes @returns {boolean} */
export function isText(bytes) {
  return decodeText(bytes) !== null;
}

const LOCAL = new Set([
  ".git", ".hg", ".svn", ".jj", "node_modules", ".venv", "venv", "__pycache__", "target",
  ".ds_store", "thumbs.db", "desktop.ini", ".cc-writes", ".spotlight-v100", ".trashes", ".fseventsd",
  ".temporaryitems", ".documentrevisions-v100", ".apdisk",
]);

const REPOSITORIES = new Set([".git", ".hg", ".svn", ".jj", ".bzr", "git~1", "hg~1", "svn~1", "jj~1", "bzr~1"]);
const UNSEEN = /[\u200c-\u200f\u202a-\u202e\u206a-\u206f\ufeff]/g;

// Mirrors names.Repository: the long s is the only other letter that folds into one of these.
const isRepository = (name) => name.split("\\").some((part) => REPOSITORIES.has(
  part.replace(UNSEEN, "").toLowerCase().replaceAll("\u017f", "s").split(":")[0].replace(/[. ]+$/, "")));

/** Mirrors names.Local on the server. @param {string} path @returns {boolean} */
export function isLocal(path) {
  return path.split("/").some((part) => {
    // Go lowers U+0130 to a plain i; JavaScript would add a combining dot.
    const folded = part.replaceAll("\u0130", "i").toLowerCase();
    return LOCAL.has(folded) || isRepository(part) || part.startsWith("._") || part.startsWith(".nfs") ||
      folded === ".env" || (folded.startsWith(".env.") && folded !== ".env.example");
  });
}

const MARK = " (conflict ";

/**
 * @param {string} name
 * @returns {{original: string, who: string, day: string}|null}
 */
export function isConflictCopy(name) {
  const at = name.lastIndexOf(MARK);
  if (at < 0) return null;
  const match = /^([^]*) (\d{4}-\d{2}-\d{2})(?: \d+)?\)(\.[^.]*)?$/.exec(name.slice(at + MARK.length));
  if (!match) return null;
  const [, who, day, ext = ""] = match;
  return { original: name.slice(0, at) + ext, who, day };
}
