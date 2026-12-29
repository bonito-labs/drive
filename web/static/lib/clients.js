/* What to paste so that an agent reaches the server. The formats are those of internal/connect/clients.go. */

export const clients = [
  { id: "claude", name: "Claude Code" },
  { id: "codex", name: "Codex" },
  { id: "cursor", name: "Cursor" },
  { id: "vscode", name: "VS Code" },
  { id: "gemini", name: "Gemini CLI" },
  { id: "other", name: "Another agent" },
  { id: "sandbox", name: "A sandbox or script" },
];

const NAME = "bonito";

/** @param {string} text @returns {string} one word for sh, bash, zsh and fish, whatever the text holds */
export function shellQuote(text) {
  // fish reads a backslash inside single quotes, so it goes outside them like a quote does.
  return `'${text.replace(/['\\]/g, (char) => `'\\${char}'`)}'`;
}

const json = (entry) => JSON.stringify({ mcpServers: { [NAME]: entry } }, null, 2);

const file = (path, text, note) => ({ kind: "file", path, text, note });

const SETUPS = {
  claude: ({ url, auth }) => ({
    kind: "terminal",
    text: `claude mcp add --transport http --scope user ${NAME} ${shellQuote(url)} --header ${shellQuote(`Authorization: ${auth}`)}`,
    note: `Then start a new Claude Code session. If Terminal says ${NAME} already exists, run \`claude mcp remove ${NAME}\` and paste this again.`,
  }),
  codex: ({ url, auth }) => file("~/.codex/config.toml",
    `[mcp_servers.${NAME}]\nurl = ${JSON.stringify(url)}\nhttp_headers = { "Authorization" = ${JSON.stringify(auth)} }`,
    "Start a new Codex session."),
  cursor: ({ url, auth }) => file("~/.cursor/mcp.json", json({ url, headers: { Authorization: auth } }),
    "Restart Cursor, then turn bonito on in its MCP settings if it is off."),
  vscode: ({ url, auth }) => file("~/.copilot/mcp-config.json", json({ type: "http", url, headers: { Authorization: auth }, tools: ["*"] }),
    "In VS Code, start a new chat with the Copilot harness."),
  gemini: ({ url, auth }) => file("~/.gemini/settings.json", json({ httpUrl: url, headers: { Authorization: auth } }),
    "Start a new Gemini CLI session."),
  other: ({ url, auth }) => file(undefined, json({ type: "http", url, headers: { Authorization: auth } }),
    "Your agent needs to speak MCP over streamable HTTP and send that header."),
  sandbox: ({ origin, token, drive }) => ({
    kind: "terminal",
    text: [["BONITO_URL", origin], ["BONITO_TOKEN", token], ["BONITO_DRIVE", drive]]
      .map(([name, value]) => `export ${name}=${shellQuote(value)}`).join("\n"),
    note: "With bonito installed there, commands such as bonito ls now work on this drive.",
  }),
};

/**
 * @param {string} client an id from `clients`
 * @param {{origin: string, token: string, drive?: string}} access drive is the id
 * @returns {{kind: "terminal"|"file", text: string, path?: string, note?: string}}
 */
export function setup(client, { origin, token, drive = "" }) {
  return SETUPS[client]({ origin, token, drive, url: `${origin}/mcp${drive ? `?drive=${encodeURIComponent(drive)}` : ""}`, auth: `Bearer ${token}` });
}

/** The clients that `bonito connect` knows by the same id. */
const CONNECTS = new Set(["claude", "codex", "cursor", "vscode", "gemini"]);

/**
 * @param {string} client @param {{origin: string, token: string}} access
 * @returns {{kind: "terminal", text: string, note: string}|undefined} the way through an installed bonito, when there is one
 */
export function viaBonito(client, { origin, token }) {
  if (!CONNECTS.has(client)) return undefined;
  return {
    kind: "terminal",
    text: `bonito connect ${client} --url ${shellQuote(origin)} --token ${shellQuote(token)}`,
    note: "It shows what it will change and asks before doing it.",
  };
}

function ipv4Bytes(host) {
  const match = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(host);
  if (!match) return null;
  const octets = match.slice(1).map(Number);
  return octets.every((octet) => octet <= 255) ? octets : null;
}

function ipv4FromHostname(hostname) {
  if (hostname.startsWith("[") && hostname.endsWith("]")) {
    const mapped = /^::ffff:([0-9a-f]{1,4}):([0-9a-f]{1,4})$/.exec(hostname.slice(1, -1));
    if (!mapped) return null;
    const hi = parseInt(mapped[1], 16);
    const lo = parseInt(mapped[2], 16);
    return [hi >> 8, hi & 0xff, lo >> 8, lo & 0xff];
  }
  return ipv4Bytes(hostname);
}

function isPrivateIPv4([a, b]) {
  return a === 10 || (a === 172 && b >= 16 && b <= 31) || (a === 192 && b === 168) ||
    (a === 100 && b >= 64 && b <= 127) || (a === 169 && b === 254);
}

/** @param {string} address a URL @returns {boolean} true when it leads nowhere from another computer */
export function onThisComputer(address) {
  const hostname = new URL(address).hostname.toLowerCase().replace(/\.$/, "");
  if (hostname === "localhost" || hostname.endsWith(".localhost") || hostname === "[::1]" || hostname === "[::]") return true;
  const ipv4 = ipv4FromHostname(hostname);
  return Boolean(ipv4 && (ipv4[0] === 127 || ipv4.every((octet) => octet === 0)));
}

/** @param {string} address a URL @returns {boolean} true when it uses a local/private network or VPN address */
export function onPrivateNetwork(address) {
  if (onThisComputer(address)) return false;
  const hostname = new URL(address).hostname.toLowerCase().replace(/\.$/, "");
  const ipv4 = ipv4FromHostname(hostname);
  if (ipv4) return isPrivateIPv4(ipv4);
  if (hostname.startsWith("[") && hostname.endsWith("]")) {
    const ip = hostname.slice(1, -1);
    const first = parseInt(ip.split(":")[0] || "0", 16);
    return (first & 0xfe00) === 0xfc00 || (first & 0xffc0) === 0xfe80;
  }
  return hostname.endsWith(".local") || hostname.endsWith(".localdomain") || hostname.endsWith(".home.arpa") ||
    hostname.endsWith(".internal") || !hostname.includes(".");
}

/**
 * A server shared on a network has a certificate it made itself, which other programs refuse.
 * @param {string} client @param {string} origin @returns {string} what will not work from here, or ""
 */
export function reachWarning(client, origin) {
  const { protocol, hostname } = new URL(origin);
  const ownCertificate = protocol === "https:" && !onThisComputer(origin) && /^\[.*\]$|^[\d.]+$|\.local$/.test(hostname);
  if (client === "sandbox") {
    if (onThisComputer(origin)) return "This address only works on this computer, so a sandbox elsewhere cannot reach it.";
    return ownCertificate ? "This server uses its own certificate, which a new sandbox does not trust." : "";
  }
  if (!ownCertificate) return "";
  const instead = CONNECTS.has(client) ? " Use the command for a computer with bonito installed instead." : "";
  return `This server uses its own certificate, which most agents refuse.${instead}`;
}
