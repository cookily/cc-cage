import assert from "node:assert/strict";
import test from "node:test";
import { desktopFilesPollDelay } from "./desktop-files-poll.mjs";

test("a running Desktop is polled as before", () => {
  assert.equal(desktopFilesPollDelay(), 1500);
  assert.equal(desktopFilesPollDelay({ windowVisible: false }), 4500);
  assert.equal(desktopFilesPollDelay({ failures: 1 }), 3000);
  assert.equal(desktopFilesPollDelay({ failures: 10 }), 15000);
});

test("without a Desktop polls are rare, except while its view is shown", () => {
  assert.equal(desktopFilesPollDelay({ running: false }), 15000);
  assert.equal(desktopFilesPollDelay({ running: false, windowVisible: false }), 15000);
  assert.equal(desktopFilesPollDelay({ running: false, viewed: true }), 1500, "one is being opened");
  assert.equal(desktopFilesPollDelay({ running: false, viewed: true, windowVisible: false }), 15000);
});
