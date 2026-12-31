import { html } from "./html.js";
import { usePreference } from "./preferences.js";
import { Button } from "./ui.js";

const CAPS = { Cmd: "⌘", Shift: "⇧", Up: "↑", Down: "↓", "Up/Down": "↑↓", Return: "↩", Delete: "⌫" };

/** The keys as they are drawn on the keyboard. Screen readers get the words. */
function Keys({ keys }) {
  const apple = appleKeys();
  const caps = keys.split(/ \+ | or /);
  // macOS writes Shift before Command.
  if (apple) caps.sort((a, b) => (b === "Shift") - (a === "Shift"));
  return html`<dd><span class="offscreen">${keys}</span>${caps.map((key) => html`<kbd aria-hidden="true">${(apple || /^(Up|Down)/.test(key)) && CAPS[key] || key}</kbd>`)}</dd>`;
}

function group(title, rows) {
  return html`<section>
    <h3>${title}</h3>
    <dl class="shortcuts">${rows.filter(Boolean).map(([action, keys]) => html`<dt>${action}</dt><${Keys} keys=${keys} />`)}</dl>
  </section>`;
}

export const appleKeys = () => navigator.platform.startsWith("Mac");

export function Shortcuts({ close }) {
  const apple = appleKeys();
  const search = usePreference("search");
  const mod = apple ? "Cmd" : "Ctrl";
  return html`<div class="shortcut-groups">
    ${group("General", [
      [search === "folder" ? "Search" : "Search this drive", `${mod} + K`],
      ["Settings", `${mod} + ,`],
      ["Search in Settings", `${mod} + K`],
      ["Undo", `${mod} + Z`],
      ["Shortcuts", "?"],
    ])}
    ${group("Files", [
      ["Move selection", "Up or Down"],
      ["Extend selection", "Shift + Up/Down"],
      ["Select all", `${mod} + A`],
      ["Open", apple ? "Return" : "Enter"],
      apple && ["Parent folder", "Cmd + Up"],
      ["Quick look", "Space"],
      ["More actions", "Shift + F10"],
      ["Find folder in Move", `${mod} + K`],
      ["Rename", "F2"],
      ["Move to trash", apple ? "Cmd + Delete" : "Delete"],
    ])}
    ${group("Text editor", [
      ["Edit", `${mod} + E`],
      ["Find in text", `${mod} + F`],
      ["Next match", `${mod} + G`],
      ["Previous match", `${mod} + Shift + G`],
      ["Save", `${mod} + S`],
    ])}
    ${group("Image preview", [
      ["Zoom in or out", "+ or −"],
      ["Fit to view", "0"],
      ["Actual size", "1"],
      ["Pan while zoomed", "Arrow keys"],
    ])}
  </div>
    <div class="actions"><${Button} onClick=${close}>Done<//></div>`;
}
