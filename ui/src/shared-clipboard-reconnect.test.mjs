import test from "node:test";
import assert from "node:assert/strict";
import { clipboardContentDelay, clipboardMemory, shareClipboard } from "./shared-clipboard.mjs";

// A host clipboard, the relay and a guest with its displays, in mocked time.
// The guest follows bridge() in shared-clipboard.py. `guest: "old"` has none
// of its features, and `relay: "old"` drops the fields it does not know.
// No real clipboard is used.
const turns = async () => { for (let i = 0; i < 8; i++) await new Promise(setImmediate); };
const same = (a, b) => JSON.stringify(a) === JSON.stringify(b);
const body = ({ text, png, files }) => text !== undefined ? { text } : png !== undefined ? { png } : files !== undefined ? { files } : {};

const reported = [];
function world(t, { guest = "new", relay = "new", displays = 1, host = { text: "start" }, memory = {} } = {}) {
  t.mock.timers.enable({ apis: ["setTimeout", "setInterval", "Date"] });
  const w = { revision: 1, host, locked: false, connects: 0, sent: [], writes: [], notices: [], released: [], reads: [], active: false,
    offline: false, holds: () => false, refuses: () => false, held: [], outbound: [], late: false, references: 0,
    displays: Array.from({ length: displays }, () => ({})) };
  const modern = guest === "new" && relay === "new";
  const connect = () => {
    w.connects++;
    const bridge = { initialized: false, last: undefined, copies: 0 };
    const s = { readyState: 0 };
    const emit = value => {
      const { copy, ...older } = value;
      const passed = relay === "old" ? older : value;
      w.outbound.push(passed);
      setTimeout(() => { if (s.readyState === 1) s.onmessage({ data: JSON.stringify(passed) }); }, 10);
    };
    const copied = content => {
      if (!bridge.initialized || same(content, bridge.last)) return;
      const number = guest === "new" ? { copy: ++bridge.copies } : {};
      if (content.private) { bridge.last = {}; emit({ error: "too large", ...number }); return; }
      bridge.last = content;
      const shared = content.files ? { files: `copy-${++w.references}` } : content;
      for (const display of w.displays) {
        if (!same(display.content, content) || content.files) { display.content = content; display.owner = "bridge"; }
      }
      emit({ ...shared, ...number });
    };
    const take = message => {
      const { serial, resume, fill, seen } = message, content = body(message);
      const answer = () => emit({ ack: serial });
      if (w.holds(content, message)) { w.held.push(answer); return; }
      if (guest === "new" && resume) {
        bridge.initialized = true;
        bridge.last = fill ? content : {};
        for (const display of w.displays) {
          if (!display.content) {
            if (fill) { display.content = content; display.owner = "bridge"; }
          } else if (!same(display.content, content)) copied(display.content);
        }
        answer();
        return;
      }
      if (guest === "new" && seen !== undefined && seen < bridge.copies) { answer(); return; }
      bridge.initialized = true;
      if (w.refuses(content)) { emit({ error: "refused", ...(guest === "new" ? { serial } : {}) }); return; }
      bridge.last = content;
      for (const display of w.displays) { display.content = content; display.owner = "bridge"; }
      answer();
    };
    s.send = text => {
      const message = JSON.parse(text);
      const { seen, resume, fill, ...older } = message;
      w.sent.push({ ...body(message), ...(resume ? { resume } : {}), ...(fill ? { fill } : {}) });
      setTimeout(() => { if (s.readyState === 1) take(relay === "old" ? older : message); }, 10);
    };
    s.close = () => {
      if (s.readyState >= 2) return;
      s.readyState = 2;
      setTimeout(() => {
        s.readyState = 3;
        // What the bridge put on a display goes away with it.
        for (const display of w.displays) if (display.owner === "bridge") { delete display.content; delete display.owner; }
        s.onclose?.();
      }, 1);
    };
    s.copied = copied; s.emit = emit;
    w.socket = s;
    setTimeout(() => {
      if (s.readyState !== 0) return;
      if (w.offline) { s.close(); return; }
      s.readyState = 1; s.onopen?.();
      emit({ hello: { version: 1, os: "linux", session: `session-${w.connects}`, formats: ["text", "png", "files"], available: true,
        ...(modern ? { features: ["refusals", "copies", "resume"] } : {}) } });
    }, 10);
    return s;
  };
  w.open = () => {
    w.controller = shareClipboard({
      connect, memory, now: () => Date.now(), report: text => reported.push(text),
      onStatus: text => w.notices.push(text), setActive: value => { w.active = value; },
      native: async (action, value) => {
        if (action === "clipboardRevision") return w.revision;
        if (action === "clipboardSyncRelease") { w.released.push(value.files); return; }
        if (action === "clipboardSyncCancel") return;
        if (w.locked) throw new Error("OpenClipboard failed");
        if (action === "clipboardSyncRead") {
          w.reads.push(value?.defer_files ? "deferred" : "read");
          if (w.host.files && value?.defer_files) return { revision: w.revision, files_pending: true };
          return w.host.files ? { revision: w.revision, files: `upload-${++w.references}` } : { ...w.host, revision: w.revision };
        }
        if (value.revision !== w.revision) return { superseded: true, revision: w.revision };
        w.host = body(value); w.writes.push(w.host);
        return { revision: ++w.revision };
      },
    });
  };
  w.copyOnHost = content => { w.host = content; w.revision++; };
  w.copyInGuest = (content, display = 0) => {
    w.displays[display] = { content, owner: "app" };
    if (w.socket.readyState === 1) w.socket.copied(content);
  };
  w.held_ = () => w.displays.map(display => display.content);
  w.wait = async ms => {
    await turns();
    for (let passed = 0; passed < ms; passed += 10) { t.mock.timers.tick(10); await turns(); }
  };
  w.lose = async () => { w.offline = true; w.socket.close(); await w.wait(100); };
  w.reconnect = async () => { w.offline = false; await w.wait(6000); };
  w.open();
  t.after(() => { w.controller.dispose(); });
  return w;
}

test("a copy made in the guest while disconnected is not replaced by unchanged host content", async t => {
  for (const content of [{ text: "guest copy" }, { png: "guest image" }]) {
    await t.test(Object.keys(content)[0], async t => {
      const w = world(t, { displays: 2 });
      await w.wait(1000);
      w.copyOnHost({ text: "host copy" }); await w.wait(1000);
      await w.lose();
      w.copyInGuest(content, 1);
      await w.reconnect();
      assert.deepEqual(w.host, content);
      assert.deepEqual(w.held_(), [content, content]);
      assert.equal(w.active, true);
    });
  }
});

test("host content rewritten while disconnected is still unchanged", async t => {
  const w = world(t);
  await w.wait(1000);
  await w.lose();
  w.copyInGuest({ text: "guest copy" });
  w.copyOnHost({ text: "start" });
  await w.reconnect();
  assert.deepEqual([w.host, ...w.held_()], [{ text: "guest copy" }, { text: "guest copy" }]);
});

test("a new host copy while disconnected wins on both sides", async t => {
  const w = world(t, { displays: 2 });
  await w.wait(1000);
  await w.lose();
  w.copyInGuest({ text: "guest copy" }, 1);
  w.copyOnHost({ text: "newer host copy" });
  await w.reconnect();
  assert.deepEqual([w.host, ...w.held_()], Array(3).fill({ text: "newer host copy" }));
});

test("reconnecting restores empty displays and keeps what an application still holds", async t => {
  for (const content of [{ text: "shared" }, { png: "shared image" }]) {
    await t.test(Object.keys(content)[0], async t => {
      const w = world(t, { displays: 2 });
      await w.wait(1000);
      w.copyInGuest(content, 0); await w.wait(1000);
      const writes = w.writes.length;
      await w.lose();
      assert.deepEqual(w.held_(), [content, undefined]);
      await w.reconnect();
      assert.deepEqual(w.held_(), [content, content]);
      assert.equal(w.displays[0].owner, "app", "its own formats are kept");
      assert.equal(w.writes.length, writes, "nothing was copied");
      assert.deepEqual(w.sent.at(-1), { ...content, resume: true, fill: true });
    });
  }
});

test("a copy made in the guest while another desktop was shown is kept", async t => {
  const w = world(t, { memory: clipboardMemory("desktop-a") });
  await w.wait(1000);
  w.controller.dispose(); await w.wait(100);
  w.copyInGuest({ text: "copied meanwhile" });
  assert.equal(clipboardMemory("desktop-a"), clipboardMemory("desktop-a"));
  assert.notEqual(clipboardMemory("desktop-a"), clipboardMemory("desktop-b"));
  w.open(); await w.wait(3000);
  assert.deepEqual([w.host, ...w.held_()], [{ text: "copied meanwhile" }, { text: "copied meanwhile" }]);
});

test("the content kept for other desktops is limited", () => {
  const first = clipboardMemory("limited-0");
  for (let i = 1; i <= 8; i++) clipboardMemory(`limited-${i}`);
  assert.notEqual(clipboardMemory("limited-0"), first);
});

// An older connection sends the host content. It worked before, and it must
// go on working, also when only the relay is older.
for (const versions of [{ guest: "old" }, { relay: "old" }]) {
  test(`sharing works with an older ${Object.keys(versions)[0]}`, async t => {
    const w = world(t, versions);
    await w.wait(1000);
    for (const content of [{ text: "guest text" }, { png: "guest image" }]) {
      w.copyInGuest(content); await w.wait(1000);
      assert.deepEqual(w.host, content);
    }
    w.copyOnHost({ png: "host image" }); await w.wait(1000);
    assert.deepEqual(w.held_(), [{ png: "host image" }]);
    await w.lose(); await w.reconnect();
    assert.deepEqual(w.held_(), [{ png: "host image" }], "the host content is sent again");
    assert.equal(w.sent.some(message => message.resume), false);
    assert.equal(w.active, true);
    w.copyInGuest({ text: "after reconnecting" }); await w.wait(1000);
    assert.deepEqual(w.host, { text: "after reconnecting" });
  });
}

test("an unreadable host clipboard does not empty the guest's when connecting", async t => {
  const w = world(t);
  w.locked = true;
  w.displays[0] = { content: { text: "in the guest" }, owner: "app" };
  await w.wait(1000);
  assert.deepEqual(w.held_(), [{ text: "in the guest" }]);
  assert.deepEqual(w.sent, [{ resume: true }]);
  assert.equal(w.active, true);
  w.copyInGuest({ text: "copied now" }); await w.wait(1000);
  w.locked = false; await w.wait(6000);
  assert.deepEqual([w.host, ...w.held_()], [{ text: "copied now" }, { text: "copied now" }]);
});

test("an unreadable host clipboard does not replace a guest copy when reconnecting", async t => {
  for (const [name, changedWhile] of [["before the loss", "connected"], ["during the loss, unchanged content", "disconnected"]]) {
    await t.test(name, async t => {
      const w = world(t);
      await w.wait(1000);
      const lockHost = () => { w.locked = true; w.copyOnHost(changedWhile === "connected" ? { text: "older host copy" } : { text: "start" }); };
      if (changedWhile === "connected") { lockHost(); await w.wait(1000); }
      await w.lose();
      if (changedWhile === "disconnected") lockHost();
      w.copyInGuest({ text: "newer guest copy" });
      await w.reconnect();
      assert.deepEqual(w.held_(), [{ text: "newer guest copy" }]);
      w.locked = false; await w.wait(30000);
      assert.deepEqual([w.host, ...w.held_()], [{ text: "newer guest copy" }, { text: "newer guest copy" }]);
    });
  }
});

// The guest reports a copy again that it held before the connection ended.
test("a guest copy that waited before reconnecting does not replace a newer host copy", async t => {
  for (const [name, content] of [["readable", { text: "newer host copy" }], ["too large", { text: "x".repeat(2 * 1024 * 1024 + 1) }]]) {
    await t.test(name, async t => {
      const w = world(t);
      await w.wait(1000);
      w.locked = true;
      w.copyInGuest({ text: "older guest copy" }); await w.wait(1000);
      w.copyOnHost(content); await w.wait(1000);
      await w.lose(); await w.reconnect();
      w.locked = false; await w.wait(30000);
      assert.deepEqual(w.host, content);
      assert.deepEqual(w.writes, []);
    });
  }
});

test("a guest copy that cannot be shared stays newest only if it was, and is named once", async t => {
  const w = world(t, { displays: 2 });
  await w.wait(1000);
  w.copyInGuest({ text: "shared" }, 1); await w.wait(1000);
  w.copyInGuest({ private: true }, 0); await w.wait(1000);
  const notices = w.notices.length;
  await w.lose(); await w.reconnect();
  assert.deepEqual(w.displays[0].content, { private: true });
  assert.deepEqual(w.host, { text: "shared" });
  assert.equal(w.notices.length, notices, "it is not named again");
  // The host copies while disconnected, and the connection ends once more
  // before that copy arrives.
  await w.lose();
  w.copyOnHost({ text: "newer host copy" });
  w.holds = content => content.text === "newer host copy";
  w.offline = false; await w.wait(3000);
  assert.equal(w.sent.at(-1).text, "newer host copy");
  await w.lose(); w.holds = () => false; await w.reconnect();
  assert.deepEqual([w.host, ...w.held_()], Array(3).fill({ text: "newer host copy" }));
});

test("guest copies and host content that cross leave the guest's copy on both sides", async t => {
  for (const content of [{ text: "guest copy" }, { png: "guest image" }, { private: true }]) {
    await t.test(Object.keys(content)[0], async t => {
      const w = world(t, { displays: 2 });
      await w.wait(1000);
      w.copyOnHost({ text: "host copy" });
      for (let i = 0; i < 40 && w.sent.at(-1).text !== "host copy"; i++) await w.wait(10);
      w.copyInGuest(content, 0);
      await w.wait(2000);
      assert.deepEqual(w.displays[0].content, content);
      assert.deepEqual(w.host, content.private ? { text: "host copy" } : content);
      assert.equal(w.sent.filter(message => message.text === "host copy").length, 1);
      let pasted = false;
      w.controller.sync().then(() => { pasted = true; });
      await w.wait(100);
      assert.equal(pasted, true);
      assert.deepEqual(w.displays[0].content, content, "a paste uses the newer copy");
    });
  }
});

test("a guest copy that cannot be shared does not fail a paste of host content", async t => {
  const w = world(t);
  await w.wait(1000);
  w.holds = content => content.text === "to paste";
  w.copyOnHost({ text: "to paste" });
  let outcome = "waiting";
  w.controller.sync().then(() => { outcome = "pasted"; }, error => { outcome = error.message; });
  await w.wait(100);
  w.socket.emit({ error: "too large", copy: 1 });
  await w.wait(100);
  assert.equal(outcome, "waiting");
  assert.equal(w.notices.length, 1, "the failed copy is named");
  w.held.splice(0).forEach(answer => answer());
  await w.wait(100);
  assert.equal(outcome, "pasted");
  assert.equal(w.connects, 1);
});

// An older guest keeps the files it refused until its connection ends.
test("only refused files make the connection to an older guest start again", async t => {
  for (const [guest, connects] of [["old", 2], ["new", 1]]) {
    await t.test(guest, async t => {
      const w = world(t, { guest });
      await w.wait(1000);
      w.refuses = content => Boolean(content.files) || content.png === "refused image";
      w.copyOnHost({ png: "refused image" }); await w.wait(1000);
      w.copyInGuest({ private: true }); await w.wait(1000);
      assert.equal(w.connects, 1);
      w.copyOnHost({ files: ["/host/file"] }); await w.wait(1000);
      await assert.rejects(Promise.all([w.controller.sync(), w.wait(100)]), /^Error: 粘贴失败，原因是环境无法接收这份内容。解决建议：重新复制。$/);
      await w.wait(5000);
      assert.equal(w.connects, connects);
      assert.equal(w.active, true);
      assert.deepEqual(w.released, ["upload-1"]);
    });
  }
});

test("files are not taken for the same selection after reconnecting", async t => {
  const w = world(t);
  await w.wait(1000);
  w.copyInGuest({ files: ["/guest/first"] }); await w.wait(1000);
  assert.deepEqual(w.host, { files: "copy-1" });
  await w.lose();
  w.references = 0;
  w.copyInGuest({ files: ["/guest/second"] });
  await w.reconnect();
  assert.equal(w.writes.length, 2, "the reference has the same name, but is another selection");
  // After one more connection, host files wait for a paste as before.
  await w.lose(); await w.reconnect();
  assert.equal(w.reads.includes("read"), false);
  assert.deepEqual(w.held_().map(content => body(content || {}).text || ""), [""]);
  await Promise.all([w.controller.sync(), w.wait(100)]);
  assert.equal(w.reads.at(-1), "read");
});

test("a host selection of files still clears older guest content, without reading the files", async t => {
  const w = world(t, { displays: 2 });
  await w.wait(1000);
  w.copyInGuest({ text: "older guest copy" }); await w.wait(1000);
  await w.lose();
  w.copyOnHost({ files: ["/host/file"] });
  await w.reconnect();
  assert.deepEqual(w.held_(), [{ text: "" }, { text: "" }]);
  assert.equal(w.reads.includes("read"), false);
});

// Content that takes the guest more than 8 seconds made the connection start
// again without end, and nothing was shared in either direction.
for (const guest of ["new", "old"]) {
  test(`host content that times out twice in a row waits, with ${guest === "new" ? "a current" : "an older"} guest`, async t => {
    const w = world(t, { guest, host: { png: "slow image" } });
    w.holds = content => content.png === "slow image";
    await w.wait(60000);
    assert.equal(w.connects, 3);
    assert.equal(w.active, true);
    w.copyInGuest({ text: "guest copy" }); await w.wait(1000);
    assert.deepEqual([w.host, ...w.held_()], [{ text: "guest copy" }, { text: "guest copy" }]);
    await w.wait(60000);
    assert.equal(w.connects, 3);
    w.copyOnHost({ text: "next host copy" }); await w.wait(1000);
    assert.deepEqual(w.held_(), [{ text: "next host copy" }]);
  });
}

test("slow host content counts as shared once the guest acknowledges it", async t => {
  const w = world(t, { host: { png: "slow image" } });
  w.holds = content => content.png === "slow image";
  await w.wait(60000);
  const sent = w.sent.length;
  w.held.at(-1)();
  await w.wait(100);
  await Promise.all([w.controller.sync(), w.wait(100)]);
  await w.wait(clipboardContentDelay(8));
  assert.equal(w.sent.length, sent, "it is not sent again");
  assert.equal(w.connects, 3);
});

test("one lost acknowledgement reconnects and sends the content again", async t => {
  for (const guest of ["new", "old"]) {
    for (const lost of ["first message", "host copy"]) {
      await t.test(`${guest} guest, ${lost}`, async t => {
        const w = world(t, { guest });
        let pending = true;
        const matches = (content, message) => lost === "host copy" ? content.text === "second" : Boolean(message.resume) || content.text === "start";
        w.holds = (content, message) => pending && matches(content, message) && !(pending = false);
        await w.wait(1000);
        if (lost === "host copy") w.copyOnHost({ text: "second" });
        await w.wait(15000);
        assert.equal(w.connects, 2);
        assert.equal(w.active, true);
        assert.deepEqual(w.held_(), [w.host]);
      });
    }
  }
});

test("the log says when the connection ends and when sharing works again", async t => {
  const w = world(t);
  await w.wait(1000);
  reported.length = 0;
  await w.lose(); await w.wait(5000); await w.reconnect();
  assert.equal(reported[0], "clipboard: the connection ended");
  assert.match(reported[1], /^clipboard: shared again after \d+ reconnects$/);
  assert.equal(reported.length, 2, "failed attempts in between are not logged one by one");
});

test("a reconnect with nothing new to share does not lengthen the next pause", async t => {
  const w = world(t);
  await w.wait(1000);
  for (let lost = 1; lost <= 4; lost++) {
    w.socket.close();
    await w.wait(2000);
    assert.equal(w.connects, lost + 1);
    assert.equal(w.active, true, `not connected again after loss ${lost}`);
    assert.deepEqual(w.held_(), [{ text: "start" }]);
  }
});
