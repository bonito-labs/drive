import { test } from "node:test";
import assert from "node:assert/strict";
import { markdown } from "../static/lib/markdown.js";

const walk = (node, visit) => {
  if (Array.isArray(node)) node.forEach((n) => walk(n, visit));
  else if (node && typeof node === "object") {
    visit(node);
    walk(node.props.children, visit);
  }
};

const all = (tree, type) => {
  const found = [];
  walk(tree, (n) => n.type === type && found.push(n));
  return found;
};

const text = (node) => {
  if (Array.isArray(node)) return node.map(text).join("");
  if (node == null || node === false) return "";
  return typeof node === "object" ? text(node.props.children) : String(node);
};

const hrefs = (source, options) => all(markdown(source, options), "a").map((a) => a.props.href);

test("source HTML is only ever text", () => {
  const tree = markdown('<script>alert(1)</script>\n\nhi <img src=x onerror=alert(1)> there<!-- secret -->\n\na<br>b\n\n<!--\nhidden\n-->');
  assert.deepEqual(all(tree, "script"), []);
  assert.deepEqual(all(tree, "img"), []);
  assert.match(text(tree), /<script>alert\(1\)<\/script>/);
  assert.match(text(tree), /<img src=x onerror=alert\(1\)>/);
  assert.doesNotMatch(text(tree), /secret|hidden/);
  assert.equal(all(tree, "br").length, 1);
  walk(tree, (n) => assert.ok(!("dangerouslySetInnerHTML" in n.props)));
});

test("entities and escapes are decoded once", () => {
  const tree = markdown('a &amp; b &lt;i&gt; "q" \\* &amp;amp; &#x41; &nope; `&amp;`\n\n```\n&amp; <x>\n```\n');
  const [p] = all(tree, "p");
  assert.equal(text(p), 'a & b <i> "q" * &amp; A &nope; &amp;');
  assert.equal(text(all(tree, "pre")), "&amp; <x>");
});

test("only safe links are followable", () => {
  for (const bad of ["javascript:alert(1)", "JaVaScRiPt:x", "java&#x09;script:x", "&#106;avascript:x", "javascript&colon;x",
    "data:text/html,x", "vbscript:x", "file:///etc/passwd", "//evil.example", "/\\evil.example", "<\tjavascript:x>"]) {
    for (const href of hrefs(`[x](${bad})`, { resolve: (h) => `#/open/${h}` })) assert.match(href, /^#/, bad);
    for (const href of hrefs(`[x][r]\n\n[r]: ${bad}`)) assert.match(href, /^#/, bad);
  }
  assert.deepEqual(hrefs("[a](javascript:x) [b](other.md)"), []);
  assert.deepEqual(hrefs("[a](other.md)", { resolve: () => "javascript:x" }), []);
  assert.deepEqual(hrefs("[a](other.md)", { resolve: () => null }), []);
  const tree = markdown("[w](https://a.example/?q=1&amp;r=2) [m](mailto:a@b.co) [h](#part) [f](other.md)", { resolve: (h) => `/f/${h}` });
  const links = all(tree, "a").map((a) => [a.props.href, a.props.target, a.props.rel]);
  assert.deepEqual(links, [
    ["https://a.example/?q=1&r=2", "_blank", "noopener noreferrer"],
    ["mailto:a@b.co", "_blank", "noopener noreferrer"],
    ["#md-part", undefined, undefined],
    ["/f/other.md", undefined, undefined],
  ]);
});

test("remote images are not loaded", () => {
  const tree = markdown("![cat](https://t.example/p.png) ![](//t.example/q.png) [![badge](https://t.example/b)](https://a.example) ![d](data:image/png;base64,AA)", { resolveImage: (h) => h });
  assert.deepEqual(all(tree, "img"), []);
  assert.deepEqual(all(tree, "a").map((a) => [a.props.href, text(a)]), [["https://t.example/p.png", "cat"], ["https://a.example", "badge"]]);
  const [img] = all(markdown("![cat](pics/c.png)", { resolveImage: (h) => `/raw/${h}` }), "img");
  assert.equal(img.props.src, "/raw/pics/c.png");
  assert.deepEqual(all(markdown("![cat](c.png)"), "img"), []);
});

test("GitHub features", () => {
  const tree = markdown("|a|b|c|\n|:-|:-:|-:|\n|1|2|3|\n\n- [x] done\n- [ ] not\n\n- one\n  - two\n\n3. three\n\n~~gone~~ www.a.example\n");
  assert.deepEqual(all(tree, "th").map((c) => c.props.style.textAlign), ["left", "center", "right"]);
  assert.deepEqual(all(tree, "input").map((i) => [i.props.checked, i.props.disabled]), [[true, true], [false, true]]);
  assert.equal(all(tree, "ul").length, 2);
  assert.equal(all(tree, "ol")[0].props.start, 3);
  assert.equal(all(tree, "del").length, 1);
  assert.equal(all(tree, "a")[0].props.href, "http://www.a.example");
});

test("heading links preserve literal entity names in inline code", () => {
  const tree = markdown("# Use `&amp;`\n\n[Jump](#use-amp)");
  const [heading] = all(tree, "h1");
  assert.equal(text(heading), "Use &amp;");
  assert.equal(all(tree, "a")[0].props.href, `#${heading.props.id}`);
});

test("front matter, heading ids and code", () => {
  const tree = markdown("\uFEFF---\ntitle: Hi\ntags:\n  - a\n  - b\n---\n# A *b* & c?\n\n# A b & c?\n\n```js\nlet x\n```\n");
  const [front] = all(tree, "table");
  assert.equal(front.props.class, "front");
  assert.deepEqual(all(front, "th").map(text), ["title", "tags"]);
  assert.deepEqual(all(front, "td").map(text), ["Hi", "- a\n- b"]);
  assert.deepEqual(all(tree, "h1").map((h) => h.props.id), ["md-a-b--c", "md-a-b--c-1"]);
  assert.equal(all(tree, "span")[0].props.class, "t-key");
  assert.equal(all(markdown("---\n\ntext\n\n---\n"), "table").length, 0);
});

test("large and deeply nested input", () => {
  assert.throws(() => markdown("a".repeat(512 * 1024 + 1)), RangeError);
  assert.throws(() => markdown("é".repeat(300 * 1024)), RangeError);
  const hostile = [
    "> ".repeat(10000) + "a", ">".repeat(10000) + "a", "- ".repeat(10000) + "a", "1. ".repeat(10000) + "a",
    Array.from({ length: 600 }, (_, i) => " ".repeat(i * 2) + "- a").join("\n"),
    "**a ".repeat(30000) + "b** ".repeat(30000), "*a ".repeat(50000) + "b* ".repeat(50000),
    "(*a ".repeat(30000) + "b*) ".repeat(30000), "a*b ".repeat(30000) + "c* ".repeat(30000),
    "**a\n".repeat(30000) + "b**\n".repeat(30000), "2. *a\n".repeat(20000) + "b*\n".repeat(20000),
    "|".repeat(3000) + "\n" + "|-".repeat(3000) + "|\n" + "|\n".repeat(3000),
    "[".repeat(100000), "<!--".repeat(100000),
  ];
  const start = performance.now();
  for (const source of hostile) markdown(source);
  assert.ok(performance.now() - start < 20000, `${(performance.now() - start).toFixed(0)} ms`);
  assert.equal(all(markdown("> ".repeat(10000) + "a"), "pre")[0].props.class, "md-plain");
});

test("ordinary emphasis and code are not taken for hostile input", () => {
  const source = "- **bold** *em* snake_case_name\n".repeat(2000) + "\n```\n" + "**/*.js\n".repeat(500) + "```\n";
  assert.equal(all(markdown(source), "li").length, 2000);
});

test("lines that ended early stay apart, and wrapped text flows together", () => {
  assert.equal(all(markdown("**Launch:** 9 March\n**Price:** 89\nfrom our own site"), "br").length, 2);
  const wrapped = "This paragraph was wrapped by an editor at about seventy characters,\nso its lines are full and the breaks between them mean nothing.";
  assert.equal(all(markdown(wrapped), "br").length, 0);
});
