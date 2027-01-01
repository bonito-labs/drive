import { test } from "node:test";
import assert from "node:assert/strict";
import { Uploader } from "../static/lib/upload.js";
import { reportUploads } from "../static/views/uploads.js";

test("reporting starts with transfers already in flight and stops on cancellation", (t) => {
  const messages = [];
  const events = new EventTarget();
  globalThis.window = { webkit: { messageHandlers: { bonito: { postMessage: (message) => messages.push(message) } } } };
  globalThis.addEventListener = events.addEventListener.bind(events);
  globalThis.removeEventListener = events.removeEventListener.bind(events);
  const uploader = new Uploader({}, { schedule: (fn) => fn(), beforeSend: async () => {} });
  t.after(() => {
    uploader.close();
    delete globalThis.window;
    delete globalThis.addEventListener;
    delete globalThis.removeEventListener;
  });
  const batch = uploader.add("", { files: [{ path: "a", file: new File(["a"], "a") }] });
  assert.equal(batch.status, "sending");
  reportUploads(uploader);
  reportUploads(uploader);
  assert.deepEqual(messages, [{ uploads: 1 }]);
  const canLeave = () => events.dispatchEvent(new Event("beforeunload", { cancelable: true }));
  assert.equal(canLeave(), false);
  uploader.cancel(batch.id);
  assert.deepEqual(messages, [{ uploads: 1 }, { uploads: 0 }]);
  assert.equal(canLeave(), true);
});
