import { test } from "node:test";
import assert from "node:assert/strict";
import { madeFromText, staleText, touches } from "../static/views/origin.js";

const input = (path, state = "current", id = path) => ({ id, path, state, rev: 1 });
const made = (...inputs) => ({ inputs });

test("says what a file was made from", () => {
  assert.equal(madeFromText(made(input("data/numbers.csv"))), "Made from numbers.csv");
  assert.equal(madeFromText(made(input("numbers.csv"), input("b"))), "Made from numbers.csv and 1 other");
  assert.equal(madeFromText(made(input("numbers.csv"), input("b"), input("c"))), "Made from numbers.csv and 2 others");
});

test("says nothing until an input changes", () => {
  assert.equal(staleText(made(input("a"))), "");
  assert.equal(staleText(null), "");
  assert.equal(staleText(made(input("data/numbers.csv", "changed"), input("b"))), "numbers.csv, which this was made from, has changed since.");
  assert.equal(staleText(made(input("x/a.md", "gone"))), "a.md, which this was made from, was deleted since.");
  assert.equal(staleText(made(input("a", "changed"), input("b", "gone"))), "2 files this was made from have changed since.");
});

test("only changes that can reach an input ask again", () => {
  const inputs = [input("data/in/a.csv", "current", "a")];
  const change = (id, path, kind = "file", from) => ({ entry: { id, path, kind }, from });
  assert.equal(touches([change("a", "elsewhere")], inputs), true);
  assert.equal(touches([change("f", "data", "folder")], inputs), true);
  assert.equal(touches([change("f", "new", "folder", "data")], inputs), true);
  assert.equal(touches([change("z", "data/in/b.csv"), change("f", "dat", "folder")], inputs), false);
});
