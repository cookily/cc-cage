import test from "node:test";
import assert from "node:assert/strict";
import { deviceState, seenAt, sortDevices } from "./ferry-devices.mjs";

const now = new Date(2026, 10, 30, 22, 15);
const at = (...parts) => new Date(...parts).getTime() / 1000;

test("a computer's last report reads as the time today, the date this year, else the full date", () => {
  assert.equal(seenAt(at(2026, 10, 30, 9, 5), now), "09:05");
  assert.equal(seenAt(at(2026, 10, 29, 21, 14), now), "11-29 21:14");
  assert.equal(seenAt(at(2025, 0, 3, 8, 0), now), "2025-01-03");
});

test("online, last seen, or never reported", () => {
  assert.deepEqual(deviceState({ online: true, last_seen: at(2026, 10, 30, 22, 10) }, now), ["在线"]);
  assert.deepEqual(deviceState({ online: false, last_seen: at(2026, 10, 29, 21, 14) }, now), ["最后在线 · {0}", "11-29 21:14"]);
  assert.deepEqual(deviceState({ online: false, last_seen: 0 }, now), ["从未在线"]);
});

test("online computers come first, then the most recently seen", () => {
  const list = sortDevices([
    { id: "never", last_seen: 0 },
    { id: "old", last_seen: 10 },
    { id: "on", online: true, last_seen: 5 },
    { id: "new", last_seen: 20 },
  ]);
  assert.deepEqual(list.map((d) => d.id), ["on", "new", "old", "never"]);
  assert.deepEqual(sortDevices(null), []);
});
