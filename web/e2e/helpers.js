import { test as base, expect } from "@playwright/test";
import { spawn } from "node:child_process";
import { dirname } from "node:path";
import { createInterface } from "node:readline";

export { expect };

// BONITO_STATIC serves the console from another folder, to try a change without rebuilding.
async function startServer(seed = "demo") {
  const files = process.env.BONITO_STATIC ? ["-static", process.env.BONITO_STATIC] : [];
  // On Windows kill() ends the process without running Go's deferred cleanup.
  const dir = dirname(process.env.BONITO_DEV);
  const child = spawn(process.env.BONITO_DEV, ["-seed", seed, ...files], {
    stdio: ["ignore", "pipe", "inherit"],
    env: { ...process.env, TMPDIR: dir, TEMP: dir, TMP: dir },
  });
  const closed = new Promise((resolve) => child.once("close", resolve));
  const stop = () => {
    child.kill();
    return closed;
  };
  try {
    const line = await new Promise((resolve, reject) => {
      createInterface({ input: child.stdout }).once("line", resolve);
      child.once("error", reject);
      child.once("exit", (code) => reject(new Error(`the dev server stopped: ${code}`)));
    });
    return { server: { ...JSON.parse(line), child }, stop };
  } catch (error) {
    await stop();
    throw error;
  }
}

// Changing the seed should not restart Playwright and the browser. Keep each
// seed on its own dev server, including an explicit "demo" apart from the default.
async function seededServers({}, use) {
  const running = new Map();
  try {
    await use(async (seed) => {
      if (!running.has(seed)) running.set(seed, await startServer(seed));
      return running.get(seed).server;
    });
  } finally {
    await Promise.all(Array.from(running.values(), ({ stop }) => stop()));
  }
}

/** A second client of the server: plain HTTP with the owner's token. */
export class Client {
  constructor({ url, token }) {
    this.url = url;
    this.token = token;
  }

  async send(method, path, body, headers = {}) {
    const raw = typeof body === "string" || body instanceof Uint8Array;
    const answer = await fetch(this.url + path, {
      method,
      headers: { Authorization: `Bearer ${this.token}`, ...(body === undefined || raw ? {} : { "Content-Type": "application/json" }), ...headers },
      body: body === undefined || raw ? body : JSON.stringify(body),
    });
    const text = await answer.text();
    if (!answer.ok) throw new Error(`${method} ${path}: ${answer.status} ${text}`);
    return answer.headers.get("content-type")?.startsWith("application/json") ? JSON.parse(text) : text;
  }

  /** A new drive holding these files; a path ending in "/" is an empty folder. */
  async drive(files = {}) {
    const { id, name } = await this.send("POST", "/v1/drives", { name: `Test ${Math.random().toString(36).slice(2, 9)}` });
    const drive = new Drive(this, id, name);
    const ops = Object.entries(files).map(([path, text]) => {
      if (path.endsWith("/")) return { kind: "mkdir", path: path.slice(0, -1) };
      const bytes = Buffer.from(text);
      return { kind: "put", path, content: { size: bytes.length, inline: bytes.toString("base64") } };
    });
    for (let at = 0; at < ops.length; at += 1000) await drive.commit(ops.slice(at, at + 1000));
    return drive;
  }
}

export class Drive {
  constructor(client, id, name) {
    Object.assign(this, { client, id, name, base: `/v1/drives/${id}` });
  }

  commit(ops) {
    return this.client.send("POST", `${this.base}/commits`, { key: crypto.randomUUID(), ops });
  }

  stat(path) {
    return this.client.send("GET", `${this.base}/stat?path=${encodeURIComponent(path)}`);
  }

  async paths() {
    const { entries } = await this.client.send("GET", `${this.base}/entries?recursive=true&limit=1000`);
    return entries.map((entry) => entry.path + (entry.kind === "folder" ? "/" : "")).sort();
  }

  read(path) {
    return this.client.send("GET", `${this.base}/files/${encodePath(path)}`);
  }

  async write(path, text) {
    const rev = await this.stat(path).then((entry) => entry.rev, () => 0);
    return this.client.send("PUT", `${this.base}/files/${encodePath(path)}?base=${rev}`, text);
  }

  url(path = "", view = "files") {
    return `${this.client.url}/${view}/${this.id}${path ? `/${encodePath(path)}` : ""}`;
  }
}

export const encodePath = (path) => path.split("/").map(encodeURIComponent).join("/");

const CSP = () => document.addEventListener("securitypolicyviolation", (event) => console.error(`CSP violation: ${event.violatedDirective} ${event.blockedURI}`));

/** Opening a sign-in link, the app first asks who it is, which fails until the link is spent (app.js). */
export function forgive(problems) {
  const expected = /status of 401 .*\/v1\/(me|drives)$/;
  problems.seen.splice(0, problems.seen.length, ...problems.seen.filter((text) => !expected.test(text)));
}

export const test = base.extend({
  seed: [undefined, { option: true }],
  serverFor: [seededServers, { scope: "worker" }],
  server: async ({ seed, serverFor }, use) => use(await serverFor(seed)),
  // The seed has only one viewer link. Give this test its own unused link.
  viewerServer: async ({ seed, stopping }, use) => {
    const { server, stop } = await startServer(seed);
    stopping.push(stop);
    await use(server);
  },
  // `problems` needs this, so it runs after the errors were read. An open page reports a server that stops as one.
  stopping: async ({}, use) => {
    const all = [];
    try {
      await use(all);
    } finally {
      await Promise.all(all.map((stop) => stop()));
    }
  },
  client: async ({ server }, use) => use(new Client(server)),
  /** Errors the page reported. A test names the ones it causes on purpose with `allow`. */
  problems: async ({ stopping }, use, info) => {
    const seen = [];
    const allowed = [];
    await use({ seen, allow: (...patterns) => allowed.push(...patterns) });
    // The screenshot of a failed test makes WebKit report the style it injects itself.
    if (info.errors.length) allowed.push(/web-inspector:|Refused to apply a stylesheet/);
    expect(seen.filter((text) => !allowed.some((pattern) => pattern.test(text))), "errors on the page").toEqual([]);
  },
  context: async ({ context, problems }, use) => {
    await context.addInitScript(CSP);
    context.on("console", (message) => message.type() === "error" && problems.seen.push(`${message.text()} ${message.location().url}`));
    context.on("weberror", (error) => problems.seen.push(`page error: ${error.error().message}`));
    await use(context);
  },
  /** Signs the page in as the owner with a fresh one-use link. */
  signIn: async ({ page, client, problems }, use) => use(async (origin) => {
    const { url } = await client.send("POST", "/v1/session/links", {});
    await page.goto(origin ? url.replace(client.url, origin) : url);
    // Most tests start in the workspace. First-run specs use a fresh sign-in
    // link directly so they can exercise the welcome before Files opens.
    const skip = page.getByRole("button", { name: "Skip to Files" });
    await expect(page.locator(".app > main").or(skip)).toBeVisible();
    if (await skip.isVisible()) await skip.click();
    await expect(page.locator(".app > main")).toBeVisible();
    forgive(problems);
  }),
});

export const row = (page, name) => page.getByRole("grid").getByRole("row").filter({ has: page.getByRole("link", { name, exact: true }) });
export const link = (page, name) => page.getByRole("grid").getByRole("link", { name, exact: true });
// The action dialog can open over an existing Settings window.
export const dialog = (page) => page.getByRole("dialog").and(page.locator("dialog:not(.settings-window)"));
export const toast = (page, text) => page.locator(".toast").filter({ hasText: text });
/** The folder is made at once, and then named where it stands. */
export const newFolder = async (page) => {
  await page.getByRole("button", { name: "New", exact: true }).click();
  await page.getByRole("menuitem", { name: "New folder" }).click();
};
export const drivesNav = (page) => page.getByRole("navigation", { name: "Drive" });
export const rename = (page) => page.getByRole("textbox", { name: /^New name for / });

export async function toggleHistory(page) {
  await page.getByRole("button", { name: "More actions", exact: true }).click();
  await page.getByRole("menuitem", { name: "History", exact: true }).click();
}

export async function showFileMode(page, name, current = "Preview") {
  await page.getByRole("button", { name: "More actions", exact: true }).click();
  await expect(page.getByRole("menuitemradio", { name: current, exact: true })).toHaveAttribute("aria-checked", "true");
  await page.getByRole("menuitemradio", { name, exact: true, checked: false }).click();
}
