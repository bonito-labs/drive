import { test } from "node:test";
import assert from "node:assert/strict";
import { placesOf, wordsOf } from "../static/lib/words.js";

const found = (text, query) => placesOf(text, query).map(({ at, length }) => text.slice(at, at + length));

test("finds what was typed, and else its words with other endings, accents and case", () => {
  assert.deepEqual(found("The harbour survey", "harbour survey"), ["harbour survey"]);
  assert.deepEqual(found("Surveys of the harbour", "harbour survey"), ["Surveys", "harbour"]);
  assert.deepEqual(found("Invoices were invoiced; inversion", "invoice"), ["Invoice", "invoice"]);
  assert.deepEqual(found("policies", "policy"), ["policies"]);
  assert.deepEqual(found("Résumé, cafe\u0301", "resume cafe"), ["Résumé", "cafe"]);
  assert.deepEqual(found("각", "가"), []);
  assert.deepEqual(found("İstanbul 10 km", "istanbul"), ["İstanbul"]);
});

test("highlights both Greek sigma forms at their original positions", () => {
  const line = "📄 ΟΣ οσ ος οζ";
  for (const query of ["ΟΣ", "οσ", "ος"]) {
    assert.deepEqual(found(line, query), ["ΟΣ", "οσ", "ος"]);
  }
});

test("short words count only when there is nothing longer", () => {
  assert.deepEqual(found("the plan in the hall", "in the hall now"), ["hall"]);
  assert.deepEqual(found("to be", "be"), ["be"]);
});

test("words to leave out are not looked for", () => {
  assert.deepEqual(wordsOf('harbour -survey -"by year" sea-level'), ["harbour", "sea", "level"]);
  assert.deepEqual(placesOf("anything", "  "), []);
});
