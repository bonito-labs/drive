import { request } from "../lib/api.js";
import { plural } from "../lib/format.js";
import { html } from "../lib/html.js";
import { Button, Loading, Name, Notice, cause, useLoad } from "../lib/ui.js";

const WHO = { agent: "agents", sandbox: "sandboxes", device: "people" };
const EFFECT = { allow: "Allowed", propose: "Draft for review", hold: "Needs approval", refuse: "Blocked" };
const together = new Intl.ListFormat("en");
const capital = (text) => text[0].toUpperCase() + text.slice(1);
const appliesTo = (rule) => rule.who?.length ? capital(together.format(rule.who.map((kind) => WHO[kind]))) : "Agents and sandboxes";

function Places({ rule, instructions }) {
  // A drive's own steering rules use the built-in patterns, even when they omit "where".
  const special = rule.id === "steering" || rule.id === "steering-off";
  const paths = special ? rule.where ?? instructions : rule.where;
  if (!paths?.length) return special ? "Instructions and settings" : "Whole drive";
  const names = paths.map((path) => html`<code><${Name}>${path}<//></code>`);
  if (!special && paths.length <= 3) return names;
  return html`<details>
    <summary>${special ? "Instructions and settings" : html`<${Name}>${paths[0]}<//> and ${paths.length - 1} more`}</summary>
    <div class="rule-patterns" role="group" aria-label="Matching paths" tabindex="0">${names}</div>
  </details>`;
}

function Row({ rule, builtIn, instructions }) {
  const what = rule.what?.length ? capital(rule.what.join(", ")) : "All changes";
  return html`<li><div class="rule-row">
    <div>
      <${Places} rule=${rule} instructions=${instructions} />
      ${builtIn && html`<p class="muted">Built-in rule</p>`}
      ${rule.id === "own" && rule.name && html`<p class="muted"><${Name}>${rule.name}<//></p>`}
    </div>
    <div>${appliesTo(rule)}<p class="muted">${what}</p></div>
    <span>${EFFECT[rule.effect]}</span>
  </div></li>`;
}

function Rules({ rules, always = [], write }) {
  const instructions = always.find((rule) => rule.id === "steering")?.where;
  // An earlier rule on the drive can override the built-in one.
  const builtInOnly = rules.length === 0 && always.length > 0;
  const [first] = always;
  const summary = always.length === 1 && first.id === "steering" && first.effect === "hold"
    ? builtInOnly ? `Instructions and settings · ${appliesTo(first).toLowerCase()} need approval` : "Built-in rule for instructions and settings"
    : plural(always.length, "built-in rule");
  const order = html`<p class="muted">${write && "Changes require write access. "}The first matching rule decides.</p>`;
  const help = html`<details class="rule-help">
    <summary>How rules work</summary>
    <p>Unmatched changes are allowed.</p>
    <p>A person must approve a change on hold or accept a draft. Blocked changes can’t be saved.</p>
    <p>Appending adds to the end of a file. Other content changes count as edits.</p>
    <p>The strictest rule applies to the whole save. A move or rename deletes one path and creates another.</p>
    <p>A name without a slash matches in any folder. A trailing slash marks a folder. <code>**</code> matches across folders.</p>
  </details>`;

  return html`
    ${!write && html`<p>You have read-only access to this drive.</p>`}
    ${!builtInOnly && order}
    <div class="settings-group">${rules.length > 0 && html`<ol aria-label="Rules in order">
      ${rules.map((rule) => html`<${Row} rule=${rule} instructions=${instructions} />`)}
    </ol>`}
    ${always.length > 0 && html`<details class="built-in">
      <summary>${summary}</summary>
      ${builtInOnly && order}
      <ol aria-label="Built-in rules in order" start=${rules.length + 1}>
        ${always.map((rule) => html`<${Row} rule=${rule} builtIn />`)}
      </ol>
      ${builtInOnly && help}
    </details>`}
    ${!builtInOnly && help}</div>`;
}

export function FolderRules({ info }) {
  // Keep the last response during a refresh only for the same drive.
  return html`<${DriveRules} key=${info.id} info=${info} />`;
}

function DriveRules({ info }) {
  // Like People, refresh with the drive list. An invitation can change the built-in rule.
  const { data, error, reload } = useLoad((signal) => request("GET", `/v1/drives/${encodeURIComponent(info.id)}/rules`, { signal }), [info]);
  return html`<section class="folder-rules" aria-labelledby="folder-rules-title">
    <div class="roster-title"><h2 id="folder-rules-title">Folder rules <span class="muted">for <${Name}>${info.name}<//></span></h2></div>
    ${error ? html`<${Notice} tone="error" action=${html`<${Button} onClick=${reload}>Try again<//>`}>${cause(error)}<//>`
      : data ? html`<${Rules} ...${data} write=${info.write} />` : html`<${Loading} label="Loading folder rules" />`}
  </section>`;
}
