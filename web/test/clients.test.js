import { test } from "node:test";
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { existsSync } from "node:fs";
import { clients, onPrivateNetwork, onThisComputer, reachWarning, setup, shellQuote, viaBonito } from "../static/lib/clients.js";

const origin = "https://drive.example.com";
const token = "bon_ABC123";
const sh = { skip: !existsSync("/bin/sh") && "needs a POSIX shell" };
const hostile = ["plain", "a b", "it's", `"$(touch nope)" \`id\``, "back\\slash", "a\\'b", "#x;y|z&", "new\nline", ""];

/** The words a shell makes of a command line. */
const words = (line) => execFileSync("/bin/sh", ["-c", `claude() { for word in "$@"; do printf '%s\\0' "$word"; done; }\n${line}`], { encoding: "utf8" }).split("\0").slice(0, -1);

test("shell quoting keeps any text one word", sh, () => {
  for (const text of hostile) assert.deepEqual(words(`claude ${shellQuote(text)}`), [text]);
});

test("Claude Code gets one command", sh, () => {
  const got = setup("claude", { origin, token, drive: "drv_1" });
  assert.equal(got.kind, "terminal");
  assert.deepEqual(words(got.text), ["mcp", "add", "--transport", "http", "--scope", "user", "bonito", `${origin}/mcp?drive=drv_1`, "--header", `Authorization: Bearer ${token}`]);
});

test("a sandbox gets its variables", sh, () => {
  const got = setup("sandbox", { origin, token, drive: "drv_it's" });
  const out = execFileSync("/bin/sh", ["-c", `${got.text}\nenv`], { encoding: "utf8", env: {} });
  for (const line of [`BONITO_URL=${origin}`, `BONITO_TOKEN=${token}`, "BONITO_DRIVE=drv_it's"]) assert.ok(out.split("\n").includes(line), line);
});

test("files are spelled as each client reads them", () => {
  const url = `${origin}/mcp`, headers = { Authorization: `Bearer ${token}` };
  const want = {
    cursor: ["~/.cursor/mcp.json", { url, headers }],
    vscode: ["~/.copilot/mcp-config.json", { type: "http", url, headers, tools: ["*"] }],
    gemini: ["~/.gemini/settings.json", { httpUrl: url, headers }],
    other: [undefined, { type: "http", url, headers }],
  };
  for (const [id, [path, entry]] of Object.entries(want)) {
    const got = setup(id, { origin, token });
    assert.equal(got.kind, "file", id);
    assert.equal(got.path, path, id);
    assert.deepEqual(JSON.parse(got.text), { mcpServers: { bonito: entry } }, id);
  }
  const codex = setup("codex", { origin, token });
  assert.equal(codex.path, "~/.codex/config.toml");
  assert.equal(codex.text, `[mcp_servers.bonito]\nurl = "${url}"\nhttp_headers = { "Authorization" = "Bearer ${token}" }`);
});

test("every choice has a setup that carries the token and says what happens next", () => {
  for (const { id } of clients) {
    const got = setup(id, { origin, token, drive: "drv_1" });
    assert.ok(got.text.includes(token), id);
    assert.ok(got.note, id);
  }
});

test("with bonito installed it is one command, for the clients bonito knows", sh, () => {
  const got = viaBonito("claude", { origin, token });
  assert.deepEqual(words(got.text.replace(/^bonito/, "claude")), ["connect", "claude", "--url", origin, "--token", token]);
  assert.equal(viaBonito("other", { origin, token }), undefined);
  assert.equal(viaBonito("sandbox", { origin, token }), undefined);
});

test("says when an address will not work", () => {
  assert.ok(onThisComputer("http://127.0.0.1:7420/join#x"));
  assert.ok(onThisComputer("http://127.0.1.1:7420"));
  assert.ok(onThisComputer("http://LOCALHOST.:7420"));
  assert.ok(onThisComputer("http://app.localhost:7420"));
  assert.ok(onThisComputer("http://[::1]:7420"));
  assert.ok(onThisComputer("https://[::ffff:127.0.0.1]:7421"));
  assert.ok(!onThisComputer("https://192.168.1.5:7421"));
  assert.ok(!onThisComputer("https://127.example.com"));
  assert.equal(reachWarning("claude", "http://127.0.0.1:7420"), "");
  assert.equal(reachWarning("claude", origin), "");
  assert.match(reachWarning("claude", "https://192.168.1.5:7421"), /own certificate/);
  assert.match(reachWarning("sandbox", "https://studio.local:7421"), /own certificate/);
  assert.match(reachWarning("sandbox", "http://localhost:7420"), /only works on this computer/);
});

test("distinguishes host-only, private network, and public-looking addresses", () => {
  for (const local of [
    "http://127.0.0.1:7420/join#x",
    "http://localhost:7420/signin#x",
    "http://[::1]:7420/join#x",
  ]) {
    assert.equal(onThisComputer(local), true, local);
    assert.equal(onPrivateNetwork(local), false, local);
  }
  for (const priv of [
    "https://192.168.1.5:7421/join#x.fp",
    "http://10.0.0.5:7420/join#x",
    "https://172.16.0.1:7421/signin#x.fp",
    "https://172.31.255.254:7421/join#x.fp",
    "https://100.64.0.1:7421/join#x.fp",
    "https://100.127.255.254:7421/signin#x.fp",
    "http://169.254.1.2:7420/join#x",
    "https://[fd00::1]:7421/join#x.fp",
    "https://[fc00::1]:7421/signin#x.fp",
    "https://[fe80::1]:7421/join#x.fp",
    "https://[::ffff:192.168.1.5]:7421/join#x.fp",
    "https://studio.local:7421/join#x.fp",
    "http://macbook:7420/join#x",
    "https://files.internal:7421/signin#x",
  ]) {
    assert.equal(onThisComputer(priv), false, priv);
    assert.equal(onPrivateNetwork(priv), true, priv);
  }
  for (const pub of [
    "https://drive.example.com/join#x",
    "https://drive.example.test/join#x",
    "https://172.15.255.254:7421/join#x.fp",
    "https://172.32.0.1:7421/join#x.fp",
    "https://100.63.255.254:7421/join#x.fp",
    "https://100.128.0.1:7421/join#x.fp",
    "https://203.0.113.10:7421/join#x.fp",
    "https://[2001:db8::1]:7421/join#x.fp",
    "https://127.example.com/join#x",
  ]) {
    assert.equal(onThisComputer(pub), false, pub);
    assert.equal(onPrivateNetwork(pub), false, pub);
  }
});
