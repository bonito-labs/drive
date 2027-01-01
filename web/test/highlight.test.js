import { test } from "node:test";
import assert from "node:assert/strict";
import { highlight, highlightLines } from "../static/lib/highlight.js";

const LANGS = ["js", "ts", "go", "python", "rust", "java", "c", "cpp", "swift", "ruby", "sh", "sql", "json", "yaml", "toml", "css", "html", "diff", "nope", "constructor"];
const text = (parts) => parts.map((p) => (typeof p === "string" ? p : p.props.children)).join("");
const marked = (code, lang, kind) => highlight(code, lang).filter((p) => p.props?.class === `t-${kind}`).map((p) => p.props.children);

test("the text is never changed", () => {
  let seed = 11;
  const random = (n) => (seed = (seed * 48271) % 2147483647) % n;
  const bits = ["a", "if", " ", "\n", "\r", '"', "'", "`", "\\", "/", "*", "#", "-", "<", ">", "!", "=", ":", "1.5", "é", "😀", "@@", "+", "r#", '"""'];
  for (let round = 0; round < 3000; round++) {
    const code = Array.from({ length: random(60) }, () => bits[random(bits.length)]).join("");
    const lang = LANGS[round % LANGS.length];
    assert.equal(text(highlight(code, lang)), code, `${lang} ${JSON.stringify(code)}`);
    const lines = highlightLines(code, lang);
    assert.deepEqual(lines.map(text), code.split("\n"));
  }
});

test("colours the basics", () => {
  assert.deepEqual(marked('const a = "x\\"y"; // no\n', "js", "key"), ["const"]);
  assert.deepEqual(marked('const a = "x\\"y"; // no\n', "javascript", "str"), ['"x\\"y"']);
  assert.deepEqual(marked("x = 1 # it's\n", "py", "com"), ["# it's"]);
  assert.deepEqual(marked("fn f<'a>(x: &'a str) { 'c' }", "rust", "str"), ["'c'"]);
  assert.deepEqual(marked("SELECT 1 -- x", "sql", "key"), ["SELECT"]);
  assert.deepEqual(marked("a-b: 1\n- name: x y\nurl: http://h/#f", "yaml", "key"), ["a-b", "name", "url"]);
  assert.deepEqual(marked('<a href="u">don\'t</a>', "html", "str"), ['"u"']);
  assert.deepEqual(marked("+a\n-b\n@@ x\n+++ f", "diff", "add"), ["+a"]);
  assert.deepEqual(marked("if", "nope", "key"), []);
});

test("Python comments can start immediately after code", () => {
  const code = "x=1#return True";
  assert.deepEqual(marked(code, "python", "com"), ["#return True"]);
  assert.deepEqual(marked(code, "python", "key"), []);
  assert.deepEqual(marked(code, "sh", "com"), []);
});

test("comments and strings run across lines", () => {
  const lines = highlightLines("a /* one\ntwo\nthree */ b", "c");
  assert.deepEqual(lines.map((l) => l.find((p) => p.props)?.props.children), ["/* one", "two", "three */"]);
});

test("long lines are plain and hostile input is quick", () => {
  const long = `"${"a".repeat(3000)}"`;
  assert.deepEqual(highlight(long, "js"), [long]);
  assert.equal(highlightLines(`/*\n${long}\n*/`, "js")[2][0].props.class, "t-com");
  const start = performance.now();
  for (const code of ["/*".repeat(100000), '"\\'.repeat(100000), "a".repeat(200000), " ".repeat(200000) + "#", "a:".repeat(100000), "- ".repeat(100000) + "a:", "<!--".repeat(50000)]) {
    for (const lang of LANGS) highlightLines(code, lang);
  }
  assert.ok(performance.now() - start < 30000, `${(performance.now() - start).toFixed(0)} ms`);
});
