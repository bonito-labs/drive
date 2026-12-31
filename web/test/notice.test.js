import { page, settle } from "./dom.js";
import { test } from "node:test";
import assert from "node:assert/strict";
import { html, render } from "../static/lib/html.js";
import { useNotice } from "../static/lib/store.js";

const View = ({ me }) => html`<p>${useNotice(me)}</p>`;

test("only a server that shares its drives is asked how that goes", async () => {
  const body = page();
  document.visibilityState = "visible";
  const heard = {};
  globalThis.addEventListener = (name, listener) => { heard[name] = listener; };
  globalThis.removeEventListener = (name) => { delete heard[name]; };
  const every = globalThis.setInterval;
  globalThis.setInterval = () => 0;
  let answer = {}, asked = [];
  globalThis.fetch = async (url) => { asked.push(url); return new Response(JSON.stringify({ server: answer }), { headers: { "Content-Type": "application/json" } }); };
  try {
    render(html`<${View} me=${{ server: { name: "Studio" } }} />`, body);
    await settle();
    assert.equal(heard.focus, undefined);

    render(html`<${View} me=${{ server: { shared: true, notice: "This computer is offline." } }} />`, body);
    await settle();
    await settle();
    assert.deepEqual(asked, ["/v1/me?look=1"]);
    await heard.focus();
    await settle();
    assert.deepEqual(asked, ["/v1/me?look=1", "/v1/me?look=1"]);
    assert.equal(body.textContent, "");
    answer = { shared: true, notice: "The saved key does not work." };
    await heard.focus();
    await settle();
    assert.equal(body.textContent, "The saved key does not work.");
  } finally {
    render(null, body);
    globalThis.setInterval = every;
  }
});
