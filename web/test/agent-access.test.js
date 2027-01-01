import { page, send, settle, waitForView } from "./dom.js";
import { test } from "node:test";
import assert from "node:assert/strict";
import { h, render } from "../static/lib/html.js";
import { AgentAccessView } from "../static/views/agent-access.js";

const ticket = "ABCDEFGHIJKLMNOPQRSTUVWXYZ";
const redirect = "https://agent.example.org/finish";
const me = { token: { id: "device" }, user: { id: "person", name: "Ada" } };
const team = { id: "d1", name: "Team", write: true };
const archive = { id: "d2", name: "Archive", write: false };

function setup(t, { info, decision, drives = [team], requestTicket = ticket } = {}) {
  const root = page();
  const calls = [], assigned = [];
  const old = globalThis.location;
  globalThis.location = { assign: (url) => assigned.push(url) };
  t.after(() => { render(null, root); globalThis.location = old; });
  t.mock.method(globalThis, "fetch", async (url, init) => {
    calls.push({ url, ...init });
    if (init.method === "POST") return decision?.(JSON.parse(init.body)) ?? Response.json({ url: redirect + "?code=ok" });
    if (info instanceof Response) return info;
    return Response.json({
      client: "Notebook", redirect_uri: redirect, write: true,
      expires: new Date(Date.now() + 300_000).toISOString(), ...info,
    });
  });
  const show = (props = {}) => render(h(AgentAccessView, { ticket: requestTicket, me, drives, ...props }), root);
  const button = (label) => root.all.find((el) => el.localName === "button" && el.textContent === label);
  const ready = () => waitForView(() => root.querySelector("h1"));
  const choose = (index, value) => send(root.all.filter((el) => el.localName === "select")[index], "change", { target: { value } });
  const folder = (value) => send(root.querySelector("input"), "input", { target: { value } });
  show();
  return { root, calls, assigned, show, ready, choose, folder, button };
}

test("the signed-in agent request defaults to read-only and never renders the ticket", async (t) => {
  const { root, calls, assigned, ready, button } = setup(t);
  await ready();
  assert.equal(calls[0].url, "/oauth/request?ticket=" + ticket);
  assert.equal(calls[0].credentials, "same-origin");
  assert.equal(calls[0].method, "GET");
  for (const text of ["Notebook", redirect, "Ada", "the entire Team drive", "24 hours", "Agents and devices"]) {
    assert.ok(root.textContent.includes(text), text);
  }
  assert.ok(!root.textContent.includes(ticket));
  assert.ok(!JSON.stringify(root.all.map((node) => node.attributes)).includes(ticket));
  await send(button("Allow read access"), "click");
  assert.equal(calls[1].url, "/oauth/decision");
  assert.equal(calls[1].credentials, "same-origin");
  assert.equal(calls[1].headers["Bonito-Console"], "1");
  assert.deepEqual(JSON.parse(calls[1].body), { ticket, allow: true, drive: team.id, folder: "", write: false });
  assert.deepEqual(assigned, [redirect + "?code=ok"]);
});

test("choosing another drive or losing write access resets edit permission", async (t) => {
  const drives = [team, archive, { ...team, id: "draft", draft: team.id, name: "Private draft" }, { ...team, deleted: true, name: "Gone" }];
  const { root, calls, show, ready, choose, folder, button } = setup(t, { drives });
  await ready();
  assert.doesNotMatch(root.textContent, /Private draft|Gone/);
  await send(button("Allow read access"), "click");
  assert.equal(calls.length, 1);
  await choose(0, team.id);
  await folder("research/notes");
  await choose(1, "write");
  assert.ok(button("Allow editing"));
  await choose(0, archive.id);
  assert.ok(button("Allow read access"));
  assert.doesNotMatch(root.textContent, /Can edit|research\/notes/);
  await choose(0, team.id);
  await choose(1, "write");
  show({ drives: [{ ...team, write: false }] });
  await settle();
  await send(button("Allow read access"), "click");
  assert.deepEqual(JSON.parse(calls[1].body), { ticket, allow: true, drive: team.id, folder: "", write: false });
});

test("an editable folder must have a valid relative path and exist on the drive", async (t) => {
  const { root, calls, assigned, ready, choose, folder, button } = setup(t, {
    decision: ({ folder }) => folder === "missing" ? Response.json({ error: { code: "invalid" } }, { status: 400 }) : null,
  });
  await ready();
  await choose(1, "write");
  for (const invalid of [" ", "/top", "a/../b", "two//folders"]) {
    await folder(invalid);
    await send(button("Allow editing"), "click");
    assert.equal(calls.length, 1);
  }
  await folder("missing");
  await send(button("Allow editing"), "click");
  assert.match(root.textContent, /folder must already exist/);
  await folder("Work/Reports");
  assert.match(root.textContent, /read, change and delete/);
  await send(button("Allow editing"), "click");
  assert.deepEqual(JSON.parse(calls[2].body), { ticket, allow: true, drive: "d1", folder: "Work/Reports", write: true });
  assert.deepEqual(assigned, [redirect + "?code=ok"]);
});

test("a client asking only to read cannot receive edit permission", async (t) => {
  const { root, calls, ready, choose, button } = setup(t, { info: { write: false } });
  await ready();
  assert.doesNotMatch(root.textContent, /Can edit/);
  await choose(1, "write");
  await send(button("Allow read access"), "click");
  assert.equal(JSON.parse(calls[1].body).write, false);
});

test("declining without a drive returns to a registered loopback client with no grant", async (t) => {
  const callback = "http://[::1]:57012/callback";
  const url = callback + "?error=access_denied&state=123";
  const { root, calls, assigned, ready, button } = setup(t, {
    drives: [], info: { redirect_uri: callback }, decision: () => Response.json({ url }),
  });
  await ready();
  assert.match(root.textContent, /no drives to share/);
  await send(button("Decline"), "click");
  assert.deepEqual(JSON.parse(calls[1].body), { ticket, allow: false, drive: "", folder: "", write: false });
  assert.deepEqual(assigned, [url]);
});

for (const [label, info, message] of [
  ["expired", { expires: "2000-01-01T00:00:00Z" }, /expired/],
  ["disabled", Response.json({}, { status: 403 }), /does not allow/],
  ["already answered", Response.json({}, { status: 404 }), /expired/],
  ["remote HTTP", { redirect_uri: "http://agent.example.org/cb" }, /return address/],
  ["unbound port", { redirect_uri: "http://127.0.0.1/cb" }, /return address/],
  ["unexpected parameters", { redirect_uri: redirect + "?extra=1" }, /return address/],
]) {
  test(`no approval is offered for ${label}`, async (t) => {
    const { root, ready, assigned } = setup(t, { info });
    await ready();
    assert.match(root.textContent, message);
    assert.equal(root.querySelector("form"), null);
    assert.deepEqual(assigned, []);
  });
}

test("an invalid fragment is never sent to the server", async (t) => {
  const { ready, calls } = setup(t, { requestTicket: ticket + "?more" });
  await ready();
  assert.deepEqual(calls, []);
});

test("returning to an expired page cannot submit a previously valid request", async (t) => {
  let now = Date.now();
  t.mock.method(Date, "now", () => now);
  const { root, ready, calls, button } = setup(t);
  await ready();
  now += 301_000;
  await send(button("Allow read access"), "click");
  assert.equal(calls.length, 1);
  assert.match(root.textContent, /expired/);
});

test("a lost decision response is never replayed and points to revocation", async (t) => {
  const { root, ready, calls, button, assigned } = setup(t, {
    decision: () => { throw new TypeError("Connection closed"); },
  });
  await ready();
  await send(button("Allow read access"), "click");
  assert.equal(calls.length, 2);
  assert.deepEqual(assigned, []);
  assert.match(root.textContent, /could not confirm.*Agents and devices/);
  assert.equal(root.querySelector("form"), null);
});

for (const url of ["https://other.example.org/finish?code=ok", "https://agent.example.org/elsewhere?code=ok", redirect + "?code=ok#other"]) {
  test(`a changed callback is rejected for ${url}`, async (t) => {
    const { ready, root, button, assigned } = setup(t, { decision: () => Response.json({ url }) });
    await ready();
    await send(button("Allow read access"), "click");
    assert.match(root.textContent, /verify the return address/);
    assert.deepEqual(assigned, []);
  });
}

test("an outstanding decision cannot be submitted twice or redirect a later request", async (t) => {
  let respond;
  const { calls, assigned, ready, button, show } = setup(t, { decision: () => new Promise((done) => { respond = done; }) });
  await ready();
  await Promise.all([send(button("Allow read access"), "click"), send(button("Decline"), "click")]);
  assert.equal(calls.length, 2);
  show({ ticket: ticket + "B" });
  await ready();
  assert.equal(calls[1].signal.aborted, true);
  respond(Response.json({ url: redirect + "?code=ok" }));
  await settle();
  assert.deepEqual(assigned, []);
});
