import { sha256Hex } from "./sha256.js";
import { onPrivateNetwork, onThisComputer } from "./clients.js";

export const BLOCK_SIZE = 4 << 20;
export const MAX_INLINE = 64 << 10;
export const MAX_OPS = 1000;
const OFFLINE_MESSAGE = "Cannot reach the server. Check that it is running, then try again.";
const RETRY_STATUS = new Set([502, 503, 504]);
const GET_RETRIES = 2;
const COMMIT_RETRIES = 4;

export class ApiError extends Error {
  /** @param {{code: string, message: string, status?: number, op?: number, current?: object, blocks?: string[]}} fields */
  constructor({ code, message, status = 0, op, current, blocks }) {
    super(message);
    this.name = "ApiError";
    this.code = code;
    this.status = status;
    this.op = op;
    this.current = current;
    this.blocks = blocks;
  }
}

let signedOut = null;
const signingOut = new Set();
let forbidden = null;
let ahead = 0;

/** The time on the server, which decides what has expired. This computer's clock may be wrong. */
export const serverNow = () => Date.now() + ahead;

let sleep = (ms, signal) => new Promise((resolve, reject) => {
  if (signal?.aborted) return reject(signal.reason);
  const abort = () => {
    clearTimeout(timer);
    reject(signal.reason);
  };
  const timer = setTimeout(() => {
    signal?.removeEventListener("abort", abort);
    resolve();
  }, ms);
  signal?.addEventListener("abort", abort, { once: true });
});

/** @param {(explicit?: boolean) => void} fn called after signing out or when the server no longer knows this browser */
export function onSignedOut(fn) {
  signedOut = fn;
}

/** Stop background reads before this browser loses its session. A refused sign-out resumes them. */
export function onSigningOut(fn) {
  signingOut.add(fn);
  return () => signingOut.delete(fn);
}

async function endSession(path) {
  for (const notify of signingOut) notify(true);
  try {
    return await request("DELETE", path);
  } catch (error) {
    for (const notify of signingOut) notify(false);
    throw error;
  }
}

/** @param {() => void} fn called when the server refuses a change, as when someone's role has changed */
export function onForbidden(fn) {
  forbidden = fn;
}

/** @param {{sleep?: (ms: number, signal?: AbortSignal) => Promise<void>}} options */
export function configure(options) {
  if (options.sleep) sleep = options.sleep;
}

/** Waits before try number `attempt` (from 0), doubling each time. */
export function backoff(attempt, signal) {
  return sleep(Math.min(8000, 300 * 2 ** attempt) * (0.5 + Math.random() / 2), signal);
}

/** @param {unknown} error true when the same request may work a little later */
export function isTransient(error) {
  return error instanceof ApiError && (error.code === "offline" || RETRY_STATUS.has(error.status));
}

function byStatus(status) {
  const known = {
    400: ["invalid", "The server could not use that request. Reload the page and try again."],
    401: ["unauthorized", "You are signed out. Sign in again."],
    403: ["forbidden", "You are not allowed to do that."],
    404: ["not_found", "That is not there anymore. Reload the page."],
    413: ["too_large", "That is too large for the server."],
    429: ["rate_limited", "Too many requests. Wait a moment, then try again."],
    502: ["unavailable", "The server is not answering. Try again in a moment."],
    503: ["unavailable", "The server is busy. Try again in a moment."],
    504: ["unavailable", "The server took too long. Try again in a moment."],
    507: ["full", "The server is out of space. Free some space, then try again."],
  };
  const [code, message] = known[status] ?? ["internal", `The server had a problem (${status}). Try again.`];
  return new ApiError({ code, message, status });
}

async function errorFrom(response) {
  try {
    const { error } = await response.json();
    if (typeof error?.code === "string") {
      const fallback = byStatus(response.status).message;
      return new ApiError({ ...error, message: error.message || fallback, op: error.op ?? 0, status: response.status });
    }
  } catch {
    // A proxy or a crash can answer with something that is not JSON.
  }
  return byStatus(response.status);
}

function queryString(query) {
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries(query ?? {})) {
    if (value === undefined || value === null || value === "" || value === false) continue;
    params.set(key, String(value));
  }
  const text = params.toString();
  return text ? `?${text}` : "";
}

async function attempt(url, path, init, raw, quiet) {
  const lost = (cause) => {
    if (init.signal?.aborted || cause?.name === "AbortError") return cause;
    return new ApiError({ code: "offline", message: OFFLINE_MESSAGE });
  };
  let response;
  try {
    response = await fetch(url, init);
  } catch (cause) {
    throw lost(cause);
  }
  if (!response.ok) {
    const error = await errorFrom(response);
    if (!quiet && response.status === 401 && path !== "/v1/session" && path !== "/v1/setup") {
      error.message = byStatus(401).message;
      signedOut?.();
    }
    if (!quiet && response.status === 403 && init.method !== "GET" && path !== "/v1/session" && path !== "/v1/setup") forbidden?.();
    throw error;
  }
  if (raw === true) return response;
  if (!raw) {
    const off = Date.parse(response.headers.get("Date") ?? "") - Date.now();
    if (!Number.isNaN(off)) ahead = Math.abs(off) < 5000 ? 0 : off;
  }
  if (response.status === 204) return undefined;
  let body;
  try {
    body = raw === "bytes" ? new Uint8Array(await response.arrayBuffer()) : await response.text();
  } catch (cause) {
    throw lost(cause);
  }
  if (raw === "bytes") return body;
  if (!body) return undefined;
  try {
    return JSON.parse(body);
  } catch {
    throw new ApiError({ code: "internal", message: "The server sent an answer this page cannot read. Reload the page.", status: response.status });
  }
}

/**
 * @param {string} method
 * @param {string} path
 * @param {{query?: object, body?: unknown, signal?: AbortSignal, raw?: boolean | "bytes", headers?: object, retries?: number, beforeSend?: (signal: AbortSignal) => Promise<void>, quiet?: boolean}} [options]
 *   raw true answers the Response, "bytes" its body. retries is only for requests that are safe to send again. quiet suppresses global 401/403 handlers.
 */
export async function request(method, path, { query, body, signal, raw, headers, retries, beforeSend, quiet } = {}) {
  const init = { method, signal, credentials: "same-origin", headers: { ...headers } };
  if (method !== "GET") init.headers["Bonito-Console"] = "1";
  if (body instanceof Uint8Array || body instanceof ArrayBuffer || (typeof Blob === "function" && body instanceof Blob)) {
    init.headers["Content-Type"] = "application/octet-stream";
    init.body = body;
  } else if (body !== undefined) {
    init.headers["Content-Type"] = "application/json";
    init.body = JSON.stringify(body);
  }
  const limit = retries ?? (method === "GET" ? GET_RETRIES : 0);
  for (let n = 0; ; n++) {
    try {
      if (beforeSend) await beforeSend(signal);
      return await attempt(path + queryString(query), path, init, raw, quiet);
    } catch (error) {
      if (n >= limit || !isTransient(error)) throw error;
      await backoff(n, signal);
    }
  }
}

const part = encodeURIComponent;
const nanoseconds = (seconds) => (seconds ? Math.round(seconds) * 1e9 : undefined);
const list = async (path, field, signal) => (await request("GET", path, { signal }))[field] ?? [];

/**
 * Only the server's admin gets an answer. Others can check the address after making a link.
 * @returns {Promise<"local"|"private"|"relay-off"|"relay-pending"|"">}
 */
export async function serverReach(signal) {
  try {
    const state = await request("GET", "/v1/server", { signal });
    if (state.relay && !state.share) return "relay-off";
    if (state.relay && state.relay_connected === false) return "relay-pending";
    if (!state.share && onThisComputer(state.url)) return "local";
    if (onPrivateNetwork(state.url)) return "private";
    return "";
  } catch (error) {
    if (error.status === 403 || error.status === 404) return "";
    throw error;
  }
}

/** Only the server's admin gets an answer. Others can check the address after making a link. */
export async function localOnly(signal) {
  const reach = await serverReach(signal);
  return reach === "local" || reach === "relay-off";
}

/** Offer a public MCP URL only when this HTTPS server also handles approval. */
export async function mcpSignInURL(signal) {
  if (location.protocol !== "https:") return "";
  const origin = location.origin;
  const url = `${origin}/mcp`;
  try {
    const response = await fetch("/.well-known/oauth-protected-resource/mcp", {
      method: "GET", mode: "same-origin", credentials: "omit", redirect: "error", signal,
    });
    if (!response.ok) return "";
    const { resource, authorization_servers: servers, scopes_supported: scopes } = await response.json();
    if (resource !== url || !Array.isArray(servers) || servers.length !== 1 || servers[0] !== origin) return "";
    if (!Array.isArray(scopes) || !scopes.includes("drive:read") || !scopes.includes("drive:write")) return "";
    return url;
  } catch {
    return ""; // A token still works when discovery is unavailable.
  }
}

export const account = {
  /** look has a server that shares its drives ask for news now. */
  me: (look, options) => request("GET", "/v1/me", { query: { look }, ...options }),
  renameMe: (user, name) => request("PATCH", "/v1/me", { body: { user: user.id, previous: user.name, name } }),
  /** Where the server keeps large files. Only its admin gets an answer. */
  storage: () => request("GET", "/v1/storage"),
  limitStorage: (bytes) => request("POST", "/v1/storage/limit", { body: { bytes } }),
  linkStorage: (bucket, keys) => request("POST", "/v1/storage", { body: { bucket, keys } }),
  drives: () => list("/v1/drives", "drives"),
  createDrive: (name) => request("POST", "/v1/drives", { body: { name } }),
  renameDrive: (id, name) => request("PATCH", `/v1/drives/${part(id)}`, { body: { name } }),
  deleteDrive: (id) => request("DELETE", `/v1/drives/${part(id)}`),
  members: (id) => list(`/v1/drives/${part(id)}/members`, "members"),
  setMember: (id, user, role) => request("PUT", `/v1/drives/${part(id)}/members/${part(user)}`, { body: { role } }),
  removeMember: (id, user) => request("DELETE", `/v1/drives/${part(id)}/members/${part(user)}`),
  invites: (id) => list(`/v1/drives/${part(id)}/invites`, "invites"),
  createInvite: (id, role, ttlSeconds) =>
    request("POST", `/v1/drives/${part(id)}/invites`, { body: { role, ttl: nanoseconds(ttlSeconds) } }),
  revokeInvite: (id, invite) => request("DELETE", `/v1/drives/${part(id)}/invites/${part(invite)}`),
  tokens: (signal) => list("/v1/tokens", "tokens", signal),
  createToken: ({ label, kind, grants, ttlSeconds }) =>
    request("POST", "/v1/tokens", { body: { label, kind, grants, ttl: nanoseconds(ttlSeconds) } }),
  extendToken: (id, seconds) => request("PATCH", `/v1/tokens/${part(id)}`, { body: { ttl: seconds * 1e9 } }),
  /** What revoking it would end, without ending anything. */
  endsWith: (id, signal) => request("GET", `/v1/tokens/${part(id)}/ends`, { signal }),
  revokeToken: (id, current = false) => {
    const path = `/v1/tokens/${part(id)}`;
    return current ? endSession(path) : request("DELETE", path);
  },
  /** Whether first-owner setup is available on this server. Older servers may answer 404. */
  setupStatus: async (signal, { retries = 0 } = {}) => {
    try {
      const state = await request("GET", "/v1/setup", { signal, retries });
      return { available: state?.available === true };
    } catch (error) {
      if (error.status === 404) return { available: false };
      throw error;
    }
  },
  /** Claims first ownership with the server's one-time setup code. */
  setup: (code) => request("POST", "/v1/setup", { body: { code } }),
  /** Provider sign-in is optional. Its absence must not change the browser session. */
  managedStatus: (signal) => request("GET", "/signin/managed", { signal, retries: 0, quiet: true }),
  startManaged: (signal) => request("POST", "/signin/managed/start", { signal, body: {}, quiet: true }),
  /** With `as`, the id of who is signed in, the link of anyone else is refused and stays unused. */
  signIn: ({ code, token, as }) => request("POST", "/v1/session", { body: code ? { code, as } : { token } }),
  signOut: async () => {
    await endSession("/v1/session");
    signedOut?.(true);
  },
  link: () => request("POST", "/v1/session/links", { body: {} }),
  device: (userCode) => request("GET", `/v1/device/${part(userCode)}`),
  decideDevice: (userCode, approve) => request("POST", `/v1/device/${part(userCode)}`, { body: { approve } }),
  previewInvite: (code) => request("POST", "/v1/join/preview", { body: { code } }),
  join: (code, name) => request("POST", "/v1/join", { body: { code, name } }),
};

export function toBase64(bytes) {
  let binary = "";
  for (let i = 0; i < bytes.length; i += 0x8000) binary += String.fromCharCode(...bytes.subarray(i, i + 0x8000));
  return btoa(binary);
}

/** @param {string} id drive id */
export function openDrive(id) {
  const base = `/v1/drives/${part(id)}`;
  const get = (path, query, signal) => request("GET", base + path, { query, signal });

  const drive = {
    id,
    info: (signal) => get("", undefined, signal),
    stat: (path, signal) => get("/stat", { path }, signal),
    statID: (entryID, signal) => get("/stat", { id: entryID }, signal),
    list: ({ folder, recursive, glob, deleted, asOf, cursor, limit } = {}, signal) =>
      get("/entries", { folder, recursive, glob, deleted, as_of: asOf, cursor, limit }, signal),

    /** Follows cursors. `more` is true when it stopped at `max`. */
    async listAll(options = {}, { signal, onPage, max = Infinity } = {}) {
      const entries = [];
      let cursor = options.cursor;
      do {
        const page = await drive.list({ ...options, cursor }, signal);
        entries.push(...page.entries);
        cursor = page.cursor;
        onPage?.(page.entries, entries.length, page.snapshot);
      } while (cursor && entries.length < max);
      const more = Boolean(cursor) || entries.length > max;
      if (entries.length > max) entries.length = max;
      return { entries, more };
    },

    /** A folder page can be empty and still have a cursor after a long run of files. */
    async folders(folder, expected, signal) {
      let id = expected;
      for (let attempt = 0; attempt < 2; attempt++) {
        const entries = [];
        let seq, cursor;
        do {
          const page = await get("/folders", { folder, id, cursor, limit: 1000 }, signal);
          id ??= page.id;
          seq ??= page.seq;
          if (seq !== page.seq) break;
          entries.push(...page.entries);
          cursor = page.cursor;
        } while (cursor);
        if (!cursor) return { id, entries };
      }
      throw new Error("This folder changed while it was opening. Try again.");
    },

    manifest: (entryID, rev, signal) => get("/manifest", { id: entryID, rev }, signal),
    recent: (folder, signal, folderID) => get("/recent", { folder, id: folderID }, signal),
    history: ({ path, id: entryID, user, session, before, limit } = {}, signal) =>
      get("/history", { path, id: entryID, user, session, before, limit }, signal),
    changes: (after, { signal } = {}) => get("/changes", { after }, signal),
    eventsURL: (after) => `${base}/events${queryString({ after: String(after) })}`,
    grep: ({ pattern, literal, ignoreCase, folder, glob, context, limit, cursor }, signal) =>
      request("POST", `${base}/grep`, {
        body: { pattern, literal, ignore_case: ignoreCase, folder, glob, context, limit, cursor },
        signal,
        retries: GET_RETRIES,
      }),
    search: ({ query, folder, limit }, signal) => request("POST", `${base}/search`, { body: { query, folder, limit }, signal, retries: GET_RETRIES }),
    links: () => list(`${base}/links`, "links"),
    createLink: (entryID, seconds, rev) => request("POST", `${base}/links`, { body: { id: entryID, rev, ttl: seconds * 1e9 } }),
    revokeLink: (link) => request("DELETE", `${base}/links/${part(link)}`),
    held: (hold, signal) => get(`/holds/${part(hold)}`, undefined, signal),
    undo: (body) => request("POST", `${base}/undo`, { body }),

    /**
     * Content with `data` (a Uint8Array too large to go inline) is sent as blocks first.
     * The same key and body are used for every try, so a commit never applies twice.
     * @param {object[]} ops
     * @param {{message?: string, key?: string, signal?: AbortSignal, meant?: boolean}} [options] meant: a person confirmed that a lot may be deleted
     */
    async commit(ops, { message, key = newKey(), signal, meant } = {}) {
      const prepared = [];
      for (const op of ops) prepared.push(op.content?.data ? { ...op, content: await sendContent(op.content.data, signal) } : op);
      return request("POST", `${base}/commits`, { body: { key, message, deletes: meant ? "meant" : undefined, ops: prepared }, signal, retries: COMMIT_RETRIES });
    },

    async missing(hashes, { signal, beforeSend } = {}) {
      const answer = await request("POST", `${base}/blocks/missing`, { body: { hashes }, signal, retries: GET_RETRIES, beforeSend });
      return answer.missing ?? [];
    },

    async putBlock(hash, bytes, { signal, onProgress, beforeSend } = {}) {
      await request("PUT", `${base}/blocks/${part(hash)}`, { body: bytes, signal, beforeSend });
      onProgress?.(bytes.length);
    },

    fileURL(path, { rev, id: entryID, download } = {}) {
      const encoded = path.split("/").map(part).join("/");
      return `${base}/files/${encoded}${queryString({ rev, download: download ? "1" : "", id: rev > 0 ? entryID : undefined })}`;
    },

    /** A small copy of one revision of a picture. It answers with nothing when there is none. */
    thumbnailURL: (entryID, rev) => `${base}/thumbnails/${part(entryID)}?rev=${rev}`,

    /**
     * Works for earlier revisions, and for deleted files.
     * @returns {Promise<{bytes: Uint8Array, entry: object, truncated: boolean}>}
     */
    async readRevision(entryID, rev, { maxBytes = Infinity, signal, deleted = false } = {}) {
      const { entry, blocks } = deleted
        ? await lastManifest(entryID, rev, signal)
        : await manifestOf(entryID, rev, signal);
      return { ...await drive.readContent({ size: entry.size, blocks }, { maxBytes, signal }), entry };
    },

    /** @param {{size: number, blocks?: string[], inline?: string}} content of a change, also one that was not made yet */
    async readContent({ size, blocks = [], inline }, { maxBytes = Infinity, signal } = {}) {
      signal?.throwIfAborted();
      const bytes = new Uint8Array(Math.min(size, maxBytes));
      if (inline) bytes.set(Uint8Array.from(atob(inline), (char) => char.charCodeAt(0)).subarray(0, bytes.length));
      if (inline) return { bytes, truncated: bytes.length < size };
      // Before each subsequent block, the output already holds every earlier block in full.
      const offsets = bytes.length > BLOCK_SIZE ? new Map() : null;
      for (let at = 0, i = 0; at < bytes.length; at += BLOCK_SIZE, i++) {
        const hash = blocks[i];
        const from = offsets?.get(hash);
        const block = from === undefined
          ? await request("GET", `${base}/blocks/${part(hash)}`, { raw: "bytes", signal })
          : bytes.subarray(from, from + BLOCK_SIZE);
        if (block.length !== Math.min(BLOCK_SIZE, size - at) || (from === undefined && (await sha256Hex(block)) !== hash)) {
          throw new ApiError({ code: "internal", message: "Part of this file came back damaged. Try again." });
        }
        signal?.throwIfAborted();
        bytes.set(block.subarray(0, bytes.length - at), at);
        if (from === undefined) offsets?.set(hash, at);
      }
      return { bytes, truncated: bytes.length < size };
    },
  };

  async function manifestOf(entryID, rev, signal) {
    try {
      return await drive.manifest(entryID, rev, signal);
    } catch (error) {
      if (error.code !== "not_found") throw error;
      return lastManifest(entryID, rev, signal, error);
    }
  }

  // Trash already knows the revision is a deletion. Only preview the same deletion.
  async function lastManifest(entryID, rev, signal, missing) {
    const { changes } = await drive.history({ id: entryID }, signal);
    const gone = changes[0]?.entry;
    const last = changes.find((change) => !change.entry.deleted);
    if (!gone?.deleted || (rev && rev !== gone.rev) || !last) {
      throw missing ?? new ApiError({ code: "not_found", message: "This version is no longer available." });
    }
    return drive.manifest(entryID, last.entry.rev, signal);
  }

  async function sendContent(data, signal) {
    if (data.length <= MAX_INLINE) return { size: data.length, inline: toBase64(data) };
    const blocks = [];
    for (let at = 0; at < data.length; at += BLOCK_SIZE) {
      const block = data.subarray(at, at + BLOCK_SIZE);
      const hash = await sha256Hex(block);
      if ((await drive.missing([hash], { signal })).length) {
        for (let n = 0; ; n++) {
          try {
            await drive.putBlock(hash, block, { signal });
            break;
          } catch (error) {
            if (n >= COMMIT_RETRIES || !isTransient(error)) throw error;
            await backoff(n, signal);
          }
        }
      }
      blocks.push(hash);
    }
    return { size: data.length, blocks };
  }

  return drive;
}

/** A commit key nobody has used. Unlike randomUUID this also works over plain http. */
export function newKey() {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) => byte.toString(16).padStart(2, "0")).join("");
}
