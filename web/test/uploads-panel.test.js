import { test } from "node:test";
import assert from "node:assert/strict";
import { summarizeUploads } from "../static/views/uploads.js";

function batch(status, files, props = {}) {
  return { status, files: files.map((status) => ({ status })), bytesTotal: 1000, bytesDone: 0, results: [], ...props };
}

test("count pending files and active bytes across the queue without hiding an older failure", () => {
  const sending = batch("sending", ["done", "waiting"], { bytesTotal: 4000, bytesDone: 2000 });
  const queued = batch("waiting", ["waiting"]);
  const failed = batch("failed", ["failed"]);
  const state = summarizeUploads([failed, sending, queued]);
  assert.equal(state.busy, true);
  assert.equal(state.title, "Uploading 2 files");
  assert.equal(state.detail, "1 upload to review");
  assert.equal(state.total, 5000);
  assert.equal(state.sent, 2000);
  assert.equal(state.retry, null);
});

test("the pending decision belongs to this transfer", () => {
  const choosing = batch("sending", ["waiting", "waiting"], { choosing: 2 });
  const state = summarizeUploads([choosing]);
  assert.equal(state.title, "Choice needed");
  assert.equal(state.detail, "2 names in use");
  assert.equal(summarizeUploads([batch("sending", ["waiting"])]).title, "Uploading 1 file");
});

test("only offer a shortcut for a single unambiguous retry", () => {
  const partial = batch("failed", ["done", "failed"]);
  const stopped = batch("cancelled", ["waiting"]);
  const state = summarizeUploads([partial]);
  assert.equal(state.busy, false);
  assert.equal(state.title, "1 failed");
  assert.equal(state.detail, "1 saved");
  assert.equal(state.retry, partial);
  assert.equal(summarizeUploads([stopped]).retry, stopped);
  assert.equal(summarizeUploads([partial, stopped]).retry, null);
  assert.equal(summarizeUploads([{ ...partial, split: { id: "f1" } }]).retry, null);
  assert.equal(summarizeUploads([{ ...partial, inTrash: true }]).retry, null);
});

test("retry feedback follows a single batch through another failure or completion", () => {
  const retry = (status, file) => summarizeUploads([batch(status, ["done", file], { retried: true })]);
  assert.equal(retry("sending", "waiting").title, "Retrying 1 file");
  assert.equal(retry("failed", "waiting").title, "Retry failed");
  assert.equal(retry("done", "done").title, "Done after retry");
});

test("skips, empty folders, and conflict copies never look like new file uploads", () => {
  const skipped = batch("done", ["skipped"], { results: [{ outcome: "skipped" }] });
  const copied = batch("done", ["done"], { results: [{ outcome: "copied" }] });
  const done = batch("done", [], { results: [{ outcome: "added" }] });
  assert.equal(summarizeUploads([skipped]).title, "Skipped");
  assert.equal(summarizeUploads([done, skipped]).detail, "1 skipped");
  assert.equal(summarizeUploads([batch("sending", [])]).title, "Uploading");
  const review = summarizeUploads([copied, skipped, batch("failed", ["failed"])]);
  assert.ok(review.warning);
  assert.match(review.detail, /1 conflict copy/);
  assert.match(review.detail, /1 skipped/);
  assert.equal(review.retry, null);
});
