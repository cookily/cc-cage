import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { setMessages } from "./message-catalog.mjs";
import { clipboardCauses, clipboardContentDelay, clipboardFailures, clipboardReconnectDelay, copyGuestText, shareClipboard } from "./shared-clipboard.mjs";

const settle = () => new Promise(resolve => setImmediate(resolve));

test("web copy reads a fresh GUI revision only after its keys are acknowledged", async () => {
  const events = [];
  const value = await copyGuestText({
    request: async request => {
      events.push(request.phase);
      if (request.phase === "prepare") return { revision: 4, session: "gui-a" };
      assert.equal(request.revision, 4);
      return { revision: 5, session: "gui-a", text: "newly copied text" };
    },
    sendCopy: async () => { events.push("keys-ack"); },
    valid: () => true,
  });
  assert.deepEqual(events, ["prepare", "keys-ack", "read"]);
  assert.deepEqual(value, { text: "newly copied text" });
});

test("web copy rejects an unchanged clipboard and a switched GUI", async () => {
  for (const result of [{ revision: 4, session: "gui-a", text: "old" }, { revision: 5, session: "gui-b", text: "other session" }]) {
    await assert.rejects(copyGuestText({
      request: async request => request.phase === "prepare" ? { revision: 4, session: "gui-a" } : result,
      sendCopy: async () => {}, valid: () => true,
    }));
  }
});

test("web copy stops before key injection after its target changes", async () => {
  let sent = false;
  await assert.rejects(copyGuestText({
    request: async () => ({ revision: 4, session: "gui-a" }),
    sendCopy: async () => { sent = true; }, valid: () => false,
  }));
  assert.equal(sent, false);
});
function fixture({ available = true, deferFiles = false, initial = { text: "host initial" }, readError = "", delayAcks = false } = {}) {
  const sent = [], writes = [], active = [], notices = [], released = [], reads = [], reports = [];
  let revision = 1, content = initial, pauseRead, pauseWrite, pauseResult, writeError = "", nativeGeneration = 0, closes = 0, time = 0;
  const pendingAcks = [];
  const socket = { readyState: 1, send: text => {
    const value = JSON.parse(text);
    sent.push(Object.fromEntries(Object.entries(value).filter(([key]) => key !== "serial")));
    if (delayAcks) pendingAcks.push(value.serial);
    else queueMicrotask(() => socket.onmessage({ data: JSON.stringify({ ack: value.serial }) }));
  }, close() { closes++; this.readyState = 3; this.onclose?.(); } };
  const controller = shareClipboard({
    connect: () => socket, interval: 60000, onStatus: text => notices.push(text), setActive: value => active.push(value),
    now: () => time, report: text => reports.push(text),
    native: async (action, value) => {
      if (action === "clipboardRevision") return revision;
      if (action === "clipboardSyncRead") {
        const deferred = deferFiles && value?.defer_files === true && typeof content.files === "string";
        reads.push(value?.defer_files === true ? "deferred" : "read");
        const snapshot = deferred ? { revision, files_pending: true, count: 1 } : { ...content, revision };
        if (pauseRead) await pauseRead;
        if (readError) throw readError instanceof Error ? readError : new Error(readError);
        return snapshot;
      }
      if (action === "clipboardSyncCancel") { nativeGeneration++; return; }
      if (action === "clipboardSyncRelease") { released.push(value.files); return; }
      if (action === "clipboardSyncWrite") {
        const generation = nativeGeneration;
        if (pauseWrite) await pauseWrite;
        if (writeError) throw writeError instanceof Error ? writeError : new Error(writeError);
        if (generation !== nativeGeneration || value.revision !== revision) return { superseded: true, revision };
        content = { ...value }; delete content.revision;
        writes.push(content);
        const written = { revision: ++revision };
        if (pauseResult) await pauseResult;
        return written;
      }
    },
  });
  socket.onopen();
  socket.onmessage({ data: JSON.stringify({ hello: { version: 1, os: "windows", session: "fixture-session", formats: ["text", "png", "files"], available } }) });
  return { socket, controller, sent, writes, active, notices, released, reads, reports, cancels: () => nativeGeneration,
    closes: () => closes, failRead: text => { readError = text; }, failWrite: text => { writeError = text; },
    lock: text => { readError = text; writeError = text; }, wait: ms => { time += ms; },
    host: value => { content = value; revision++; }, held: () => content,
    serial: () => pendingAcks.at(-1),
    guest: value => socket.onmessage({ data: JSON.stringify(value) }),
    readDelay: value => { pauseRead = value; }, writeDelay: value => { pauseWrite = value; }, resultDelay: value => { pauseResult = value; },
    delayAcks: () => { delayAcks = true; },
    acknowledge: () => {
      assert.ok(pendingAcks.length, "a guest acknowledgement is pending");
      socket.onmessage({ data: JSON.stringify({ ack: pendingAcks.shift() }) });
    },
  };
}

test("explicit sync rereads a superseded host snapshot and waits for the latest guest acknowledgement", async () => {
  const f = fixture();
  try {
    await settle();
    let release;
    f.host({ files: "slow host files" });
    f.readDelay(new Promise(resolve => { release = resolve; }));
    const background = f.controller.poll();
    await settle();
    f.host({ text: "latest host copy" });
    f.delayAcks();
    let finished = false;
    const sync = f.controller.sync().then(() => { finished = true; });
    release();
    await background; await settle();
    assert.deepEqual(f.sent.at(-1), { text: "latest host copy" });
    assert.deepEqual(f.released, ["slow host files"]);
    assert.equal(finished, false);
    f.acknowledge();
    await sync;
    assert.equal(finished, true);
  } finally { f.controller.dispose(); }
});

test("guest file references stay alive until the last queued consumer finishes", async () => {
  const f = fixture();
  try {
    await settle();
    let release;
    f.writeDelay(new Promise(resolve => { release = resolve; }));
    f.guest({ files: "shared-selection" });
    await settle();
    f.guest({ files: "shared-selection" });
    await settle();
    assert.deepEqual(f.released, []);
    release();
    await settle(); await settle();
    assert.deepEqual(f.released, ["shared-selection"]);
    assert.deepEqual(f.writes, [{ files: "shared-selection" }]);
  } finally { f.controller.dispose(); }
});

test("explicit sync follows a new host revision that arrives while its acknowledgement is pending", async () => {
  const f = fixture();
  try {
    await settle();
    f.delayAcks();
    f.host({ text: "first copy" });
    let finished = false;
    const sync = f.controller.sync().then(() => { finished = true; });
    await settle();
    f.host({ text: "second copy" });
    f.acknowledge();
    await settle();
    assert.deepEqual(f.sent.at(-1), { text: "second copy" });
    assert.equal(finished, false);
    f.acknowledge();
    await sync;
  } finally { f.controller.dispose(); }
});

for (const transition of ["lock", "switch", "disconnect"]) {
  test(`explicit sync fails when the guest ${transition} occurs before acknowledgement`, async () => {
    const f = fixture();
    try {
      await settle();
      f.delayAcks();
      f.host({ text: "unconfirmed host copy" });
      const rejected = assert.rejects(f.controller.sync());
      await settle();
      if (transition === "disconnect") f.socket.close();
      else f.guest({ hello: { version: 1, os: "windows", session: transition === "lock" ? "fixture-session" : "next-session",
        formats: ["text", "png", "files"], available: transition !== "lock" } });
      f.acknowledge();
      await rejected;
    } finally { f.controller.dispose(); }
  });
}

test("disconnect rejects explicit sync before a slow native read finishes", async () => {
  const f = fixture();
  let release;
  try {
    await settle();
    f.host({ files: "slow host files" });
    f.readDelay(new Promise(resolve => { release = resolve; }));
    const rejected = assert.rejects(f.controller.sync());
    await settle();
    f.socket.close();
    await Promise.race([rejected, new Promise((_, reject) => setTimeout(() => reject(new Error("sync waited for an invalidated native read")), 100))]);
  } finally { release?.(); f.controller.dispose(); }
});

test("explicit sync rejects an unavailable guest", async () => {
  const f = fixture({ available: false });
  try { await assert.rejects(f.controller.sync()); }
  finally { f.controller.dispose(); }
});

test("a guest write error rejects its pending sync", async () => {
  const f = fixture();
  try {
    await settle();
    f.delayAcks();
    f.host({ text: "unconfirmed copy" });
    const rejected = assert.rejects(f.controller.sync());
    await settle();
    f.guest({ error: "clipboard_write_failed", serial: f.serial() });
    await rejected;
    assert.equal(f.closes(), 0, "refused content must not close the connection");
    assert.equal(f.active.at(-1), true);
  } finally { f.controller.dispose(); }
});

// One clipboard image that could not be read closed the connection every 30
// seconds for 16 hours (2026-11-29): no copy went either way.
test("host content that cannot be read leaves copies in both directions working", async () => {
  const f = fixture();
  try {
    await settle();
    f.failRead("图片不能超过 20 MB"); f.host({ png: "huge" });
    await f.controller.poll(); await settle();
    assert.equal(f.closes(), 0);
    assert.equal(f.active.at(-1), true);
    assert.deepEqual(f.sent, [{ text: "host initial" }], "the guest keeps what it has");
    f.guest({ text: "guest copy" }); await settle();
    assert.deepEqual(f.writes, [{ text: "guest copy" }]);
    f.failRead(""); f.host({ text: "next host copy" });
    await f.controller.poll();
    assert.deepEqual(f.sent.at(-1), { text: "next host copy" });
    assert.equal(f.closes(), 0);
  } finally { f.controller.dispose(); }
});

test("host content that cannot be read when connecting still lets guest copies through", async () => {
  const f = fixture({ initial: { png: "damaged" }, readError: "Parameter is not valid." });
  try {
    await settle(); await settle();
    assert.deepEqual(f.sent, [{ text: "" }], "the guest reports its copies after a first message");
    assert.equal(f.closes(), 0);
    assert.equal(f.active.at(-1), true);
    f.guest({ text: "guest copy" }); await settle();
    assert.deepEqual(f.writes, [{ text: "guest copy" }]);
  } finally { f.controller.dispose(); }
});

test("a locked host clipboard is read again after growing pauses, and at once when it changes", async () => {
  const f = fixture();
  try {
    await settle();
    f.failRead("OpenClipboard failed"); f.host({ text: "locked copy" });
    await f.controller.poll();
    const reads = f.reads.length;
    await f.controller.poll();
    assert.equal(f.reads.length, reads, "no read before the pause is over");
    f.wait(clipboardContentDelay(1)); await f.controller.poll();
    assert.equal(f.reads.length, reads + 1);
    f.wait(clipboardContentDelay(1)); await f.controller.poll();
    assert.equal(f.reads.length, reads + 1, "the pause grew");
    assert.deepEqual(f.notices, []);
    f.wait(clipboardContentDelay(2)); await f.controller.poll();
    assert.equal(f.notices.length, 1, "a short lock shows nothing, a lasting failure shows once");
    f.failRead(""); f.wait(clipboardContentDelay(3)); await f.controller.poll();
    assert.deepEqual(f.sent.at(-1), { text: "locked copy" });
    f.failRead("OpenClipboard failed"); f.host({ text: "locked again" }); await f.controller.poll();
    f.failRead(""); f.host({ text: "newer copy" }); await f.controller.poll();
    assert.deepEqual(f.sent.at(-1), { text: "newer copy" });
    assert.equal(f.closes(), 0);
    assert.equal(clipboardContentDelay(1), 600);
    assert.equal(clipboardContentDelay(100), 300000);
  } finally { f.controller.dispose(); }
});

test("a paste names why host content cannot be read and can be tried again at once", async () => {
  const f = fixture();
  try {
    await settle();
    f.failRead("图片不能超过 20 MB"); f.host({ text: "after the lock" });
    await assert.rejects(f.controller.sync(), /粘贴失败，原因是图片超过 20 MB。解决建议：缩小图片后重新复制。/);
    await assert.rejects(f.controller.sync(), /图片超过 20 MB/);
    f.failRead("");
    await f.controller.sync();
    assert.deepEqual(f.sent.at(-1), { text: "after the lock" });
    assert.equal(f.closes(), 0);
  } finally { f.controller.dispose(); }
});

test("host content the guest refuses waits without closing the connection", async () => {
  const f = fixture();
  try {
    await settle();
    f.delayAcks();
    f.host({ png: "unsupported" });
    const poll = f.controller.poll(); await settle();
    f.guest({ error: "refused", serial: f.serial() });
    await poll;
    const sent = f.sent.length;
    await f.controller.poll();
    assert.equal(f.sent.length, sent, "not sent again at once");
    f.guest({ text: "guest copy" }); await settle();
    assert.deepEqual(f.writes, [{ text: "guest copy" }]);
    assert.equal(f.closes(), 0);
    assert.deepEqual(f.reports, ["clipboard: host to guest, image, about 8 bytes, send failed: refused"]);
  } finally { f.controller.dispose(); }
});

// Reconnecting sent the older host content, over what the user had just
// copied in the guest.
test("a guest copy that cannot be shared is named and keeps the guest's clipboard", async () => {
  const f = fixture();
  try {
    await settle();
    f.guest({ error: "too large" }); f.guest({ error: "too large" }); await settle();
    assert.equal(f.notices.length, 2, "each copy that fails is named");
    assert.equal(f.closes(), 0);
    assert.deepEqual(f.sent, [{ text: "host initial" }]);
    f.guest({ text: "smaller copy" }); await settle();
    assert.deepEqual(f.writes, [{ text: "smaller copy" }]);
  } finally { f.controller.dispose(); }
});

test("a revision change without a new host copy does not drop a guest copy", async () => {
  for (const [name, bump] of [["text", {}], ["png", { unchanged: true }]]) {
    const f = fixture({ initial: { [name]: "same" } });
    try {
      await settle();
      f.host(name === "png" ? bump : { text: "same" });
      f.guest({ text: "guest copy" }); await settle(); await settle();
      assert.deepEqual(f.writes, [{ text: "guest copy" }], name);
      assert.deepEqual(f.reports, []);
    } finally { f.controller.dispose(); }
  }
});

test("a guest copy during a read of unchanged host content is kept", async () => {
  const f = fixture();
  let release;
  try {
    await settle();
    f.host({ text: "host initial" });
    f.readDelay(new Promise(resolve => { release = resolve; }));
    const poll = f.controller.poll(); await settle();
    f.guest({ text: "guest copy" }); await settle();
    release(); await poll; await settle(); await settle();
    assert.deepEqual(f.writes, [{ text: "guest copy" }]);
  } finally { release?.(); f.controller.dispose(); }
});

test("a newer host copy still wins over a guest copy, also when it cannot be shared", async () => {
  for (const [name, change] of [
    ["text", f => f.host({ text: "newer host copy" })],
    ["files", f => f.host({ files: "newer host files" })],
    ["too large", f => f.host({ text: "x".repeat(2 * 1024 * 1024 + 1) })],
  ]) {
    const f = fixture({ deferFiles: true, initial: { text: "" } });
    try {
      await settle();
      change(f);
      f.guest({ text: "guest copy" }); await settle(); await settle();
      assert.deepEqual(f.writes, [], name);
      assert.equal(f.reports[0], "clipboard: a newer host copy replaced a guest copy", name);
    } finally { f.controller.dispose(); }
  }
});

// Until it can be read, nobody knows whether changed host content is a newer
// copy or the same content written again.
test("a guest copy waits while changed host content cannot be read", async t => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  for (const [content, writes, held] of [
    [{ text: "host initial" }, [{ text: "guest copy" }], { text: "guest copy" }],
    [{ text: "newer host copy" }, [], { text: "newer host copy" }],
  ]) {
    const f = fixture();
    try {
      await settle();
      f.lock("OpenClipboard failed"); f.host(content);
      f.guest({ text: "guest copy" }); await settle(); await settle();
      assert.deepEqual(f.writes, []);
      const replaced = () => f.reports.filter(text => text.includes("replaced")).length;
      assert.equal(replaced(), 0);
      f.lock(""); f.wait(clipboardContentDelay(1));
      await f.controller.poll(); await settle();
      assert.deepEqual(f.writes, writes);
      assert.deepEqual(f.held(), held);
      assert.deepEqual(f.sent.at(-1), writes.length ? { text: "host initial" } : held);
      assert.equal(replaced(), writes.length ? 0 : 1);
    } finally { f.controller.dispose(); }
  }
});

test("a guest without an unlocked GUI cannot activate clipboard sharing", async () => {
  const f = fixture({ available: false });
  try {
    await settle(); await f.controller.poll();
    assert.deepEqual(f.sent, []);
    assert.equal(f.active.at(-1), false);
    f.guest({ hello: { version: 1, os: "windows", session: "unlocked-session", formats: ["text", "png", "files"], available: true } });
    await settle();
    assert.deepEqual(f.sent, [{ text: "host initial" }]);
    assert.equal(f.active.at(-1), true);
  } finally { f.controller.dispose(); }
});

test("locking a guest invalidates an in-flight host clipboard snapshot", async () => {
  const f = fixture();
  try {
    await settle();
    let release;
    f.host({ text: "copy made before guest lock" });
    f.readDelay(new Promise(resolve => { release = resolve; }));
    const pending = f.controller.poll(); await settle();
    f.guest({ hello: { version: 1, os: "windows", session: "locked", formats: ["text", "png", "files"], available: false } });
    release(); await pending; await settle();
    assert.equal(f.sent.some(value => value.text === "copy made before guest lock"), false);
    assert.equal(f.active.at(-1), false);
  } finally { f.controller.dispose(); }
});

test("a restarted GUI session seeds the current host selection again", async () => {
  const f=fixture();
  try {
    await settle();
    f.guest({hello:{version:1,os:"windows",session:"restarted-gui",formats:["text","png","files"],available:true}});
    await settle();
    assert.deepEqual(f.sent,[{text:"host initial"},{text:"host initial"}]);
    assert.equal(f.active.at(-1),true);
  }finally{f.controller.dispose();}
});

for (const transition of ["lock", "switch", "disconnect"]) {
  test(`a pending native file write cannot update the host after guest ${transition}`, async () => {
    const f = fixture();
    try {
      await settle();
      let release;
      f.writeDelay(new Promise(resolve => { release = resolve; }));
      f.guest({ files: "old-session-selection" });
      await settle();
      if (transition === "disconnect") f.socket.close();
      else f.guest({ hello: { version: 1, os: "windows", session: transition === "lock" ? "fixture-session" : "next-session",
        formats: ["text", "png", "files"], available: transition !== "lock" } });
      release();
      await settle();
      assert.deepEqual(f.writes, []);
      assert.deepEqual(f.notices, []);
    } finally { f.controller.dispose(); }
  });
}

test("text, images and file selections synchronize both ways and do not echo", async () => {
  const f = fixture();
  try {
    await settle();
    assert.deepEqual(f.sent, [{ text: "host initial" }]);
    for (const content of [{ text: "中文🙂\nsecond line" }, { png: "fixture-png" }, { files: "fixture-file-selection" }]) {
      f.guest(content); await settle();
      assert.deepEqual(f.writes.at(-1), content);
      const sent = f.sent.length;
      await f.controller.poll(); assert.equal(f.sent.length, sent, "a native write is not sent back");
      const writes = f.writes.length;
      f.guest(content); await settle(); assert.equal(f.writes.length, writes, "a duplicate guest event is ignored");
      f.host({ ...content, ...(content.text ? { text: "new host text" } : content.png ? { png: "new host PNG" } : { files: "new host files" }) });
      await f.controller.poll();
      assert.equal(f.sent.length, sent + 1);
    }
  } finally { f.controller.dispose(); }
});

test("a local copy made before a delayed guest write wins", async () => {
  const f = fixture();
  try {
    await settle();
    let release;
    f.writeDelay(new Promise(resolve => { release = resolve; }));
    f.guest({ text: "old guest copy" }); await settle();
    f.host({ text: "new local copy" }); release(); await settle(); await settle();
    assert.deepEqual(f.writes, []);
    assert.deepEqual(f.sent.at(-1), { text: "new local copy" });
  } finally { f.controller.dispose(); }
});

test("a guest copy voids a host snapshot being read; a newer host copy is read again and wins", async () => {
  const f = fixture();
  try {
    await settle();
    f.host({ files: "slow host upload" });
    let release;
    f.readDelay(new Promise(resolve => { release = resolve; }));
    const poll = f.controller.poll(); await settle();
    f.guest({ text: "new guest copy" }); await settle(); release(); await poll;
    assert.equal(f.sent.some(value => value.files === "slow host upload"), false, "the voided snapshot is not sent");
    await settle(); await settle();
    assert.equal(f.reads.length, 3);
    assert.deepEqual(f.sent.at(-1), { files: "slow host upload" });
    assert.deepEqual(f.writes, []);
  } finally { f.controller.dispose(); }
});

test("disposed connections cannot send snapshots or receive delayed writes", async () => {
  const f = fixture(); await settle();
  f.controller.dispose();
  f.guest({ text: "late guest update" }); await f.controller.poll(); await settle();
  assert.deepEqual(f.writes, []);
  assert.deepEqual(f.active.at(-1), false);
});

test("a failing guest clipboard reconnects with backoff that resets after a successful sync", async t => {
  const delays = [], pending = [];
  let fail = true, revision = 1;
  const hello = { hello: { version: 1, os: "darwin", session: "gui-a", available: true, formats: ["text", "png", "files"] } };
  const connect = () => {
    const socket = { readyState: 1, send: text => {
      const value = JSON.parse(text);
      queueMicrotask(() => socket.onmessage({ data: JSON.stringify({ ack: value.serial }) }));
    }, close() { this.readyState = 3; this.onclose?.(); } };
    queueMicrotask(() => { socket.onopen?.(); socket.onmessage({ data: JSON.stringify(hello) }); });
    return socket;
  };
  const controller = shareClipboard({
    connect, interval: 60000, onStatus: () => {}, setActive: () => {},
    schedule: (callback, delay) => { delays.push(delay); pending.push(callback); return 0; },
    native: async action => {
      if (action === "clipboardRevision") {
        if (fail) throw new Error("native clipboard unavailable");
        return revision;
      }
      if (action === "clipboardSyncRead") return { text: "host", revision };
    },
  });
  t.after(() => controller.dispose());
  for (let attempt = 0; attempt < 6; attempt++) {
    await settle(); await settle();
    pending.shift()?.();
  }
  assert.deepEqual(delays, [1500, 3000, 6000, 12000, 24000, 30000]);
  fail = false;
  await settle(); await settle();
  assert.equal(pending.length, 0);
  fail = true;
  revision = 2;
  controller.poll().catch(() => {});
  await settle(); await settle();
  assert.equal(delays.at(-1), 1500);
  assert.equal(clipboardReconnectDelay(0), 1500);
  assert.equal(clipboardReconnectDelay(100), 30000);
});

test("hidden window pauses host clipboard polling but keeps guest push and syncs immediately when shown", async t => {
  let revision = 1, content = { text: "initial" }, revisionReads = 0;
  const sent = [], writes = [];
  const socket = {
    readyState: 1,
    send: text => {
      const value = JSON.parse(text);
      sent.push(Object.fromEntries(Object.entries(value).filter(([k]) => k !== "serial")));
      queueMicrotask(() => socket.onmessage({ data: JSON.stringify({ ack: value.serial }) }));
    },
    close() { this.readyState = 3; this.onclose?.(); },
  };
  const controller = shareClipboard({
    connect: () => socket,
    interval: 20,
    isVisible: () => false,
    onStatus: () => {},
    setActive: () => {},
    native: async (action, value) => {
      if (action === "clipboardRevision") { revisionReads++; return revision; }
      if (action === "clipboardSyncRead") return { ...content, revision };
      if (action === "clipboardSyncWrite") {
        content = { ...value }; delete content.revision;
        writes.push(content);
        return { revision: ++revision };
      }
    },
  });
  t.after(() => controller.dispose());
  socket.onopen();
  socket.onmessage({ data: JSON.stringify({ hello: { version: 1, os: "linux", session: "s1", formats: ["text", "png", "files"], available: true } }) });
  await settle(); await settle();
  const afterHelloReads = revisionReads;
  await new Promise(resolve => setTimeout(resolve, 80));
  assert.equal(revisionReads, afterHelloReads, "polling must stay paused while window is hidden");
  // Guest -> host push still works while hidden.
  socket.onmessage({ data: JSON.stringify({ text: "from guest while hidden" }) });
  await settle(); await settle();
  assert.deepEqual(writes, [{ text: "from guest while hidden" }]);
  // Host copy while hidden syncs immediately when window becomes visible.
  content = { text: "host copied while hidden" };
  revision++;
  controller.setVisible(true);
  await settle(); await settle();
  assert.deepEqual(sent.at(-1), { text: "host copied while hidden" });
  // Hiding again stops polling again.
  controller.setVisible(false);
  const afterHideReads = revisionReads;
  await new Promise(resolve => setTimeout(resolve, 80));
  assert.equal(revisionReads, afterHideReads, "polling must stop again after hiding");
});

test("host files wait for an explicit paste instead of being read by background polling or a new GUI session", async () => {
  const f = fixture({ deferFiles: true, initial: { files: "host selection" } });
  try {
    await settle();
    assert.deepEqual(f.sent, [{ text: "" }]);
    assert.equal(f.active.at(-1), true);
    await f.controller.poll(); await f.controller.poll();
    assert.deepEqual(f.reads, ["deferred"]);
    f.guest({ hello: { version: 1, os: "windows", session: "restarted-gui", formats: ["text", "png", "files"], available: true } });
    await settle();
    assert.deepEqual(f.reads, ["deferred", "deferred"]);
    assert.equal(f.sent.some(value => value.files), false);
    await f.controller.sync();
    assert.deepEqual(f.sent.filter(value => value.files), [{ files: "host selection" }]);
    await f.controller.sync(); await f.controller.poll();
    assert.deepEqual(f.reads, ["deferred", "deferred", "read"]);
  } finally { f.controller.dispose(); }
});

test("a replaced host clipboard drops a file selection that was never pasted", async () => {
  const f = fixture({ deferFiles: true });
  try {
    await settle();
    f.host({ files: "unpasted files" }); await f.controller.poll();
    assert.deepEqual(f.sent.at(-1), { text: "" });
    f.host({ text: "newer host text" }); await f.controller.poll();
    assert.deepEqual(f.sent.at(-1), { text: "newer host text" });
    await f.controller.sync();
    assert.equal(f.sent.some(value => value.files), false);
    assert.equal(f.reads.includes("read"), false);
  } finally { f.controller.dispose(); }
});

test("a guest copy reaches the host while host files wait for a paste", async () => {
  const f = fixture({ deferFiles: true });
  try {
    await settle();
    f.host({ files: "unpasted files" }); await f.controller.poll();
    f.guest({ text: "guest copy" }); await settle(); await settle();
    assert.deepEqual(f.writes, [{ text: "guest copy" }]);
    await f.controller.sync();
    assert.equal(f.sent.some(value => value.files), false);
  } finally { f.controller.dispose(); }
});

test("disconnecting during an explicit file paste cancels the native transfer", async () => {
  const f = fixture({ deferFiles: true });
  let release;
  try {
    await settle();
    f.host({ files: "large host files" }); await f.controller.poll();
    f.readDelay(new Promise(resolve => { release = resolve; }));
    const rejected = assert.rejects(f.controller.sync());
    await settle();
    const cancels = f.cancels();
    f.socket.close();
    await rejected;
    assert.equal(f.cancels(), cancels + 1);
    assert.equal(f.sent.some(value => value.files), false);
  } finally { release?.(); f.controller.dispose(); }
});

test("external clipboard revision bumps with identical content or native unchanged marker do not re-send", async () => {
  const f = fixture({ initial: { png: "same-image" } });
  try {
    await settle();
    assert.deepEqual(f.sent, [{ png: "same-image" }]);
    // Simulate an external remote-desktop tool rewriting the same image (bumping OS revision).
    f.host({ png: "same-image" });
    await f.controller.poll();
    assert.equal(f.sent.length, 1, "identical image content must not be echoed on revision bump");
    // Simulate native unchanged signal (pixel-identical image re-encoded by another tool).
    f.host({ unchanged: true });
    await f.controller.poll();
    assert.equal(f.sent.length, 1, "native unchanged marker must not send or fail");
  } finally { f.controller.dispose(); }
});

// The guest takes text up to 2 MB and images up to 20 MB, and the relay
// closes the connection for a message over 30 MiB. Such text was sent again
// after every reconnect, so nothing was shared in either direction.
test("host content over the guest's limits is not sent, and a paste names why", async () => {
  const image = size => Buffer.alloc(size, 1).toString("base64");
  for (const [content, reason] of [
    [{ text: "x".repeat(31 * 1024 * 1024) }, /粘贴失败，原因是文本超过 2 MB。解决建议：分段复制。/],
    [{ text: "字".repeat(700 * 1024) }, /粘贴失败，原因是文本超过 2 MB。/],
    [{ png: image(20 * 1024 * 1024 + 1) }, /粘贴失败，原因是图片超过 20 MB。/],
  ]) {
    const f = fixture({ initial: content });
    try {
      await settle(); await settle();
      assert.deepEqual(f.sent, [{ text: "" }], "the guest reports its copies after a first message");
      assert.equal(f.active.at(-1), true);
      await assert.rejects(f.controller.sync(), reason);
      f.guest({ text: "guest copy" }); await settle();
      assert.deepEqual(f.writes, [{ text: "guest copy" }]);
      f.host(content); await f.controller.poll();
      await assert.rejects(f.controller.sync(), reason);
      assert.deepEqual(f.sent, [{ text: "" }]);
      assert.equal(f.closes(), 0);
    } finally { f.controller.dispose(); }
  }
  for (const content of [{ text: "x".repeat(2 * 1024 * 1024) }, { png: image(20 * 1024 * 1024) }, { png: image(20 * 1024 * 1024 - 1) }]) {
    const f = fixture();
    try {
      await settle();
      f.host(content); await f.controller.sync();
      assert.equal(f.sent.length, 2, "content at the limit is sent");
    } finally { f.controller.dispose(); }
  }
});

// The same program often blocks reading X and writing the later guest copy.
test("host content that could not be read does not replace a later guest copy", async t => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const f = fixture();
  try {
    await settle();
    f.lock("OpenClipboard failed"); f.host({ text: "older host copy" });
    await f.controller.poll();
    f.guest({ text: "newer guest copy" }); await settle(); await settle();
    await f.controller.sync();
    assert.deepEqual(f.sent, [{ text: "host initial" }], "a paste uses the newer copy in the guest");
    f.lock(""); f.wait(clipboardContentDelay(20)); await f.controller.poll();
    t.mock.timers.tick(clipboardContentDelay(1)); await settle(); await settle();
    assert.deepEqual(f.held(), { text: "newer guest copy" });
    await f.controller.sync();
    assert.deepEqual(f.sent, [{ text: "host initial" }]);
  } finally { f.controller.dispose(); }
});

test("a guest copy that cannot be shared also ends the retries of older content on both sides", async t => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const f = fixture();
  try {
    await settle();
    f.lock("OpenClipboard failed");
    f.guest({ text: "older guest copy" }); await settle();
    f.host({ text: "older host copy" }); await f.controller.poll();
    f.guest({ error: "too large" }); await settle();
    f.lock(""); f.wait(clipboardContentDelay(20)); t.mock.timers.tick(clipboardContentDelay(20));
    await f.controller.poll(); await settle(); await f.controller.sync();
    assert.deepEqual(f.held(), { text: "older host copy" });
    assert.deepEqual(f.writes, []);
    assert.deepEqual(f.sent, [{ text: "host initial" }]);
    f.host({ text: "newest host copy" }); await f.controller.poll();
    assert.deepEqual(f.sent.at(-1), { text: "newest host copy" });
  } finally { f.controller.dispose(); }
});

test("host content that is readable again and unchanged is not a new copy", async () => {
  const f = fixture();
  try {
    await settle();
    f.failRead("OpenClipboard failed"); f.host({ text: "host initial" }); await f.controller.poll();
    // The window is hidden: nothing is read until the guest copies.
    f.failRead(""); f.host({ text: "host initial" });
    f.guest({ text: "guest copy" }); await settle(); await settle();
    assert.deepEqual(f.writes, [{ text: "guest copy" }]);
    assert.equal(f.reports.some(text => text.includes("replaced")), false);
  } finally { f.controller.dispose(); }
});

test("a guest copy that cannot be written is tried again after growing pauses", async t => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  for (const content of [{ text: "guest copy" }, { png: "guest image" }, { files: "guest files" }]) {
    const f = fixture();
    try {
      await settle();
      f.failWrite("OpenClipboard failed");
      f.guest(content); await settle();
      for (const attempt of [1, 2]) {
        assert.deepEqual(f.notices, [], "a short lock shows nothing");
        t.mock.timers.tick(clipboardContentDelay(attempt)); await settle();
      }
      assert.equal(f.notices.length, 1, "a lasting failure shows once");
      assert.deepEqual(f.released, [], "the files stay readable while the copy waits");
      await f.controller.sync();
      assert.equal(f.sent.length, 1, "the guest holds the newer copy, so a paste sends nothing");
      f.failWrite("");
      t.mock.timers.tick(clipboardContentDelay(3) - 1); await settle();
      assert.deepEqual(f.writes, [], "the pause grew");
      t.mock.timers.tick(1); await settle();
      assert.deepEqual(f.writes, [content]);
      assert.deepEqual(f.released, content.files ? ["guest files"] : []);
      await f.controller.poll();
      assert.equal(f.sent.length, 1, "the written copy is not sent back");
    } finally { f.controller.dispose(); }
  }
});

test("a newer copy on either side ends the retries of a guest copy and releases its files", async t => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  for (const [name, copy] of [
    ["host", async f => { f.host({ text: "newer" }); await f.controller.poll(); }],
    ["guest", async f => { f.guest({ text: "newer" }); await settle(); }],
    ["disconnect", async f => { f.socket.close(); }],
  ]) {
    const f = fixture();
    try {
      await settle();
      f.failWrite("OpenClipboard failed");
      f.guest({ files: "older guest files" }); await settle();
      f.failWrite("");
      await copy(f);
      assert.deepEqual(f.released, ["older guest files"], name);
      t.mock.timers.tick(clipboardContentDelay(1)); await settle();
      assert.deepEqual(f.writes, name === "guest" ? [{ text: "newer" }] : [], name);
      if (name === "host") assert.deepEqual(f.sent.at(-1), { text: "newer" });
    } finally { f.controller.dispose(); }
  }
});

test("a poll while a guest copy is being written does not count it as a host copy", async () => {
  for (const content of [{ text: "guest copy" }, { png: "guest image" }, { files: "guest files" }]) {
    const f = fixture({ deferFiles: true });
    let finish;
    try {
      await settle();
      f.resultDelay(new Promise(resolve => { finish = resolve; }));
      f.guest(content); await settle();
      assert.deepEqual(f.held(), content);
      await f.controller.poll();
      f.guest({ text: "next guest copy" });
      finish(); await settle(); await settle();
      assert.deepEqual(f.sent, [{ text: "host initial" }], "the guest keeps what it copied");
      assert.deepEqual(f.writes, [content, { text: "next guest copy" }]);
      assert.deepEqual(f.reports, []);
    } finally { finish?.(); f.controller.dispose(); }
  }
});

test("receiving guest files does not hold back a host copy", async () => {
  const f = fixture();
  let finish;
  try {
    await settle();
    f.writeDelay(new Promise(resolve => { finish = resolve; }));
    f.guest({ files: "large guest files" }); await settle();
    f.host({ text: "host copy during the transfer" }); await f.controller.poll();
    assert.deepEqual(f.sent.at(-1), { text: "host copy during the transfer" });
    assert.deepEqual(f.released, [], "the transfer still reads them");
    finish(); await settle();
    assert.deepEqual(f.writes, []);
    assert.deepEqual(f.released, ["large guest files"]);
  } finally { finish?.(); f.controller.dispose(); }
});

// The guest takes the host content after making its copy. Both sides kept a
// different copy until the next one.
test("a guest copy that crosses host content wins on both sides", async () => {
  for (const content of [{ text: "guest copy" }, { png: "guest image" }]) {
    const f = fixture();
    try {
      await settle();
      f.delayAcks();
      f.host({ text: "host copy" });
      const poll = f.controller.poll(); await settle();
      f.guest(content); await settle();
      f.acknowledge(); await poll; await settle(); await settle();
      assert.deepEqual(f.held(), content);
      assert.deepEqual(f.sent.at(-1), content, "the guest gets its copy back");
      let pasted = false;
      const sync = f.controller.sync().then(() => { pasted = true; });
      await settle();
      assert.equal(pasted, false, "a paste waits for it");
      f.acknowledge(); await sync;
      const sent = f.sent.length;
      await f.controller.poll();
      assert.equal(f.sent.length, sent);
    } finally { f.controller.dispose(); }
  }
});

test("a guest copy before the first acknowledgement makes sharing active", async () => {
  const f = fixture({ delayAcks: true });
  try {
    await settle();
    assert.equal(f.active.includes(true), false, "the guest has not answered yet");
    f.guest({ text: "guest copy" }); await settle();
    assert.equal(f.active.at(-1), true);
    assert.deepEqual(f.writes, [{ text: "guest copy" }]);
  } finally { f.controller.dispose(); }
});

test("content that one display refused is replaced when the host returns to earlier content", async () => {
  const f = fixture();
  try {
    await settle();
    f.delayAcks();
    f.host({ png: "unsupported" });
    const poll = f.controller.poll(); await settle();
    f.guest({ error: "refused", serial: f.serial() }); await poll;
    f.host({ text: "host initial" });
    void f.controller.poll(); await settle();
    assert.deepEqual(f.sent.at(-1), { text: "host initial" });
  } finally { f.controller.dispose(); }
});

test("each cause of a failure is named, and has an English text", () => {
  const english = JSON.parse(readFileSync(new URL("./locales/en.json", import.meta.url), "utf8"));
  for (const text of [...Object.values(clipboardFailures), ...Object.values(clipboardCauses).flat(), "剪贴板被其他程序占用", "图片无法读取"]) {
    assert.ok(english[text] && !/\p{Script=Han}/u.test(english[text]), text);
  }
});

test("a failure names its cause and never shows system text or the guest's own words", async t => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const english = JSON.parse(readFileSync(new URL("./locales/en.json", import.meta.url), "utf8"));
  for (const [error, fact] of [
    ["剪贴板被其他程序占用", "剪贴板被其他程序占用"],
    ["图片无法读取", "图片已损坏或格式不支持"],
    ["图片不能超过 4000 万像素", "图片超过 4000 万像素"],
    ["图片不能超过 20 MB 或 4000 万像素。", "图片超过 20 MB 或 4000 万像素"],
    ["剪贴板内容超过 2 MB。", "文本超过 2 MB"],
    ["剪贴板文件传递失败，请重新复制", "文件传递失败"],
    ["Requested Clipboard operation did not succeed. C:\\Users\\me\\secret.txt", "没有可识别的原因"],
    ["参数无效。", "没有可识别的原因"],
    ["系统找不到指定的文件。", "没有可识别的原因"],
  ]) {
    const f = fixture();
    try {
      await settle();
      f.failRead(error); f.host({ text: "host copy" });
      await assert.rejects(f.controller.sync(), { message: `粘贴失败，原因是${fact}。解决建议：${Object.values(clipboardCauses).find(([known]) => known === fact)[1]}。` });
      // In English, native() translates the message and keeps the original.
      setMessages(english);
      f.failRead(new Error("translated", { cause: new Error(error) }));
      await assert.rejects(f.controller.sync(), { message: `Paste failed: ${english[fact]}. Suggestion: ${english[Object.values(clipboardCauses).find(([known]) => known === fact)[1]]}.` });
    } finally { setMessages({}); f.controller.dispose(); }
  }
  for (const [error, fact] of [
    ["文本不能超过 2 MB", "文本超过 2 MB"],
    ["剪贴板文件无法共享，请检查文件是否仍存在及读取权限。", "文件不存在或无法读取"],
    ["剪贴板内容无法共享，请检查文件是否仍存在及大小限制。", "文件不存在，或内容超过大小限制"],
    ["登录已过期，请访问 https://example.com", "没有可识别的原因"],
  ]) {
    const f = fixture();
    try {
      await settle();
      f.guest({ error });
      assert.equal(f.notices.length, 1);
      assert.ok(f.notices[0].startsWith(`复制到本机失败，原因是${fact}。`), f.notices[0]);
    } finally { f.controller.dispose(); }
  }
  const f = fixture();
  try {
    await settle();
    f.failWrite("剪贴板被其他程序占用"); f.guest({ text: "guest copy" }); await settle();
    for (const attempt of [1, 2]) { t.mock.timers.tick(clipboardContentDelay(attempt)); await settle(); }
    assert.deepEqual(f.notices, ["复制到本机失败，原因是剪贴板被其他程序占用。解决建议：稍后重试。"]);
  } finally { f.controller.dispose(); }
});

test("the log describes failures and recovery without any content, reference or path", async t => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const secrets = ["hunter2-secret", "c2VjcmV0LWltYWdl", "selection-secret", "secret.txt", "secret-from-guest"];
  const f = fixture();
  try {
    await settle();
    const locked = "剪贴板被其他程序占用 C:\\Users\\me\\secret.txt";
    f.lock(locked); f.host({ text: "hunter2-secret" });
    await f.controller.poll(); f.lock(""); f.wait(clipboardContentDelay(1)); await f.controller.poll();
    for (const content of [{ text: "hunter2-secret guest" }, { png: "c2VjcmV0LWltYWdl" }, { files: "selection-secret" }]) {
      f.lock(locked); f.guest(content); await settle();
      f.lock(""); t.mock.timers.tick(clipboardContentDelay(1)); await settle();
      assert.deepEqual(f.held(), content);
    }
    f.guest({ error: "secret-from-guest /home/me/secret.txt" });
    f.failRead("/tmp/secret.txt"); f.host({ files: "selection-secret" });
    await assert.rejects(f.controller.sync());
    assert.deepEqual(f.reports, [
      "clipboard: host to guest, unknown content, read failed: busy",
      "clipboard: host to guest, text, 14 characters, shared after 1 failures",
      "clipboard: guest to host, text, 20 characters, write failed: busy",
      "clipboard: guest to host, text, 20 characters, shared after 1 failures",
      "clipboard: guest to host, image, about 12 bytes, write failed: busy",
      "clipboard: guest to host, image, about 12 bytes, shared after 1 failures",
      "clipboard: guest to host, files, write failed: busy",
      "clipboard: guest to host, files, shared after 1 failures",
      "clipboard: guest to host, unknown content, read failed: unknown",
      "clipboard: host to guest, unknown content, read failed: unknown",
    ]);
    for (const secret of secrets) assert.equal(f.reports.join("\n").includes(secret), false, secret);
  } finally { f.controller.dispose(); }
});
