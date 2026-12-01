import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { native } from "./api.js";
import { setClientContext } from "./client-context.mjs";
import { lockBeforeQuit, lockLimitMs, setQuitPrompt } from "./quit-lock.mjs";

const turns = () => new Promise((resolve) => setImmediate(resolve));

// lock() calls that the test settles, and a prompt that the test answers.
function parts() {
  const locks = [], questions = [];
  return {
    locks, questions,
    lock: (signal) => new Promise((resolve, reject) => locks.push({ signal, resolve, reject })),
    ask: (question, signal) => new Promise((resolve) => questions.push({ ...question, signal, answer: resolve })),
  };
}

test("a lock in time asks nothing", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const { locks, questions, lock, ask } = parts();
  const leaving = lockBeforeQuit(lock, { ask });
  t.mock.timers.tick(lockLimitMs - 1);
  locks[0].resolve();
  assert.equal(await leaving, true);
  assert.equal(questions.length, 0);
});

test("after 10 seconds the user decides, and only their answer skips the lock", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  for (const [answer, left] of [["skip", true], ["stay", false]]) {
    let clock = 0;
    const { locks, questions, lock, ask } = parts();
    let done;
    const leaving = lockBeforeQuit(lock, { ask, now: () => clock }).then((value) => { done = value; });
    clock = lockLimitMs;
    t.mock.timers.tick(lockLimitMs - 1);
    await turns();
    assert.equal(questions.length, 0);
    t.mock.timers.tick(1);
    await turns();
    assert.deepEqual([questions[0].kind, questions[0].seconds], ["slow", 10]);
    // Nobody answers: however long it takes, Cage neither quits nor asks again.
    t.mock.timers.tick(lockLimitMs * 100);
    await turns();
    assert.equal(done, undefined);
    assert.equal(questions.length, 1);
    questions[0].answer(answer);
    await leaving;
    assert.equal(done, left);
    assert.equal(locks.length, 1);
    // Staying takes the request back. A skipped lock may still arrive.
    assert.equal(locks[0].signal.aborted, answer === "stay");
  }
});

test("waiting longer keeps the same request and asks again", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  let clock = 0;
  const { locks, questions, lock, ask } = parts();
  const leaving = lockBeforeQuit(lock, { ask, now: () => clock });
  const pass = async (ms) => { clock += ms; t.mock.timers.tick(ms); await turns(); };
  await pass(lockLimitMs);
  await pass(5000); // with the question open
  questions[0].answer("wait");
  await turns();
  await pass(lockLimitMs);
  assert.deepEqual(questions.map((question) => question.seconds), [10, 25]);
  // Locked while it is asked: the question goes away, and Cage quits.
  assert.equal(questions[1].signal.aborted, false);
  locks[0].resolve();
  assert.equal(await leaving, true);
  assert.equal(questions[1].signal.aborted, true);
  assert.equal(locks.length, 1);
});

test("a lock that fails says why, and can be tried again", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const { locks, questions, lock, ask } = parts();
  const leaving = lockBeforeQuit(lock, { ask });
  const error = Object.assign(new Error("failed"), { status: 500 });
  locks[0].reject(error);
  await turns();
  assert.deepEqual([questions[0].kind, questions[0].error], ["failed", error]);
  questions[0].answer("retry");
  await turns();
  assert.equal(locks.length, 2);
  // It can also fail while the user is asked whether to wait.
  t.mock.timers.tick(lockLimitMs);
  await turns();
  assert.equal(questions[1].kind, "slow");
  locks[1].reject(error);
  await turns();
  assert.equal(questions[1].signal.aborted, true);
  assert.equal(questions[2].kind, "failed");
  questions[2].answer("stay");
  assert.equal(await leaving, false);
  assert.equal(locks.length, 2);
});

test("another environment chosen meanwhile, or no prompt on the page, is an error as before", async () => {
  const changed = Object.assign(new Error("changed"), { code: "connection_changed" });
  await assert.rejects(lockBeforeQuit(() => Promise.reject(changed), { ask: () => assert.fail("asked") }), changed);
  const failed = Object.assign(new Error("failed"), { status: 500 });
  await assert.rejects(lockBeforeQuit(() => Promise.reject(failed), { ask: null }), failed);
});

// A page without a backend: what it asks the backend and the shell for, and
// what it asks the user.
function page(t) {
  const saved = { fetch: globalThis.fetch, window: globalThis.window, location: globalThis.location };
  t.after(() => {
    for (const [key, value] of Object.entries(saved)) {
      if (value === undefined) delete globalThis[key]; else globalThis[key] = value;
    }
  });
  globalThis.location = new URL("http://localhost:17777/");
  const actions = [], requests = [], questions = [];
  globalThis.window = { dispatchEvent() {}, webkit: { messageHandlers: { cage: { postMessage: async ({ action }) => { actions.push(action); } } } } };
  setClientContext({ mode: "local", connection_id: "local" });
  globalThis.fetch = (path) => {
    if (path !== "/api/account/suspend") return Promise.resolve(Response.json({}));
    return new Promise((resolve, reject) => requests.push({ resolve, reject }));
  };
  t.after(setQuitPrompt((question, signal) => new Promise((resolve) => questions.push({ ...question, signal, answer: resolve }))));
  return { actions, requests, questions };
}

test("a stuck backend that drops the connection is asked again, one that is gone is not", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout", "Date"] });
  const { actions, requests, questions } = page(t);
  const leaving = native("quitNow");
  await turns();
  for (let wait = 1; wait <= 2; wait++) {
    t.mock.timers.tick(lockLimitMs);
    await turns();
    assert.equal(questions.length, 1);
    requests.at(-1).reject(new TypeError("Failed to fetch"));
    await turns();
    assert.equal(requests.length, wait + 1);
    assert.equal(questions[0].signal.aborted, false);
    assert.deepEqual(actions, []);
  }
  requests.at(-1).reject(new TypeError("Failed to fetch"));
  await leaving;
  assert.equal(requests.length, 3);
  assert.deepEqual(actions, ["quitNow"]);
});

test("trying again never locks another environment chosen meanwhile", async (t) => {
  const { actions, requests, questions } = page(t);
  const leaving = native("quitNow");
  await turns();
  requests[0].resolve(Response.json({}, { status: 500 }));
  while (!questions.length) await turns();
  setClientContext({ mode: "local", connection_id: "another" });
  questions[0].answer("retry");
  await assert.rejects(leaving, { code: "connection_changed" });
  assert.equal(requests.length, 1);
  assert.deepEqual(actions, []);
});

test("quitting twice sends one lock request and asks once", async (t) => {
  const { actions, requests, questions } = page(t);
  const first = native("quitNow"), second = native("quitNow");
  await turns();
  assert.equal(requests.length, 1);
  requests[0].resolve(Response.json({}, { status: 500 }));
  while (!questions.length) await turns();
  assert.deepEqual([questions[0].kind, questions[0].error.status], ["failed", 500]);
  questions[0].answer("stay");
  // Already shown: not an error for the caller to show again.
  assert.deepEqual([await first, await second], [false, false]);
  assert.equal(questions.length, 1);
  assert.deepEqual(actions, []);
  // The next quit starts afresh.
  const again = native("quitNow");
  await turns();
  requests[1].resolve(Response.json({}));
  await again;
  assert.deepEqual(actions, ["quitNow"]);
});

test("every page can ask, and a quit while it asks changes nothing", () => {
  const entry = readFileSync(new URL("./desktop-entry.jsx", import.meta.url), "utf8");
  assert.match(entry, /command === "quit" && quitPromptOpen\(\)\) return;[\s\S]*cageWorkbenchAction\(command\)/);
  // Outside ClientRoot, which shows other pages while nothing is connected.
  assert.match(entry, /<QuitPrompt \/>[\s\S]*<ClientRoot>/);
});
