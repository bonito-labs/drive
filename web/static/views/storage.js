import { html, useEffect, useRef, useState } from "../lib/html.js";
import { account } from "../lib/api.js";
import { bucketAddress, describeBucket } from "../lib/bucket.js";
import { plural, size } from "../lib/format.js";
import { Modes } from "../lib/page.js";
import { Button, Icon, Loading, Name, Notice, Select, cause, toast, toastError, useLoad } from "../lib/ui.js";
import { Paste } from "./people.js";

const services = {
  supabase: {
    name: "Supabase", keys: "https://supabase.com/dashboard/project/_/storage/s3", where: "Get the keys in Supabase",
    place: ["Project", "ID or URL"], bucket: "A private bucket", region: "us-east-1",
  },
  aws: {
    name: "AWS", keys: "https://docs.aws.amazon.com/IAM/latest/UserGuide/id_credentials_access-keys.html", where: "How to make AWS keys",
    bucket: "my-bucket", region: "eu-west-1",
  },
  other: {
    name: "Other", place: ["Endpoint", "https://…"], bucket: "my-bucket", region: "Optional",
  },
};

function Field({ name, label, error, ...input }) {
  return html`<div>
    <label class="field"><span>${label}</span>
      <input name=${name} autocomplete="off" autocapitalize="off" spellcheck=${false} aria-invalid=${Boolean(error)}
        aria-describedby=${error ? `${name}-error` : undefined} ...${input} />
    </label>
    ${error && html`<p id=${`${name}-error`} role="alert" class="field-error">${error}</p>`}
  </div>`;
}

/** @param {{address?: string}} props with an address, only the keys of that bucket are asked for */
function LinkForm({ address, onLinked, onCancel }) {
  const [service, setService] = useState("supabase");
  const [typed, setTyped] = useState({ place: "", bucket: "", region: "", id: "", secret: "" });
  const [wrong, setWrong] = useState({});
  const [busy, setBusy] = useState(false);
  const form = useRef();
  const about = services[service];
  const field = (name, label, placeholder, rest) => html`<${Field} name=${name} label=${label} placeholder=${placeholder} error=${wrong.field === name && wrong.error}
    value=${typed[name]} readOnly=${busy} onInput=${(event) => { setTyped({ ...typed, [name]: event.target.value }); setWrong({}); }} ...${rest} />`;
  const refuse = (field, error) => {
    setWrong({ field, error });
    form.current.elements[field]?.focus();
  };
  const save = async (event) => {
    event.preventDefault();
    if (busy) return;
    const to = address ? { address } : bucketAddress(service, typed);
    if (to.error) return refuse(to.field, to.error);
    if (!typed.id.trim()) return refuse("id", "Enter the access key ID.");
    if (!typed.secret.trim()) return refuse("secret", "Enter the secret access key.");
    setBusy(true);
    setWrong({});
    try {
      onLinked(await account.linkStorage(to.address, { id: typed.id.trim(), secret: typed.secret.trim() }));
    } catch (error) {
      setWrong({ error: cause(error) });
      setBusy(false);
    }
  };
  return html`<form class="storage-form" ref=${form} onSubmit=${save} noValidate>
    ${!address && html`
      <div class="storage-service">
        <${Modes} label="Service" modes=${Object.entries(services).map(([key, { name }]) => [key, name])} value=${service}
          onChange=${(next) => { if (!busy) { setService(next); setWrong({}); } }} />
        ${about.keys && html`<a class="link" href=${about.keys} target="_blank" rel="noopener noreferrer">${about.where}<${Icon} name="open" /></a>`}
      </div>
      ${about.place && field("place", ...about.place)}
      <div class="storage-pair">${field("bucket", "Bucket", about.bucket)}${field("region", "Region", about.region)}</div>`}
    <div class="storage-pair">${field("id", "Access key ID")}${field("secret", "Secret access key", "", { type: "password", autocomplete: "new-password" })}</div>
    <p class="muted">The keys stay on this server.${!address && " Files that are here now move to the bucket while you work."}</p>
    ${wrong.error && !wrong.field && html`<${Notice} tone="error">${wrong.error}<//>`}
    <div class="actions">
      ${onCancel && html`<${Button} disabled=${busy} onClick=${onCancel}>Cancel<//>`}
      <${Button} type="submit" tone="primary" busy=${busy}>${address ? "Save keys" : "Link"}<//>
    </div>
  </form>`;
}

const states = { offline: "Offline", key: "Key refused", newer: "Update Bonito here", storage: "Not working" };
const GB = 1e9;

/** Drives that several computers share. There is no bucket of this computer alone then. */
function SharedStorage({ shared, onChange }) {
  const [busy, setBusy] = useState(false);
  const { name, problem, message, upgrade, space } = shared;
  const limits = [...new Set([5, 10, 25, 50, 100].map((n) => n * GB).concat(space.most))].sort((a, b) => a - b);
  const limit = async (event) => {
    const select = event.target;
    setBusy(true);
    try {
      onChange(await account.limitStorage(Number(select.value)));
      toast("Limit saved.");
    } catch (error) {
      select.value = space.most;
      toastError(error);
    } finally {
      setBusy(false);
    }
  };
  return html`
    <p class="muted">These drives are shared between your computers, and none of them has to stay on.</p>
    <dl class="account-facts settings-group">
      <dt>Kept in</dt><dd><${Name}>${name}<//></dd>
      <dt>Status</dt><dd role="status">${states[problem] ?? (problem ? states.storage : upgrade ? "Finishing an update" : "Up to date")}</dd>
      <dt>Large files here</dt><dd>${size(space.kept)}</dd>
      ${space.earlier > 0 && html`<dt>Old copies here</dt><dd>${size(space.earlier)}</dd>`}
    </dl>
    ${message && html`<${Notice} tone="error">${message}<//>`}
    <div class="settings-group preference-fields">
      <label class="drive-option"><span>Keep large files here up to
        <span class="muted">The ones used longest ago go first. All of them stay in the shared storage.${space.earlier > 0 && " A new limit also removes the old copies that are there too, and opening those files then needs the internet."}</span></span>
        <${Select} aria-label="Keep large files here up to" value=${space.most} disabled=${busy} onChange=${limit}>
          ${limits.map((bytes) => html`<option value=${bytes}>${size(bytes)}</option>`)}
        <//>
      </label>
    </div>`;
}

export function StorageSettings() {
  const { data, error, reload, setData } = useLoad(() => account.storage(), []);
  const [changing, setChanging] = useState(false);
  const version = useRef(0);
  const moving = Boolean(data?.moving || data?.blocks);
  const shared = Boolean(data?.shared);
  const wait = moving ? 1500 : shared || data?.problem ? 5000 : 0;
  useEffect(() => {
    if (!wait) return;
    let timer;
    const poll = () => {
      const turn = version.current;
      account.storage().then((now) => {
        if (turn === version.current) setData(now);
      }, () => {});
    };
    const stop = () => {
      version.current++;
      clearInterval(timer);
    };
    const start = (immediate) => {
      if (shared && document.visibilityState !== "visible") return;
      if (immediate) poll();
      timer = setInterval(poll, wait);
    };
    const changed = () => { stop(); start(true); };
    start(false);
    if (shared) document.addEventListener("visibilitychange", changed);
    return () => {
      stop();
      if (shared) document.removeEventListener("visibilitychange", changed);
    };
  }, [wait, shared]);
  if (error) return html`<${Notice} tone="error" action=${html`<${Button} onClick=${reload}>Try again<//>`}>${cause(error)}<//>`;
  if (!data) return html`<${Loading} label="Checking storage" />`;
  if (data.shared) {
    const saved = (now) => { version.current++; setData(now); };
    return html`<${SharedStorage} shared=${data.shared} onChange=${saved} />`;
  }
  if (!data.bucket) {
    return html`
      <p class="muted">Link a bucket and the large files of this computer’s drives go there. Your other computers still need this one on.</p>
      <${LinkForm} onLinked=${(now) => { setData(now); toast("Storage linked."); }} />
      <section class="storage-several" aria-labelledby="storage-several">
        <h2 id="storage-several">On all your computers, with none that stays on</h2>
        <p class="muted">To have that, link nothing here. Run this in a terminal on the computer that keeps these drives. It puts everything in a Supabase project of yours, then tells you what to run on the others.</p>
        <${Paste} label="Command" text="bonito cloud connect" />
      </section>`;
  }
  const { name, region, service } = describeBucket(data.bucket);
  return html`
    <dl class="account-facts settings-group">
      <dt>Service</dt><dd><${Name}>${service}<//></dd>
      <dt>Bucket</dt><dd><${Name}>${name}<//></dd>
      ${region && html`<dt>Region</dt><dd><${Name}>${region}<//></dd>`}
      <dt>Files</dt><dd role="status">${data.blocks ? `Moving, ${size(data.bytes)} left` : moving ? "Checking for files to move…" : data.damaged ? `${plural(data.damaged, "damaged part")} of files stayed on this server` : "All large files are in the bucket"}</dd>
    </dl>
    ${data.problem && html`<${Notice} tone="error">${data.problem}<//>`}
    ${data.damaged > 0 && html`<p class="muted">Run bonito admin verify on this server to see which files are damaged.</p>`}
    ${changing ? html`<${LinkForm} address=${data.bucket} onCancel=${() => setChanging(false)}
        onLinked=${(now) => { setData(now); setChanging(false); toast("Keys saved."); }} />`
      : data.fixed ? html`<p class="muted">The command that starts this server sets the bucket and its keys.</p>`
      : html`<div class="actions"><${Button} onClick=${() => setChanging(true)}>Change keys<//></div>`}`;
}
