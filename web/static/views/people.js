import { html, useEffect, useRef, useState } from "../lib/html.js";
import { account, request, serverNow, serverReach } from "../lib/api.js";
import { plural, shareReferences, visibleName, whenExact } from "../lib/format.js";
import { checkName } from "../lib/ops.js";
import { Bar, Nav, Title } from "../lib/page.js";
import { useNow, useStore } from "../lib/store.js";
import { onPrivateNetwork, onThisComputer, shellQuote } from "../lib/clients.js";
import { Avatar, Button, CopyButton, Icon, IconButton, Loading, Name, Notice, Select, ask, cause, openDialog, openMenu, toast, toastError, useLoad } from "../lib/ui.js";

const ROLES = [
  ["editor", "Editor", "Can change files"],
  ["viewer", "Viewer", "Can read files"],
  ["owner", "Owner", "Can manage the drive"],
];
export const roleName = (role) => ROLES.find(([id]) => id === role)?.[1] ?? role;
const DAY = 86_400;

/** What to add about access that ends, when other computers share the drives and hear of it later. */
export const endsLater = (me) => me.server?.shared
  ? " Your other computers that are online follow within about a minute, and others once they are online again." : "";

/** @param {string} expires @returns {string} how long is left, like "6 days" */
export function timeLeft(expires) {
  const minutes = Math.max(1, Math.round((Date.parse(expires) - serverNow()) / 60_000));
  if (minutes < 60) return plural(minutes, "minute");
  if (minutes < 23.5 * 60) return plural(Math.round(minutes / 60), "hour");
  return plural(Math.round(minutes / (24 * 60)), "day");
}

/** Something to paste elsewhere, with the button that copies it. */
export function Paste({ text, label, focus = false }) {
  const box = useRef();
  useEffect(() => { if (focus) box.current.querySelector("button").focus(); }, []);
  return html`<div class="paste" ref=${box}>
    <pre tabindex="0" role="group" aria-label=${label}>${text}</pre>
    <${CopyButton} key=${text} text=${text} aria-label=${`Copy the ${label.toLowerCase()}`} />
  </div>`;
}

/** @param {string} link @param {string} fallback @returns {string} */
export function linkHeading(link, fallback) {
  if (onThisComputer(link)) return "Link for this computer only";
  if (onPrivateNetwork(link)) return "Private network link";
  return fallback;
}

/** What to know about a link before sending it to another computer. */
export function LinkWarnings({ link }) {
  if (onThisComputer(link)) {
    return html`<p class="caution invite-caution">This link only works on this computer. To use another computer, enable network access and make a new link.</p>`;
  }
  const privateNet = onPrivateNetwork(link);
  const ownCertificate = new URL(link).hash.includes(".");
  if (!privateNet && !ownCertificate) return null;
  return html`
    ${privateNet && html`<p class="caution invite-caution">Join the server’s network or connect to its VPN before opening this link.</p>`}
    ${ownCertificate && html`<p class="muted">The browser there will warn that it does not know this server's certificate; <code>bonito join</code> does not.</p>`}
  `;
}

// On People, count readable files once each. Drive settings can list links
// without fetching each file. A link to a trashed file can still be revoked.
export function FileLinks({ info, api, countFiles = false }) {
  const now = useNow();
  const [expanded, setExpanded] = useState(false);
  const checkFiles = countFiles || expanded;
  const list = useLoad(async () => (await api.links()).filter((link) => link.drive === info.id), [info, api]);
  const checked = useLoad(async (signal) => {
    if (!list.data || !checkFiles) return;
    const open = new Set();
    await Promise.all([...new Set(list.data.map((link) => link.entry))].map(async (id) => {
      try {
        if (!(await api.statID(id, signal)).deleted) open.add(id);
      } catch (error) {
        if (error.code !== "not_found") throw error;
      }
    }));
    return { links: list.data, open };
  }, [api, list.data, checkFiles]);
  const toggle = useRef();
  const links = list.data?.filter((link) => Date.parse(link.expires) > now);
  const open = checked.data?.links === list.data && checked.data?.open;
  const count = () => {
    if (list.error || (countFiles && checked.error)) return "Unavailable";
    if (!links) return "…";
    if (!links.length) return "None";
    if (!countFiles) return plural(links.length, "link");
    if (!open) return "…";
    const files = new Set(links.filter((link) => open.has(link.entry)).map((link) => link.entry));
    return files.size ? plural(files.size, "file") : "No active links";
  };
  const reference = shareReferences(links);
  const stop = async (link) => {
    const stopped = await ask({
      title: "Stop this link?",
      text: html`Link <code>${reference(link.id)}</code>${link.path && html` to <${Name}>${link.path}<//>`} will stop working. Other links and members keep access.`,
      action: "Stop link", danger: true,
      run: async () => {
        try { await api.revokeLink(link.id); }
        catch (error) { if (error.status !== 404) throw error; }
      },
    });
    if (stopped) {
      toggle.current?.focus();
      list.reload();
    }
  };
  return html`<div class="link-list">
    <button class="drive-option" type="button" ref=${toggle} aria-expanded=${expanded} onClick=${() => setExpanded(!expanded)}>
      <${Icon} name="link" /><span>${info.prefix ? "Links you manage" : "File links"}</span>
      <span class="muted">${count()}</span>
      <${Icon} name=${expanded ? "up" : "down"} />
    </button>
    ${expanded && html`<div class="drive-links">
      ${checked.error && html`<${Notice} tone="error" action=${html`<${Button} onClick=${checked.reload}>Try again<//>`}>Couldn’t check file availability.<//>`}
      ${list.error ? html`<${Notice} tone="error" action=${html`<${Button} onClick=${list.reload}>Try again<//>`}>Couldn’t load file links.<//>`
        : links && (links.length ? html`<p class="muted">Anyone with the link can read the file. Links pause in Trash.</p>
          <ul>${links.map((link) => html`<li key=${link.id}>
            <div><${Name}>${link.path || "File unavailable"}<//>
              ${link.path && open && !open.has(link.entry) && html` <span class="muted">· Unavailable</span>`}
              <p class="muted"><${Name}>${link.by?.name || "Unknown creator"}<//> · <time datetime=${link.expires} title=${whenExact(link.expires)}>${timeLeft(link.expires)} left</time> · <code>${reference(link.id)}</code></p>
            </div>
            <${Button} tone="quiet" aria-label=${`Stop link ${reference(link.id)}`} onClick=${() => stop(link)}>Stop link<//>
          </li>`)}</ul>`
          : html`<p class="muted">No file links. Use Share on a file to create one.</p>`)}
    </div>`}
  </div>`;
}

export function PeopleView({ onDrives, onGone }) {
  const store = useStore();
  const { info, me } = store;
  // The drive list refreshes on focus and while visible. Its write flag cannot distinguish owners from editors.
  const members = useLoad(() => account.members(info.id), [info]);
  const mine = members.data?.find((member) => member.user.id === me.user.id);
  const owner = mine?.role === "owner";
  const invites = useLoad(async () => (owner ? account.invites(info.id) : []), [info.id, mine]);

  const head = (actions) => html`<${Bar} class="sharing-bar"><${Nav}><${Title}>People<//><//>${actions}<//>`;
  if (members.error) {
    return html`${head()}<${Notice} tone="error" action=${html`<${Button} onClick=${members.reload}>Try again<//>`}>${cause(members.error)}<//>`;
  }
  if (!members.data) return html`${head()}<${Loading} />`;

  const onlyOwner = owner && !members.data.some((member) => member !== mine && member.role === "owner");
  const changed = (user, role) => {
    // A second choice must compare against the acknowledged role even while the roster is loading.
    members.setData(role ? members.data.map((m) => m.user.id === user.id ? { ...m, role } : m)
      : members.data.filter((m) => m.user.id !== user.id));
    if (user.id === me.user.id) onDrives();
    else members.reload();
  };

  const reference = shareReferences(invites.data);
  const invite = async () => {
    await inviteDialog(info, reference);
    invites.reload();
  };

  const driveActions = (event) => openMenu(event.currentTarget, [
    { label: "Rename drive…", onSelect: () => renameDrive(info, onDrives) },
    null,
    { label: "Delete drive…", danger: true, onSelect: () => deleteDrive(info, onGone) },
  ], { label: "Drive actions" });

  return html`${head(owner && html`
    <${Button} aria-label="Invite someone" onClick=${invite}><span>Invite</span><//>
    <${IconButton} name="more" label="Drive actions" aria-haspopup="menu" onClick=${driveActions} />`)}
    <div class="settings people">
    <h2 class="drive-access"><${Icon} name="drive" /><${Name}>${info.name}<//>
      <span class="muted">${members.data.length === 1 && mine ? "Only you" : plural(members.data.length, "member")}</span>
    </h2>
    <ul class="roster" aria-label="People in this drive">
      ${members.data.map((member) => html`<${Member} key=${member.user.id} member=${member} owner=${owner} info=${info} me=${me}
        onlyOwner=${onlyOwner && member === mine} onChange=${changed} onGone=${onGone} reload=${members.reload} />`)}
    </ul>
    ${onlyOwner && members.data.length > 1 && html`<p class="grant-note muted">Make someone else an owner before you leave or change your role.</p>`}
    ${owner && html`
      ${invites.error && html`<${Notice} tone="error" action=${html`<${Button} onClick=${invites.reload}>Try again<//>`}>${cause(invites.error)}<//>`}
      ${invites.data?.length > 0 && html`<h3 class="roster-title">Open invites</h3>
        <ul class="roster" aria-label="Open invites">
          ${invites.data.map((item) => html`<${OpenInvite} key=${item.id} invite=${item} reference=${reference(item.id)} drive=${info.id} onDone=${invites.reload} />`)}
        </ul>`}
    `}
    <div class="settings-group"><${FileLinks} info=${info} api=${store.api} countFiles /></div>
    </div>`;
}

function Member({ member, owner, onlyOwner, info, me, onChange, onGone, reload }) {
  const { user, role } = member;
  const self = user.id === me.user.id;
  const name = visibleName(user.name);
  // Another owner may have stepped down while the confirmation was open.
  const refreshOnError = (error) => {
    reload();
    throw error;
  };

  const setRole = async (next) => {
    if (next === role) return;
    const promote = next === "owner";
    if (promote || self) {
      const sure = await ask({
        title: promote ? `Make ${name} an owner of ${visibleName(info.name)}?` : `Stop being an owner of ${visibleName(info.name)}?`,
        text: promote ? "They can edit files, invite and remove people, and delete this drive."
          : `${next === "editor" ? "You can still edit files." : "You’ll have read-only access to files."} You can no longer manage people or delete this drive. Your open invites stop working.`,
        action: promote ? "Make owner" : `Become ${next === "editor" ? "an editor" : "a viewer"}`,
        danger: true,
        run: () => account.setMember(info.id, user.id, next).catch(refreshOnError),
      });
      if (!sure) return;
    } else {
      try {
        await account.setMember(info.id, user.id, next);
      } catch (error) {
        return toastError(error);
      }
    }
    if (!self) toast(`${name} is now ${next === "viewer" ? "a viewer" : `an ${next}`}.`);
    onChange(user, next);
  };
  const roleMenu = (event) => openMenu(event.currentTarget, ROLES.map(([id, label, means]) =>
    ({ label: `${label}: ${means.toLowerCase()}`, checked: id === role, onSelect: () => setRole(id) })), { label: `Role of ${name}` });

  const remove = async () => {
    const links = role === "owner" ? "file links and invites" : "file links";
    const sure = await ask({
      title: self ? `Leave ${visibleName(info.name)}?` : `Remove ${name} from ${visibleName(info.name)}?`,
      text: html`${self ? "You and your agents" : "They and their agents"} lose access to this drive. ${self ? "Your" : "Their"} ${links} stop working.${endsLater(me)}`,
      more: html`Files and drafts stay here. Downloaded copies and other people’s links are unaffected.${self ? " Ask an owner to invite you back." : ""}`,
      action: self ? "Leave drive" : "Remove", danger: true,
      run: () => account.removeMember(info.id, user.id).catch(refreshOnError),
    });
    if (!sure) return;
    if (!self) {
      toast(`Removed ${name} from ${visibleName(info.name)}.`);
      return onChange(user);
    }
    await onGone();
  };

  return html`<li>
    <span class="who"><${Avatar} name=${user.name} /><span><${Name}>${user.name}<//>${self && html` <span class="muted">(you)</span>`}</span></span>
    ${owner && !onlyOwner ? html`<button type="button" class="button quiet role" aria-haspopup="menu" aria-label=${`Role of ${name}: ${roleName(role)}. Change it`}
        onClick=${roleMenu}>${roleName(role)}<${Icon} name="down" /></button>`
      : html`<span class="role muted">${roleName(role)}</span>`}
    <span class="row-action">${!onlyOwner && (self || owner) && html`<${Button} tone="quiet" aria-label=${self ? "Leave this drive" : `Remove ${name}`} onClick=${remove}>${self ? "Leave" : "Remove"}<//>`}</span>
  </li>`;
}

function OpenInvite({ invite, reference, drive, onDone }) {
  const [busy, setBusy] = useState(false);
  const left = timeLeft(invite.expires);
  const cancel = async () => {
    setBusy(true);
    try {
      await account.revokeInvite(drive, invite.id);
      toast(`Invite cancelled. The link for ${reference} no longer works.`);
    } catch (error) {
      toastError(error);
      setBusy(false);
    }
    onDone();
  };
  return html`<li>
    <span class="who">${roleName(invite.role)} invite <code>${reference}</code></span>
    <span class="role muted" title=${whenExact(invite.expires)}>${left} left</span>
    <span class="row-action"><${Button} tone="quiet" busy=${busy} aria-label=${`Cancel the ${invite.role} invite ${reference} with ${left} left`} onClick=${cancel}>Cancel<//></span>
  </li>`;
}

export function renameDrive(info, onDrives) {
  return ask({
    title: "Rename drive", input: { label: "Name", value: info.name, check: checkName }, action: "Rename",
    run: async (name) => {
      if (name === info.name) return;
      await account.renameDrive(info.id, name);
      await onDrives();
    },
  });
}

async function deleteDrive(info, onGone) {
  const name = visibleName(info.name);
  const gone = await ask({
    title: `Delete ${name}?`,
    text: "Everyone in it loses all its files and their history. You cannot undo this.",
    input: { label: `Type ${name} to delete it`, value: "", check: (typed) => (typed === info.name.trim() ? null : "That is not the drive's name.") },
    action: "Delete drive", danger: true,
    run: () => account.deleteDrive(info.id),
  });
  if (gone) await onGone();
}

function inviteDialog(info, reference) {
  const title = `Invite someone to ${visibleName(info.name)}`;
  return openDialog(({ close }) => {
    const [role, setRole] = useState("editor");
    const [days, setDays] = useState(7);
    const [made, setMade] = useState(null);
    const [error, setError] = useState("");
    const [busy, setBusy] = useState("");
    const share = useLoad(serverReach, []);
    const relayOff = share.data === "relay-off";
    const reconnecting = share.data === "relay-pending";
    const [shared, setShared] = useState(false);

    const attempt = async (what, run) => {
      if (busy) return;
      setBusy(what);
      setError("");
      try {
        await run();
      } catch (failure) {
        setError(failure.message);
      }
      setBusy("");
    };
    const make = (event) => {
      event.preventDefault();
      if (reconnecting) return;
      attempt("make", async () => setMade(await account.createInvite(info.id, role, days * DAY)));
    };
    const turnOn = async (event) => {
      // WebKit can leave the previous field focused after a pointer click.
      // Give the confirmation dialog a reliable place to return on Cancel.
      event.currentTarget.focus({ preventScroll: true });
      const allow = await ask(relayOff ? {
        title: "Reconnect the relay?",
        text: "People with access to this drive will be able to reach it through the relay for this run.",
        action: "Reconnect relay",
      } : {
        title: "Allow network access?",
        text: "Other devices on your network or VPN will be able to reach this server.",
        action: "Allow network access",
      });
      if (!allow) return;
      attempt("share", async () => {
        const state = await request("POST", "/v1/server", { body: { share: true } });
        if (state?.relay) share.reload();
        else setShared(true);
      });
    };

    if (made) {
      return html`
        <h2>${linkHeading(made.url, "Send this link")}</h2>
        <p>One person can join as ${role === "viewer" ? "a viewer" : `an ${role}`} within ${plural(days, "day")}. Copy the link now. It won’t appear again.</p>
        <${Paste} text=${made.url} label="Invite link" focus />
        <${LinkWarnings} link=${made.url} />
        <p>Listed as <code>${reference(made.id)}</code> in Open invites.</p>
        <details class="invite-terminal">
          <summary>Join from a terminal</summary>
          <${Paste} text=${`bonito join ${shellQuote(made.url)}`} label="Terminal command" />
        </details>
        <div class="actions"><${Button} onClick=${() => close()}>Done<//></div>`;
    }
    return html`<form onSubmit=${make}>
      <h2>${title}</h2>
      <label class="field"><span>Role</span>
        <${Select} value=${role} disabled=${Boolean(busy)} onChange=${(event) => setRole(event.target.value)}>
          ${ROLES.map(([id, label, means]) => html`<option value=${id}>${label} · ${id === "owner" ? "Full access" : means}</option>`)}
        <//></label>
      ${role === "owner" && html`<p role="status">Owners can change files, manage people and delete this drive.</p>`}
      <label class="field"><span>Link expires in</span>
        <${Select} value=${days} disabled=${Boolean(busy)} onChange=${(event) => setDays(Number(event.target.value))}>
          ${[1, 7, 30].map((n) => html`<option value=${n}>${plural(n, "day")}</option>`)}
        <//></label>
      <div class="invite-reach" role=${share.error ? "alert" : "status"}>
        ${share.loading ? "Checking network access…"
          : share.error ? html`<span title=${share.error.message}>Couldn’t check network access.</span>`
          : reconnecting ? html`<span>Bonito is reconnecting to the relay. You can keep working locally.</span>
            <button type="button" class="link" onClick=${() => share.reload()}>Check again</button>`
          : relayOff ? html`<span>Relay off. New links only work on this computer.</span>
            <button type="button" class="link" aria-haspopup="dialog" disabled=${Boolean(busy)} onClick=${turnOn}>Reconnect relay…</button>`
          : shared ? "Other devices on your network can now reach this server."
          : share.data === "local" ? html`<span>Only this computer can open it.</span>
            <button type="button" class="link" aria-haspopup="dialog" disabled=${Boolean(busy)}
              aria-busy=${busy === "share"} onClick=${turnOn}>Let others in…</button>`
          : share.data === "private" ? "Use the server’s network or VPN."
          : "One person can use this link."}
      </div>
      ${error && html`<p class="field-error" role="alert">${error}</p>`}
      <div class="actions">
        <${Button} onClick=${() => close()}>Cancel<//>
        <${Button} type="submit" tone="primary" disabled=${Boolean(busy) || reconnecting} busy=${busy === "make"}>Make link<//>
      </div>
    </form>`;
  }, { label: title });
}
