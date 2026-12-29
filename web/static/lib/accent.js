import { darkAppearance, onPreferences } from "./preferences.js";

/* The accent colour of the person's own system, made dark enough for white text and light enough to read as a link. */

const channel = (v) => (v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4);
const light = ([r, g, b]) => 0.2126 * channel(r / 255) + 0.7152 * channel(g / 255) + 0.0722 * channel(b / 255);

/** @param {number[]} a @param {number[]} b @returns {number} the contrast WCAG asks about */
export function contrast(a, b) {
  const [low, high] = [light(a), light(b)].sort((x, y) => x - y);
  return (high + 0.05) / (low + 0.05);
}

const toward = (color, end, part) => color.map((v, i) => Math.round(v + (end[i] - v) * part));

/** Moves a colour toward another in small steps until it stands out enough from what is behind it. */
export function readable(color, behind, end, enough = 4.6) {
  let out = color;
  for (let part = 0; contrast(out, behind) < enough && part < 1; part += 0.04) out = toward(color, end, part);
  return out;
}

const WHITE = [255, 255, 255];
const BLACK = [0, 0, 0];

export function followAccent() {
  const root = document.documentElement;
  const system = matchMedia("(prefers-color-scheme: dark)");
  const probe = document.createElement("i");
  probe.hidden = true;
  document.body.append(probe);
  const apply = () => {
    const dark = darkAppearance(system.matches);
    root.dataset.theme = dark ? "dark" : "light";
    probe.style.color = "";
    probe.style.color = getComputedStyle(root).getPropertyValue("--system-accent").trim() || "AccentColor";
    const found = probe.style.color && getComputedStyle(probe).color.match(/^rgba?\((\d+), (\d+), (\d+)/);
    if (!found) return;
    const color = found.slice(1).map(Number);
    root.style.setProperty("--accent", `rgb(${readable(color, WHITE, BLACK)})`);
    root.style.setProperty("--link", `rgb(${dark ? readable(color, [43, 43, 45], WHITE) : readable(color, [235, 235, 237], BLACK)})`);
  };
  apply();
  onPreferences(apply);
  system.addEventListener("change", apply);
  addEventListener("focus", apply);
}
