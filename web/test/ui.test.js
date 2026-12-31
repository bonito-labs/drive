import { test } from "node:test";
import assert from "node:assert/strict";
import { cause, describeActor, reason } from "../static/lib/ui.js";

const me = { user: { id: "u1", name: "Ann" } };

test("nobody can pass for the person at this page", () => {
  assert.equal(describeActor({ user: "u1", name: "Ann" }, me).name, "You");
  for (const name of ["You", "you", " YOU ", "You."]) {
    assert.match(describeActor({ user: "u2", name }, me).name, /\(someone else\)$/);
    assert.match(describeActor({ user: "u2", name, kind: "agent" }, me).owner, /\(someone else\)$/);
  }
  assert.equal(describeActor({ user: "u2", name: "Youssef" }, me).name, "Youssef");
  assert.deepEqual(describeActor({ user: "u1", name: "Ann", kind: "agent" }, me), { agent: true, name: "Your agent", owner: "you" });
});

test("a stale change is told without jargon", () => {
  assert.equal(reason({ code: "stale", message: "a.txt changed since you read it. Read it again, then redo your change." }), "It changed just now. Review the changes and try again.");
  assert.equal(reason({}), "Couldn’t complete the request. Try again.");
  assert.equal(reason(new Error("No space.")), "No space.");
});

test("an error beside Try again does not say it twice", () => {
  const said = (message) => cause(new Error(message));
  assert.equal(said("The server had a problem (500). Try again."), "The server had a problem (500).");
  assert.equal(said("The server is busy. Try again in a moment."), "The server is busy.");
  assert.equal(said("Cannot reach the server. Check that it is running, then try again."), "Cannot reach the server. Check that it is running.");
  assert.equal(said("The server could not use that request. Reload the page and try again."), "The server could not use that request. Reload the page.");
  assert.equal(said("You are not allowed to do that."), "You are not allowed to do that.");
});
