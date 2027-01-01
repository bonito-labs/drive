import { html, useEffect, useLayoutEffect, useRef, useState } from "../lib/html.js";
import { isTransient, request, serverNow } from "../lib/api.js";
import { visibleName } from "../lib/format.js";
import { checkName } from "../lib/ops.js";
import { Link } from "../lib/router.js";
import { Button, Loading, Name, useLoad } from "../lib/ui.js";
import { Door, validAgentTicket } from "./signin.js";

const expired = "This request expired or was already answered. Start a new connection in your agent.";
const disabled = "This server does not allow agent access for this account. Ask the server administrator.";
const wrongReturn = "Bonito could not verify the return address. Check the connection in your agent before starting again.";

// Registered addresses have no query or fragment. A decision adds only the
// response query. Check the literal loopback address before URL normalizes it.
function callback(address) {
  if (typeof address !== "string" || /[\s\\#]/u.test(address)) return null;
  if (!/^https:\/\/[^/?]+/i.test(address) && !/^http:\/\/(?:127\.0\.0\.1|\[::1\]):[1-9]\d{0,4}(?:[/?]|$)/i.test(address)) return null;
  try {
    const url = new URL(address);
    return url.username || url.password ? null : url;
  } catch {
    return null;
  }
}

function Unavailable({ message, retry }) {
  return html`<${Door} title="Agent connection unavailable" compact>
    <p role="alert">${message}</p>
    <div class="actions">
      ${retry && html`<${Button} tone="primary" onClick=${retry}>Try again<//>`}
      <${Link} class="button" href="/">Go to Bonito Drive<//>
    </div>
  <//>`;
}

export function AgentAccessView({ ticket, me, drives }) {
  if (!validAgentTicket(ticket)) return html`<${Unavailable} message=${expired} />`;
  // Never carry a pending decision or its selected scope to a new request.
  return html`<${AccessRequest} key=${`${me.token.id}/${ticket}`} ticket=${ticket} user=${me.user}
    drives=${drives.filter((drive) => !drive.draft && !drive.deleted)} />`;
}

function AccessRequest({ ticket, user, drives }) {
  const { data, error, loading, reload } = useLoad(
    (signal) => request("GET", "/oauth/request", { query: { ticket }, signal }), [ticket],
  );
  if (loading) return html`<${Loading} label="Opening the agent request" />`;
  if (error) {
    if (isTransient(error)) return html`<${Unavailable} message="Cannot reach Bonito Drive. Check your connection." retry=${reload} />`;
    return html`<${Unavailable} message=${error.status === 403 ? disabled : expired} />`;
  }
  const destination = callback(data?.redirect_uri);
  if (!destination || data.redirect_uri.includes("?")) return html`<${Unavailable} message=${wrongReturn} />`;
  const until = Date.parse(data.expires);
  if (!Number.isFinite(until) || !data.client || typeof data.client !== "string" || typeof data.write !== "boolean") {
    return html`<${Unavailable} message=${expired} />`;
  }
  return html`<${Consent} ticket=${ticket} user=${user} drives=${drives} info=${data} until=${until} destination=${destination} />`;
}

function Consent({ ticket, user, drives, info, until, destination }) {
  const [selected, setSelected] = useState(drives.length === 1 ? drives[0].id : "");
  const [folder, setFolder] = useState("");
  const [edit, setEdit] = useState(false);
  const [busy, setBusy] = useState(null);
  const [failed, setFailed] = useState("");
  const [ended, setEnded] = useState("");
  const sending = useRef();
  const drive = drives.find((item) => item.id === selected);
  const canEdit = info.write && drive?.write;
  const write = Boolean(canEdit && edit);
  const badFolder = folder && (folder !== folder.trim() || folder.split("/").some((part) => checkName(part)));

  useEffect(() => {
    const timer = setTimeout(() => setEnded(expired), Math.max(0, until - serverNow()));
    return () => clearTimeout(timer);
  }, [until]);
  useEffect(() => { if (!canEdit) setEdit(false); }, [canEdit]);
  useLayoutEffect(() => () => sending.current?.abort(), []);

  if (busy === null && (ended || until <= serverNow())) return html`<${Unavailable} message=${ended || expired} />`;

  const decide = async (allow) => {
    if (sending.current || (allow && (!drive || badFolder))) return;
    if (until <= serverNow()) return setEnded(expired);
    const controller = new AbortController();
    sending.current = controller;
    setBusy(allow);
    setFailed("");
    try {
      const answer = await request("POST", "/oauth/decision", {
        signal: controller.signal,
        body: { ticket, allow, drive: allow ? drive.id : "", folder: allow ? folder : "", write: allow && write },
      });
      if (controller.signal.aborted) return;
      const target = callback(answer?.url);
      if (target && target.origin === destination.origin && target.pathname === destination.pathname && target.search) {
        // The answered ticket no longer belongs in the browser's Back history.
        if (location.pathname === "/agent-access") history.replaceState(history.state, "", location.pathname);
        location.assign(answer.url);
        return;
      }
      setEnded(wrongReturn);
    } catch (error) {
      if (controller.signal.aborted) return;
      if (error.status === 404 || error.status === 410) setEnded(expired);
      else if (error.status === 403) setEnded(disabled);
      else if (error.status === 400) setFailed("Check the drive, folder and access level. The folder must already exist.");
      else setEnded("Bonito could not confirm your answer. Check Agents and devices before connecting again.");
    }
    sending.current = null;
    setBusy(null);
  };

  const scope = folder ? html`<span><strong><${Name}>${folder}<//></strong> and its subfolders</span>`
    : drive && html`<span>the entire <strong><${Name}>${drive.name}<//></strong> drive</span>`;
  const action = write ? "read, change and delete" : "read";
  return html`<${Door} title="Connect an agent?" compact>
    <dl class="facts">
      <dt>Agent</dt><dd><${Name}>${info.client}<//></dd>
      <dt>Return to</dt><dd><${Name}>${info.redirect_uri}<//></dd>
      <dt>Signed in as</dt><dd><${Name}>${user.name}<//></dd>
    </dl>
    <p class="caution invite-caution">Continue only if you started this connection and recognize the return address.</p>
    <form onSubmit=${(event) => event.preventDefault()}>
      ${drives.length ? html`
        <p><label class="field"><span>Drive</span>
          <select value=${drive?.id || ""} disabled=${busy !== null} onChange=${(event) => {
            setSelected(event.target.value);
            setEdit(false);
            setFolder("");
            setFailed("");
          }}>
            ${!drive && html`<option value="">Choose a drive</option>`}
            ${drives.map((item) => html`<option key=${item.id} value=${item.id}>${visibleName(item.name)}</option>`)}
          </select>
        </label></p>
        <p><label class="field"><span>Folder (optional)</span>
          <input value=${folder} placeholder="Entire drive" autocomplete="off" autocapitalize="off" spellcheck=${false}
            disabled=${!drive || busy !== null} aria-invalid=${Boolean(badFolder)} aria-describedby=${badFolder ? "folder-error" : undefined}
            onInput=${(event) => { setFolder(event.target.value); setFailed(""); }} />
        </label></p>
        ${badFolder && html`<p id="folder-error" class="field-error" role="alert">Enter a folder path such as projects/launch, or leave it empty for the entire drive.</p>`}
        <p><label class="field"><span>Access</span>
          <select value=${write ? "write" : "read"} disabled=${!canEdit || busy !== null}
            onChange=${(event) => { setEdit(event.target.value === "write"); setFailed(""); }}>
            <option value="read">Read only</option>
            ${canEdit && html`<option value="write">Can edit</option>`}
          </select>
        </label></p>
        ${drive && !badFolder && html`<p>The agent can ${action} existing and future files in ${scope}. Access lasts 24 hours. Revoke it anytime in <strong>Agents and devices</strong>.</p>`}
      ` : html`<p role="alert">You have no drives to share. Create or join a drive, then start a new connection.</p>`}
      ${failed && html`<p class="field-error" role="alert">${failed}</p>`}
      <div class="actions">
        <${Button} tone="primary" disabled=${busy !== null || !drive || Boolean(badFolder)}
          busy=${busy === true} onClick=${() => decide(true)}>${write ? "Allow editing" : "Allow read access"}<//>
        <${Button} disabled=${busy !== null} busy=${busy === false} onClick=${() => decide(false)}>Decline<//>
      </div>
    </form>
  <//>`;
}
