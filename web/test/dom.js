// Just enough of a document for preact to draw a view into and for a test to send it keys.
// Modules ask for these as they load, so this file is imported before them.
import { options } from "../static/vendor/preact.js";

// Node has no animation frames. Queue passive effects on the next timer tick
// so the browser fallback (a 35 ms timer followed by another timer) cannot
// land behind an already elapsed test timer under load.
options.requestAnimationFrame = (flush) => setTimeout(flush, 0);
globalThis.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
globalThis.ResizeObserver = class { observe() {} disconnect() {} };

class Node {
  constructor(localName, data) {
    Object.assign(this, { localName, data, nodeType: localName ? 1 : 3, childNodes: [], attributes: {}, listeners: {}, style: {}, clientWidth: 900, clientHeight: 600, scrollTop: 0 });
    this.style.setProperty = () => {};
  }
  insertBefore(el, ref) {
    el.remove();
    this.childNodes.splice(ref ? this.childNodes.indexOf(ref) : this.childNodes.length, 0, el);
    el.parentNode = this;
  }
  appendChild(el) { this.insertBefore(el); }
  removeChild(el) { el.remove(); }
  remove() {
    this.parentNode?.childNodes.splice(this.parentNode.childNodes.indexOf(this), 1);
    this.parentNode = null;
  }
  get firstChild() { return this.childNodes[0] ?? null; }
  get nextSibling() { return this.parentNode?.childNodes[this.parentNode.childNodes.indexOf(this) + 1] ?? null; }
  get all() { return [this, ...this.childNodes.flatMap((child) => child.all)]; }
  get textContent() { return this.localName ? this.childNodes.map((child) => child.textContent).join("") : String(this.data); }
  setAttribute(name, value) { this.attributes[name] = String(value); }
  removeAttribute(name) { delete this.attributes[name]; }
  addEventListener(name, listener) { this.listeners[name.toLowerCase()] = [name, listener]; }
  removeEventListener(name) { delete this.listeners[name.toLowerCase()]; }
  contains(el) { return Boolean(el) && (el === this || this.contains(el.parentNode)); }
  matches(selector) {
    return selector.split(", ").some((one) => (one.startsWith(".") ? this.attributes.class?.split(" ").includes(one.slice(1)) : this.localName === one));
  }
  closest(selector) { return this.matches(selector) ? this : this.parentNode?.closest?.(selector) ?? null; }
  querySelector(selector) { return this.all.find((el) => el.localName && el.matches(selector)) ?? null; }
  focus() { globalThis.document.activeElement = this; }
  setSelectionRange() {}
}

export const settle = () => new Promise((done) => setTimeout(done, 60));

// Wait for async effects without assuming a fixed number of render frames.
export async function waitForView(ready) {
  for (let attempt = 0; attempt < 25; attempt++) {
    if (ready()) return;
    await settle();
  }
  if (!ready()) throw new Error(`Timed out waiting for ${ready}`);
}

export function page() {
  const body = new Node("body");
  globalThis.document = {
    body, activeElement: body,
    createElement: (name) => new Node(name), createElementNS: (_, name) => new Node(name), createTextNode: (data) => new Node(null, data),
    querySelector: (selector) => body.querySelector(selector), addEventListener() {}, removeEventListener() {},
  };
  return body;
}

export async function send(el, type, event = {}) {
  const [name, listener] = el.listeners[type];
  listener.call(el, { type: name, target: el, currentTarget: el, timeStamp: 1, preventDefault() {}, stopPropagation() {}, ...event });
  await settle();
}
