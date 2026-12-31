import { test } from "node:test";
import assert from "node:assert/strict";
import { madeBy } from "../static/views/access.js";
import { endsLater } from "../static/views/people.js";

test("names what ends with a computer, and not the browser in use", () => {
  const token = (id, made_by) => ({ id, made_by });
  const all = [token("laptop"), token("agent", "laptop"), token("sandbox", "agent"), token("browser", "laptop"), token("mine", "browser"), token("other", "elsewhere")];
  const ids = (keep) => madeBy(all[0], all, keep).map((one) => one.id);
  assert.deepEqual(ids("other"), ["agent", "sandbox", "browser", "mine"]);
  assert.deepEqual(ids("mine"), ["agent", "sandbox"]);
});

test("ending access says when other computers follow", () => {
  assert.equal(endsLater({ server: {} }), "");
  assert.match(endsLater({ server: { shared: true } }), /within about a minute/);
});
