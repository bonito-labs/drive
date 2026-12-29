import { html, useLayoutEffect, useRef, useState } from "../lib/html.js";
import { StartupDrive } from "../lib/account.js";
import { position } from "../lib/floating.js";
import { appearances, choose, fileColumns, resetWidths, sortOrders, spacings, usePreference } from "../lib/preferences.js";
import { Button, Icon, Select } from "../lib/ui.js";

function AppearanceSample({ choice }) {
  const pane = (theme) => html`<span class=${`sample-window ${theme}`}>
    <span class="sample-nav"><i></i><i></i><i></i></span>
    <span class="sample-list"><strong></strong>
      ${["folder", "text", "image"].map((icon) => html`<span><${Icon} name=${icon} /><i></i></span>`)}
    </span>
  </span>`;
  return html`<span class="theme-preview" aria-hidden="true">
    ${choice !== "Dark" && pane("light")}
    ${choice !== "Light" && pane("dark")}
  </span>`;
}

const sorts = Object.fromEntries(Object.entries(sortOrders).flatMap(([key, labels]) => {
  const prefix = key === "name" ? "Name, " : key === "who" ? "Changed by, " : "";
  return [[key, prefix + labels[0]], ["-" + key, prefix + labels[1]]];
}));
const densities = Object.fromEntries(spacings.map((name) => [name, name]));

const hints = {
  start: "Start with your files or recent changes.",
  search: "You can change the scope for each search.",
  recent: "Suggest files you opened this session.",
  spacing: "Compact fits more files on screen.",
  sort: "You can also sort by clicking a column heading.",
  columns: "Narrow windows hide some columns.",
  foldersFirst: "Keep folders above files in any order.",
  preview: "See the selected file beside the list.",
};

function SettingLabel({ label, setting }) {
  return html`<span><span id=${`label-${setting}`}>${label}</span><small class="muted" id=${`help-${setting}`}>${hints[setting]}</small></span>`;
}

function Picker({ setting, label, options, value, change }) {
  return html`<label class="drive-option">
    <${SettingLabel} label=${label} setting=${setting} />
    <${Select} data-setting=${setting} aria-labelledby=${`label-${setting}`} aria-describedby=${`help-${setting}`} value=${value} onChange=${(event) => change(event.target.value)}>
      ${Object.entries(options).map(([key, text]) => html`<option value=${key}>${text}</option>`)}
    <//>
  </label>`;
}

function Columns({ visible, change }) {
  const details = useRef();
  const [open, setOpen] = useState(false);
  useLayoutEffect(() => {
    if (!open) return;
    const el = details.current;
    // Let the group take focus on pointer down. Otherwise WebKit can focus the
    // surrounding main element and dismiss it before a checkbox click lands.
    if (!el.contains(document.activeElement)) el.querySelector("summary").focus({ preventScroll: true });
    const outside = (event) => { if (!el.contains(event.target)) el.open = false; };
    const stop = position(el.querySelector(".column-summary"), el.querySelector(".column-choices"), { align: "end" });
    addEventListener("pointerdown", outside, true);
    addEventListener("focusin", outside, true);
    return () => {
      stop();
      removeEventListener("pointerdown", outside, true);
      removeEventListener("focusin", outside, true);
    };
  }, [open]);
  const dismiss = (event) => {
    if (event.key !== "Escape" || !details.current.open) return;
    event.preventDefault();
    details.current.open = false;
    details.current.querySelector("summary").focus();
  };
  const names = Object.keys(fileColumns);
  const summary = visible.length === names.length ? "All columns" : !visible.length ? "Name only"
    : ["Name", ...visible.map((id) => fileColumns[id])].join(", ");
  const toggle = (id, show) => change("columns", names.filter((key) => key === id ? show : visible.includes(key)));
  return html`
    <details ref=${details} class="column-options" onToggle=${(event) => setOpen(event.currentTarget.open)} onKeyDown=${dismiss}>
      <summary class="drive-option" data-setting="columns" aria-labelledby="label-columns selected-columns" aria-describedby="help-columns">
        <${SettingLabel} label="Columns" setting="columns" />
        <span class="column-summary"><span id="selected-columns">${summary}</span><${Icon} name="down" /></span>
      </summary>
      ${open && html`<div class="column-choices" role="group" aria-label="Optional columns" tabindex="-1">
        <small class="muted">When space allows</small>
        ${names.map((id) => html`<label>
          <input type="checkbox" checked=${visible.includes(id)} onChange=${(event) => toggle(id, event.target.checked)} />
          ${fileColumns[id]}
        </label>`)}
      </div>`}
    </details>`;
}

export function Preferences({ me, drives, close }) {
  const values = usePreference();
  const [saved, setSaved] = useState(true);
  const [reset, setReset] = useState(false);
  const update = (name, value) => {
    setSaved(choose(name, value));
    setReset(false);
  };
  const toggle = (name, label) => html`<label class="drive-option">
    <${SettingLabel} label=${label} setting=${name} />
    <input class="input" type="checkbox" role="switch" data-setting=${name} aria-labelledby=${`label-${name}`} aria-describedby=${`help-${name}`}
      checked=${values[name]} onChange=${(event) => update(name, event.target.checked)} />
  </label>`;
  const sort = (values.sort.reversed ? "-" : "") + values.sort.by;
  const changeSort = (key) => update("sort", { by: key.replace(/^-/, ""), reversed: key.startsWith("-") });
  return html`<form class="preferences" onSubmit=${(event) => { event.preventDefault(); close(); }}>
    <section>
      <h2 id="appearance">Appearance</h2>
      <div class="preference-options" role="radiogroup" aria-labelledby="appearance">
        ${appearances.map((choice) => html`<label>
          <${AppearanceSample} choice=${choice} />
          <span class="choice-name">
            <input type="radio" name="appearance" value=${choice} checked=${values.appearance === choice}
              data-setting=${values.appearance === choice ? "appearance" : undefined}
              autofocus=${values.appearance === choice} onChange=${() => update("appearance", choice)} />
            ${choice}
          </span>
        </label>`)}
      </div>
    </section>
    <section>
      <h2>Startup</h2>
      <div class="preference-fields">
        ${drives.length > 0 && html`<${StartupDrive} user=${me.user} drives=${drives} compact />`}
        <${Picker} setting="start" label="Open to" value=${values.start} options=${{ files: "Files", activity: "Activity" }} change=${(v) => update("start", v)} />
      </div>
    </section>
    <section>
      <h2>Search</h2>
      <div class="preference-fields">
        <${Picker} setting="search" label="Look in" value=${values.search} options=${{ drive: "Entire drive", folder: "Current folder" }} change=${(v) => update("search", v)} />
        ${toggle("recent", "Show recent items")}
      </div>
    </section>
    <section>
      <h2>Files</h2>
      <div class="preference-fields">
        <${Picker} setting="spacing" label="Row spacing" value=${values.spacing} options=${densities} change=${(v) => update("spacing", v)} />
        <${Picker} setting="sort" label="Sort by" value=${sort} options=${sorts} change=${changeSort} />
        <${Columns} visible=${values.columns} change=${update} />
        ${toggle("foldersFirst", "Folders first")}
        ${toggle("preview", "Show preview pane")}
      </div>
    </section>
    <div class="actions">
      ${!saved ? html`<span role="status" class="muted">Preferences reset when you reload this browser.</span>`
        : reset && html`<span role="status" class="muted">Widths reset.</span>`}
      <${Button} tone="quiet" class="reset-widths" data-setting="widths" title="Restore the sidebar, list and column widths"
        onClick=${() => { setSaved(resetWidths()); setReset(true); }}>Reset widths<//>
      <${Button} type="submit" tone="primary">Done<//>
    </div>
  </form>`;
}
