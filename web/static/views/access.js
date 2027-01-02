import { html, useEffect, useLayoutEffect, useRef, useState } from "../lib/html.js";
import { clearClaimed, isClaimed } from "../lib/account.js";
import { account, mcpSignInURL } from "../lib/api.js";
import { midSentence, plural, visibleName, when, whenExact } from "../lib/format.js";
import { useNow, useStore } from "../lib/store.js";
import { pickFolder } from "../lib/actions.js";
import { clients, reachWarning, setup, shellQuote, viaBonito } from "../lib/clients.js";
import { Bar, Nav, Title, inApp } from "../lib/page.js";
import { Button, Icon, Loading, Name, Notice, Select, ask, cause, openDialog, openMenu, toast, toastError, useLoad } from "../lib/ui.js";
import { LinkWarnings, Paste, endsLater, linkHeading, timeLeft } from "./people.js";
import { FolderRules } from "./folder-rules.js";

const HOUR = 3600;
const here = inApp ? "this Mac" : "this browser";
const LIFETIMES = [[HOUR, "1 hour"], [24 * HOUR, "1 day"], [7 * 24 * HOUR, "7 days"]];

const expired = (token, now) => Boolean(token.expires) && Date.parse(token.expires) <= now;

// Keep a drive's summary and its roster in agreement. An unrestricted
// connection applies to every drive its owner can use.
export function connections(tokens, now, drive) {
  return tokens.filter((token) => !expired(token, now)
    && (!drive || !token.grants?.length || token.grants.some((grant) => grant.drive === drive)));
}

// A narrow roster wraps onto several lines. Keep the label beside the keyboard action in view.
function revealToken(button) {
  if (!button.matches(":focus-visible")) return;
  const row = button.closest("li");
  const target = row.offsetHeight <= row.closest(".settings").clientHeight ? row : button;
  target.scrollIntoView({ block: "nearest", inline: "nearest" });
}

// Tab visits each roster once. Moving inside one keeps the last button as its entry point.
function enterToken({ currentTarget, target }) {
  const before = currentTarget.querySelector('button[tabindex="0"]');
  if (before) before.tabIndex = -1;
  target.tabIndex = 0;
  revealToken(target);
}

function moveToken(event) {
  if (event.defaultPrevented || event.isComposing || event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
  const { currentTarget, target, key } = event;
  const row = target.closest("li");
  let next;
  if (key === "ArrowDown") next = row.nextElementSibling;
  else if (key === "ArrowUp") next = row.previousElementSibling;
  else if (key === "Home") next = currentTarget.firstElementChild;
  else if (key === "End") next = currentTarget.lastElementChild;
  else if (key === "ArrowLeft" || key === "ArrowRight") next = row;
  else return;
  event.preventDefault();
  if (!next) return;
  const expiry = key === "ArrowLeft" || (key !== "ArrowRight" && target.closest(".ends"));
  const button = expiry && next.querySelector(".ends button");
  (button || next.querySelector(".row-action button")).focus();
}

export function AccessView({ scoped = false }) {
  const store = useStore();
  const { info, me } = store;
  const [onlyDrive, setOnlyDrive] = useState(scoped);
  const now = useNow();
  const tokens = useLoad(() => account.tokens(), [info.id]);
  const drives = useLoad(() => account.drives(), [info.id]);

  const settings = useRef();
  const reading = useRef({}).current;
  const trackScroll = ({ currentTarget: pane }) => {
    const button = document.activeElement;
    if (!pane.contains(button) || !button.matches(".tokens button")) return;
    // A resize can deliver a scroll event before the observer runs. Only count
    // scrolling past the focused action in the layout we last showed.
    if (pane.clientWidth !== reading.width || pane.clientHeight !== reading.height) return;
    const view = pane.getBoundingClientRect();
    const action = button.getBoundingClientRect();
    reading.away = action.bottom <= view.top || action.top >= view.bottom;
  };
  useLayoutEffect(() => {
    const pane = settings.current;
    const observer = new ResizeObserver(() => {
      reading.width = pane.clientWidth;
      reading.height = pane.clientHeight;
      const button = pane.querySelector(".tokens button:focus");
      if (button && !reading.away) revealToken(button);
    });
    observer.observe(pane);
    return () => observer.disconnect();
  }, []);

  // An action can disappear when its token is removed, expires, or no longer has an expiry.
  // Check focus at render time in case the user moved on during the reload.
  const held = document.activeElement;
  const roster = settings.current?.contains(held) && held.closest(".tokens");
  const index = roster ? Array.from(roster.children).indexOf(held.closest("li")) : -1;
  useLayoutEffect(() => {
    for (const list of settings.current.querySelectorAll(".tokens")) {
      if (!list.querySelector('button[tabindex="0"]')) list.querySelector(".row-action button").tabIndex = 0;
    }
    if (!roster || held.isConnected || document.activeElement !== document.body) return;
    const row = roster.isConnected ? roster.children[Math.min(index, roster.children.length - 1)] : null;
    (row?.querySelector(".row-action button") ?? document.getElementById("connect-agent"))?.focus();
  }, [tokens.data, now, onlyDrive]);

  const connect = async () => {
    await connectDialog(store);
    tokens.reload();
  };
  const link = async () => {
    await browserDialog();
    tokens.reload();
  };

  const all = tokens.data ?? [];
  const live = connections(all, now, onlyDrive && info.id);
  const agents = live.filter((token) => token.kind !== "device");
  const devices = live.filter((token) => token.kind === "device");
  useEffect(() => {
    // The server's initial recovery device predates the browser claim.
    // Only a later sign-in shows that the owner set up another way back.
    if (tokens.data && isClaimed(me) && devices.some((d) => Date.parse(d.created) > Date.parse(me.token.created))) clearClaimed();
  }, [tokens.data, devices.length, me?.user?.id, me?.token?.id, me?.token?.created]);
  // Browsers often have the same name. Keep this one in sight.
  devices.sort((a, b) => Number(b.id === me.token.id) - Number(a.id === me.token.id));
  const ended = onlyDrive ? [] : all.filter((token) => expired(token, now));
  const many = [agents, devices, ended].some((list) => list.length > 1);
  const actions = live.some((token) => token.expires);
  const hints = [many && "↑↓ rows", actions && "←→ actions"].filter(Boolean).join(" · ");
  // Safari does not focus clicked buttons. Give dialogs and menus the right opener to return to.
  const focusOpener = (event) => event.target.closest("button")?.focus({ preventScroll: true });
  const rows = (list, label) => html`<ul class="roster tokens" role="list" aria-label=${label} aria-describedby=${hints ? "token-keys" : undefined}
    onFocusIn=${enterToken} onKeyDown=${moveToken} onClickCapture=${focusOpener}>
    ${list.map((token) => html`<${Token} key=${token.id} token=${token} now=${now} drives=${drives.data ?? []} all=${all} current=${token.id === me.token.id} onDone=${tokens.reload} />`)}
  </ul>`;
  const section = (title, list, none, action) => html`<div class="roster-title"><h2>${title}</h2>${action}</div>
    ${list.length ? rows(list, title) : html`<p class="roster-none muted">${none}</p>`}`;

  return html`
    <${Bar} class="sharing-bar"><${Nav}><${Title}>Agents and devices${hints && html`<kbd class="token-keys muted" aria-hidden="true">${hints}</kbd>`}<//><//>
      ${tokens.data && html`<${Button} id="connect-agent" aria-label="Connect an agent" onClick=${connect}><span>Connect<span class="action-tail"> agent</span></span><//>`}
    <//>
    <div class="settings" ref=${settings} onScroll=${trackScroll} onFocusIn=${() => { reading.away = false; }}>
    ${tokens.error && html`<${Notice} tone="error" action=${html`<${Button} onClick=${tokens.reload}>Try again<//>`}>${cause(tokens.error)}<//>`}
    ${!tokens.data ? !tokens.error && html`<${Loading} />` : html`
      ${scoped && html`<div class="connection-scope">
        <span><${Icon} name="drive" />${onlyDrive ? html`<${Name}>${info.name}<//>` : "All drives"}</span>
        <${Button} tone="quiet" onClick=${() => setOnlyDrive(!onlyDrive)}>${onlyDrive ? "Show all" : "This drive only"}<//>
      </div>`}
      ${section("Agents", agents, onlyDrive ? "No agents on this drive." : "No agents connected.")}
      ${agents.some((agent) => agent.grants?.some((grant) => grant.folder)) && html`<p class="muted grant-note">Folder paths may have changed since setup.</p>`}
      ${section("Devices", devices, "No devices.", html`<${Button} onClick=${link}>Sign in another browser<//>`)}
      ${ended.length > 0 && html`<details class="ended"><summary>${ended.length} expired</summary>${rows(ended, "Expired")}</details>`}`}
    ${hints && html`<span class="offscreen" id="token-keys">Use the arrow keys to move between rows (up or down) and actions (left or right).</span>`}
    ${(tokens.data || tokens.error) && html`<${FolderRules} info=${info} />`}
    </div>`;
}

function reach(grants, drives) {
  if (!grants?.length) return "All your drives";
  return grants.map((grant) => {
    const name = drives.find((drive) => drive.id === grant.drive)?.name ?? "A drive you are not in";
    return `${visibleName(grant.folder ? `${name}/${grant.folder}` : name)}${grant.write ? "" : ", read only"}`;
  }).join("; ");
}

/** The tokens that end with this one: those it made, and what those made. The one in use here, `keep`, and what led to it stay. */
export function madeBy(token, all, keep) {
  const leads = (one) => Boolean(one) && (one.id === token.id || leads(all.find((other) => other.id === one.made_by)));
  const spared = new Set();
  for (let one = all.find((other) => other.id === keep); leads(one); one = all.find((other) => other.id === one.made_by)) spared.add(one.id);
  return all.filter((other) => other.made_by === token.id && !spared.has(other.id)).flatMap((other) => [other, ...madeBy(other, all, keep)]);
}

/** Asks before an agent or a browser loses its access, and says what else stops working with it. */
export function askToEnd(id, { title, text, action, current = false }) {
  const looking = new AbortController();
  return ask({
    title, text, more: html`<${AlsoEnds} id=${id} until=${looking.signal} />`, action, danger: true,
    run: () => { looking.abort(); return account.revokeToken(id, current); },
  });
}

function AlsoEnds({ id, until }) {
  const { data, error } = useLoad((signal) => account.endsWith(id, AbortSignal.any([signal, until])), [id]);
  if (error) return "Could not check what else ends with it.";
  if (!data) return "Checking what else ends with it…";
  const parts = [data.invites && plural(data.invites, "open invite"), data.links && plural(data.links, "file link"),
    data.sign_ins && plural(data.sign_ins, "unused sign-in link"), data.holds && `${plural(data.holds, "change")} waiting for your answer`].filter(Boolean);
  return parts.length ? `Also ends: ${parts.join(", ")}.` : "Nothing else stops working.";
}

function Token({ token, all, now, drives, current, onDone }) {
  const store = useStore();
  const label = visibleName(token.label);
  const kind = token.kind === "sandbox" ? "Sandbox" : token.kind === "agent" ? "Agent" : "";
  const gone = expired(token, now);
  const used = current ? "Active now" : token.last_used ? `Used ${midSentence(when(token.last_used, now))}` : "Never used";
  const action = current ? "Sign out" : "Remove";

  const remove = async () => {
    const ends = madeBy(token, all, store.me.token.id);
    const backup = isClaimed(store.me) ? " Sign in another browser or run bonito login first so you don’t lose access." : "";
    const text = gone ? "It has expired and does nothing. This takes it off the list."
      : current ? `This signs you out of ${here}. Agents you connected from it keep working. To get back in you need a new sign-in link.${backup}`
      : `It can no longer read or change files. What it saved stays.${endsLater(store.me)}${ends.length ? ` What was connected from it ends too: ${ends.map((other) => visibleName(other.label)).join(", ")}.` : ""}`;
    const title = current ? `Sign out of ${here}?` : `Remove ${label}?`;
    const sure = gone ? await ask({ title, text, action, danger: true, run: () => account.revokeToken(token.id) })
      : await askToEnd(token.id, { title, text, action, current });
    if (!sure) return;
    if (current) location.assign("/");
    else onDone();
  };

  const extend = (event) => openMenu(event.currentTarget, [[24 * HOUR, "1 day from now"], [7 * 24 * HOUR, "7 days from now"], [30 * 24 * HOUR, "30 days from now"], [0, "Until it is removed"]].map(([seconds, name]) =>
    ({ label: name, onSelect: () => account.extendToken(token.id, seconds).then(() => { toast(seconds ? `${label} now works for ${name.replace(" from now", "")}.` : `${label} works until you remove it.`); onDone(); }, toastError) })));

  return html`<li>
    <span class="who"><${Name}>${token.label}<//>${current && html` <span class="muted">(${here})</span>`}
      ${kind && html` <span class="muted">${kind}</span>`}</span>
    <span class="reach muted">${reach(token.grants, drives)}</span>
    <span class="used muted" title=${token.last_used ? whenExact(token.last_used) : undefined}>${used}</span>
    <span class="ends muted" title=${token.expires ? whenExact(token.expires) : undefined}>${gone ? "Expired" : token.expires
      ? html`<button type="button" class="button quiet" tabindex="-1" aria-haspopup="menu" aria-label=${`${label} expires in ${timeLeft(token.expires)}. Change it`} onClick=${extend}>${timeLeft(token.expires)} left<${Icon} name="down" /></button>` : ""}</span>
    <span class="row-action"><${Button} tone="quiet" tabindex="-1" aria-label=${current ? `Sign out here (${here})` : `Remove ${label}`} onClick=${remove}>${action}<//></span>
  </li>`;
}

function browserDialog() {
  const title = "Sign in another browser";
  return openDialog(({ close }) => {
    const { data, error, reload } = useLoad(() => account.link(), []);
    const heading = data ? linkHeading(data.url, title) : title;
    return html`
      <h2>${heading}</h2>
      ${error && html`<p class="field-error" role="alert">${cause(error)}</p>`}
      ${!data && !error && html`<${Loading} />`}
      ${data && html`
        <p>This single-use link signs the other browser in as you. It expires in ${timeLeft(data.expires)}.</p>
        <${Paste} text=${data.url} label="Sign-in link" focus />
        <${LinkWarnings} link=${data.url} />`}
      <div class="actions">
        ${error && html`<${Button} onClick=${reload}>Try again<//>`}
        <${Button} onClick=${() => close()}>Done<//>
      </div>`;
  }, { label: title });
}

/** Whether the new access has been used, which the server writes down at once the first time. */
function Arrival({ id, name }) {
  const [here, setHere] = useState(false);
  useEffect(() => {
    if (here) return;
    const timer = setInterval(() => account.tokens().then((all) => setHere(Boolean(all.find((token) => token.id === id)?.last_used)), () => {}), 2000);
    return () => clearInterval(timer);
  }, [id, here]);
  return html`<span class=${here ? "arrival" : "arrival muted"} role="status">${here ? html`<${Icon} name="check" /> ${name} is connected.` : `${name} has not connected yet.`}</span>`;
}

export function connectDialog(store, initialClient = clients[0].id) {
  const { info } = store;
  return openDialog(({ close }) => {
    const { data: mcpURL } = useLoad(mcpSignInURL, []);
    const [byURL, setByURL] = useState(false);
    const urlButton = useRef();
    const [client, setClient] = useState(initialClient);
    const [narrow, setNarrow] = useState(Boolean(info.prefix));
    const [choice, setChoice] = useState({ path: info.prefix ?? "" });
    const [write, setWrite] = useState(info.write);
    const [ttl, setTTL] = useState(24 * HOUR);
    const [made, setMade] = useState(null);
    const [installed, setInstalled] = useState(false);
    const [autoDraft, setAutoDraft] = useState(false);
    const [error, setError] = useState("");
    const [busy, setBusy] = useState(false);
    const heading = useRef();
    const sandbox = client === "sandbox";
    const folder = choice.path;
    const needsChoice = narrow && (!folder || choice.stale);
    const message = narrow && choice.stale ? "This folder changed. Choose it again." : error;

    useEffect(() => { if (made || byURL) heading.current.closest("dialog").scrollTop = 0; }, [made, byURL]);

    const choose = async () => {
      const start = choice.stale ? info.prefix ?? "" : folder;
      const picked = await pickFolder(store, { title: "Choose a folder", action: "Use this folder", start });
      if (!picked || (!picked.path && info.prefix)) return;
      setChoice(picked);
      setNarrow(Boolean(picked.path));
      setError("");
    };
    const create = async (event) => {
      event.preventDefault();
      if (busy || needsChoice) return;
      setBusy(true);
      setError("");
      try {
        const name = sandbox ? "Sandbox or script" : clients.find(({ id }) => id === client).name;
        const { secret, info: token } = await account.createToken({
          label: client === "other" ? "Agent" : name,
          kind: sandbox ? "sandbox" : "agent",
          grants: [{ drive: info.id, folder: narrow ? folder : "", folder_id: narrow ? choice.id : undefined, write }],
          ttlSeconds: sandbox ? ttl : undefined,
        });
        const access = { origin: location.origin, token: secret, drive: info.id };
        const direct = setup(client, access);
        const bonito = viaBonito(client, access);
        setInstalled(Boolean(bonito && reachWarning(client, access.origin)));
        setMade({ direct, bonito, id: token.id, name: client === "other" ? "The agent" : sandbox ? "The script" : name });
      } catch (failure) {
        if (narrow && choice.id && (failure.code === "stale" || failure.code === "not_found")) {
          setChoice({ ...choice, stale: true });
        } else setError(failure.message);
        setBusy(false);
      }
    };

    if (byURL) {
      const back = () => {
        setByURL(false);
        queueMicrotask(() => urlButton.current?.focus());
      };
      return html`
        <h2 ref=${heading}>Connect with an MCP URL</h2>
        <p>In an MCP client approved by this server, add this URL and choose OAuth. Leave the API key blank.</p>
        <${Paste} text=${mcpURL} label="MCP URL" focus />
        <p>Choose a drive or folder in your browser and approve access for 24 hours. Revoke it anytime in <strong>Agents and devices</strong>.</p>
        <div class="actions">
          <${Button} onClick=${back}>Use a token instead<//>
          <${Button} tone="primary" onClick=${() => close(true)}>Done<//>
        </div>`;
    }
    if (made) {
      const shown = installed ? made.bonito : made.direct;
      const drafting = installed && autoDraft;
      const sample = narrow ? `${folder}/launch-test.md` : "launch-test.md";
      // A reconnect keeps the previous preference unless the command sets it.
      const setupText = installed ? shown.text + (drafting ? " --auto-draft" : " --auto-draft=false") : shown.text;
      const warning = installed ? "" : reachWarning(client, location.origin);
      const where = shown.path ? `Put this in ${shown.path}` : shown.kind === "terminal" ? "Paste this into Terminal" : "Add this to your agent's MCP settings";
      return html`
        <h2 ref=${heading}>${sandbox ? "Set these where the script runs" : where}</h2>
        <p>Copy this now. The secret appears only once.${shown.path?.endsWith(".json") ? " Already have servers? Add only the bonito entry." : ""}</p>
        ${installed && write && !info.draft && html`
          <label><input type="checkbox" checked=${autoDraft} onChange=${(event) => setAutoDraft(event.target.checked)} /> Start each MCP process in a new draft</label>
          ${drafting && html`<p>Restart the MCP process for each task. This routes Bonito tools to the draft. The token still has access to the original drive.</p>`}`}
        ${!installed && autoDraft && html`<p class="caution">Direct setup writes to the drive. Use the bonito command for automatic drafts.</p>`}
        <${Paste} key=${installed} text=${setupText} label=${shown.kind === "terminal" ? "Command" : "Settings"} focus />
        ${warning && html`<p class="caution">${warning}</p>`}
        <p>${shown.note.split("`").map((part, i) => (i % 2 ? html`<code>${part}</code>` : part))}</p>
        ${made.bonito && html`<p><button type="button" class="link" onClick=${() => setInstalled(!installed)}>${installed ? "Use direct setup" : "Use the bonito command"}</button></p>`}
        ${write && html`<details>
          <summary>Try a first edit</summary>
          ${sandbox ? html`
            <p>After setting the variables above, write a file from the sandbox. The command leaves an existing file alone.</p>
            <${Paste} text=${`printf '%s\\n' 'Launch on Friday' 'Check links' 'Publish notes' 'Notify users' | bonito put - ${shellQuote(sample)}`} label="First write" />
          ` : html`
            <p>In a fresh agent session, try this prompt.</p>
            <${Paste} text=${`Use Bonito’s MCP tools to create ${JSON.stringify(sample)} with a proposed launch date and three tasks. If the file exists, leave it alone.`} label="First prompt" />
          `}
          ${drafting ? html`<p>Open Review inbox to inspect the draft. Accept the file or discard the draft.</p>`
            : html`<p>Open Activity to review the change. Choose Undo and check the preview before confirming.</p>`}
          <p>Once the file is on the drive, ask another agent with access to the same folder to continue.</p>
          <${Paste} text=${`Use Bonito’s MCP tools to read ${JSON.stringify(sample)} and turn the launch date and tasks into a checklist in a new file called plan.md in the same folder. Leave existing files alone.`} label="Handoff prompt" />
        </details>`}
        <div class="actions"><${Arrival} id=${made.id} name=${made.name} /><${Button} onClick=${() => close(true)}>Done<//></div>`;
    }
    return html`<form class="connect-agent" onSubmit=${create}>
      <h2>Connect an agent</h2>
      <p class="agent-drive" id="agent-drive"><${Icon} name="drive" /><${Name}>${info.name}<//></p>
      <label class="agent-option">Agent
        <${Select} value=${client} disabled=${busy} onChange=${(event) => setClient(event.target.value)}>
          ${clients.map(({ id, name }) => html`<option key=${id} value=${id}>${name}</option>`)}
        <//>
      </label>
      ${!info.prefix && html`<label class="agent-option">Access to
        <${Select} aria-describedby="agent-drive" value=${narrow ? "folder" : "drive"} disabled=${busy} onChange=${(event) => {
          const limit = event.target.value === "folder";
          setNarrow(limit);
          if (limit && !folder) choose();
        }}>
          <option value="drive">Entire drive</option>
          <option value="folder">One folder</option>
        <//>
      </label>`}
      ${narrow && html`<div class="agent-folder">
        <span>${folder ? html`Only <${Name}>${folder}<//>` : "No folder selected"}</span>
        <${Button} disabled=${busy} onClick=${choose}>${folder ? "Change folder" : "Choose folder"}<//>
      </div>`}
      <label class="agent-option">Permission
        <${Select} value=${write ? "write" : "read"} disabled=${busy || !info.write}
          onChange=${(event) => setWrite(info.write && event.target.value === "write")}>
          <option value="read">Read only</option>
          <option value="write" disabled=${!info.write}>Can edit</option>
        <//>
      </label>
      ${!info.write && html`<p class="muted">You can only read this drive.</p>`}
      ${sandbox && html`<label class="agent-option">Works for
        <${Select} value=${ttl} disabled=${busy} onChange=${(event) => setTTL(Number(event.target.value))}>
          ${LIFETIMES.map(([seconds, label]) => html`<option value=${seconds}>${label}</option>`)}
        <//>
      </label>`}
      ${message && html`<p class="field-error" role="alert">${message}</p>`}
      <div class="actions">
        ${mcpURL && !sandbox && !info.draft && html`<button type="button" class="link aside" ref=${urlButton}
          disabled=${busy} onClick=${() => setByURL(true)}>Use MCP URL</button>`}
        <${Button} onClick=${() => close()}>Cancel<//>
        <${Button} type="submit" tone="primary" busy=${busy} disabled=${needsChoice}>Continue<//>
      </div>
    </form>`;
  }, { label: "Connect an agent", wide: true });
}
