import { autoUpdate, computePosition, flip, offset, shift } from "../vendor/@floating-ui/dom.js";

// In short windows a menu may only fit to the left or right of its button.
// Try another side before shifting along the viewport edge.
export function position(reference, element, { hint = false, align = "start", gap = 4, onShow } = {}) {
  const side = (direction) => hint ? direction : `${direction}-${align}`;
  const placement = side("bottom");
  const fallbackPlacements = ["top", "right", "left"].map(side);
  const middleware = [
    offset(gap),
    flip({ padding: 8, crossAxis: false, fallbackPlacements }),
    shift({ padding: 8, crossAxis: true }),
  ];
  let turn = 0;
  const stop = autoUpdate(reference, element, async () => {
    const current = ++turn;
    const { x, y } = await computePosition(reference, element, { placement, strategy: "fixed", middleware });
    if (current !== turn || !element.isConnected) return;
    element.style.left = `${Math.round(x)}px`;
    element.style.top = `${Math.round(y)}px`;
    element.style.visibility = "visible";
    onShow?.();
    onShow = undefined;
  });
  return () => { turn++; stop(); };
}

// Buttons already have an accessible name. Show that same label visually without
// appending it a second time to the name or moving focus into a tooltip.
let current;
const keys = { ArrowRight: "→", ArrowLeft: "←", Escape: "Esc" };

function open(button, keyboard) {
  if (button.disabled || button.getAttribute("aria-disabled") === "true") return;
  if (keyboard && !button.matches(":focus-visible")) return;
  if (current?.button === button) {
    current.stay();
    return;
  }
  current?.close();
  let hint, stop, leaving;
  const stay = () => clearTimeout(leaving);
  const leave = () => {
    if (!hint) return close();
    stay();
    // A short gap lets the pointer travel from the button onto the hint.
    leaving = setTimeout(close, 110);
  };
  const close = () => {
    clearTimeout(show);
    stay();
    stop?.();
    hint?.remove();
    removeEventListener("keydown", key, true);
    removeEventListener("pointerdown", close, true);
    removeEventListener("blur", close);
    removeEventListener("popstate", close);
    current = null;
  };
  const key = (event) => {
    if (hint?.style.visibility === "visible" && event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
    }
    close();
  };
  const show = setTimeout(() => {
    if (!button.isConnected || !button.getClientRects().length || document.querySelector('[role="menu"]')) return close();
    if (keyboard && document.activeElement !== button) return close();
    const label = button.getAttribute("aria-label");
    hint = document.createElement("div");
    hint.className = "control-hint";
    hint.setAttribute("role", "tooltip");
    hint.textContent = label;
    const shortcut = button.getAttribute("aria-keyshortcuts");
    if (shortcut) {
      const kbd = document.createElement("kbd");
      kbd.textContent = keys[shortcut] ?? shortcut.replace("Meta+", "⌘").replace("Control+", "Ctrl ");
      hint.append(kbd);
    }
    hint.onpointerenter = stay;
    hint.onpointerleave = leave;
    (button.closest("dialog[open]") ?? document.body).append(hint);
    stop = position(button, hint, { hint: true, gap: 6 });
  }, keyboard ? 250 : 480);
  current = { button, stay, leave, close };
  addEventListener("keydown", key, true);
  addEventListener("pointerdown", close, true);
  addEventListener("blur", close);
  addEventListener("popstate", close);
}

export function dismissHint(button) {
  if (current?.button === button) current.close();
}

export const hintEvents = {
  onPointerEnter(event) {
    if (!event.buttons && event.pointerType !== "touch") open(event.currentTarget, false);
  },
  onPointerLeave(event) {
    if (current?.button === event.currentTarget && !event.currentTarget.matches(":focus-visible")) current.leave();
  },
  // Opening a dialog moves the focus. A hint nobody asked for would take the first Escape.
  onFocus(event) { if (!event.currentTarget.autofocus) open(event.currentTarget, true); },
  onBlur(event) { dismissHint(event.currentTarget); },
};
