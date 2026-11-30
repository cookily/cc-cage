import test from "node:test";
import assert from "node:assert/strict";
import { FERRY_ROUTE_REMOVED_CONFIRM, ROUTE_REMOVED_CONFIRM, TOOL_CANCELED, reapplyNode, refreshSource, settleJob } from "./failure-flows.mjs";

// A fake /status that runs job "r1" for a given number of reads.
function backend(reads) {
  const calls = [];
  const api = async (path) => {
    calls.push(path);
    if (path !== "/status") throw new Error(path);
    reads -= 1;
    return { job: { id: "r1", running: reads > 0, error: "" } };
  };
  return { api, calls };
}

test("settleJob waits for the running job to end", async () => {
  const { api, calls } = backend(3);
  const job = await settleJob(api, 0);
  assert.equal(job?.id, "r1");
  assert.equal(job.running, false);
  assert.ok(calls.length >= 3);
});

test("settleJob returns at once when nothing runs", async () => {
  const { api, calls } = backend(0);
  assert.equal(await settleJob(api), null);
  assert.deepEqual(calls, ["/status"]);
});

// A fake backend for reapplyNode: GET /proxy returns proxy, POST /proxy/route
// records its body and starts job "a1", which has ended.
function proxyBackend(proxy) {
  const posted = [];
  const api = async (path, body) => {
    if (path === "/proxy") return proxy;
    if (path === "/proxy/route") { posted.push(body); return { id: "a1" }; }
    if (path === "/status") return { job: { id: "a1", running: false, error: "" } };
    throw new Error(path);
  };
  return { api, posted };
}

test("reapplyNode sends a fixed chain as node IDs", async () => {
  const { api, posted } = proxyBackend({ route: ["relay", "exit"], port: 7890 });
  await reapplyNode(api);
  assert.deepEqual(posted, [{ node_ids: ["relay", "exit"], port: 7890 }]);
});

test("reapplyNode sends a chain with an auto 前置 as hops, not the group's name", async () => {
  const { api, posted } = proxyBackend({
    route: ["CAGE-RELAY-0", "exit"],
    route_hops: [{ relay: { strategy: "url-test", source_id: "air" } }, { node_id: "exit" }],
    port: 7890,
  });
  await reapplyNode(api);
  assert.deepEqual(posted, [{ hops: [{ relay: { strategy: "url-test", source_id: "air" } }, { node_id: "exit" }], port: 7890 }]);
});

test("reapplyNode falls back to the selected node", async () => {
  const { api, posted } = proxyBackend({ selected: "exit", port: 7890 });
  await reapplyNode(api);
  assert.deepEqual(posted, [{ node_ids: ["exit"], port: 7890 }]);
});

// A fake backend for refreshSource: the first update drops a node of the
// applied route (recovery proxy-route-removed); confirming it with
// confirm_refresh succeeds.
function refreshBackend() {
  const posted = [];
  let last = null;
  const api = async (path, body) => {
    if (path === "/proxy/refresh") {
      posted.push(body);
      last = body.confirm_refresh
        ? { id: "u" + posted.length, running: false, error: "" }
        : { id: "u" + posted.length, running: false, error: "更新订阅失败", recovery: "proxy-route-removed" };
      return { id: last.id };
    }
    if (path === "/status") return { job: last };
    throw new Error(path);
  };
  return { api, posted };
}

test("refreshSource asks before an update that drops the applied route, then disconnects", async () => {
  const { api, posted } = refreshBackend();
  const asked = [];
  const job = await refreshSource(api, "air", false, false, async (options) => { asked.push(options); return true; });
  assert.deepEqual(asked, [ROUTE_REMOVED_CONFIRM]);
  assert.deepEqual(posted, [
    { id: "air", host_download: false, via_node: false },
    { id: "air", confirm_refresh: "u1" },
  ]);
  assert.equal(job.error, "");
  assert.equal(job.routeDropped, true);
});

test("refreshSource keeps the route when the user declines", async () => {
  const { api, posted } = refreshBackend();
  assert.equal(await refreshSource(api, "air", true, false, async () => false), TOOL_CANCELED);
  assert.deepEqual(posted, [{ id: "air", host_download: true, via_node: false }]);
});

test("refreshSource without a confirmation keeps the update refused", async () => {
  const { api, posted } = refreshBackend();
  await assert.rejects(refreshSource(api, "air"), (error) => error.jobEnded === true);
  assert.equal(posted.length, 1);
});

// A fake backend with a Ferry chain (a 前置 node, then a Ferry exit) whose
// 前置 node the airport subscription dropped. vmRunning: the environment
// runs but is not ready (an install that failed after the VM started).
function ferryBackend({ vmRunning = false, known = {} } = {}) {
  // A relay in the exit's region is kept at once (applyWorkingChain).
  const relays = [{ id: "au", name: "🇦🇺 AU 01" }, { id: "jp", name: "🇯🇵 JP" }];
  const proxy = {
    running: true, selected: "ss", route: ["gone", "ss"],
    sources: [
      { id: "air", name: "前置订阅", remote: true, nodes: relays },
      { id: "f", name: "Ferry", remote: true, nodes: [{ id: "ss", name: "🇦🇺 AU" }] },
    ],
  };
  const posted = [];
  let last = null, id = 0;
  const api = async (path, body) => {
    if (path === "/proxy") return proxy;
    if (path === "/ferry") return { source: "f", exits: [{ name: "🇦🇺 AU", region: "AU" }], ...known };
    if (path === "/proxy/delay" && body.node_ids) return { results: [{ node_id: "au", delay: 80 }, { node_id: "jp", delay: 120 }] };
    if (path === "/proxy/delay") return { delay: 200 };
    if (path === "/status") return { job: last, vm_running: vmRunning, ready: false };
    if (path === "/proxy/refresh" || path === "/proxy/route" || path === "/start" || path === "/safety/check") {
      posted.push([path, body]);
      if (path === "/proxy/route") { proxy.route = body.node_ids; proxy.selected = body.node_ids.at(-1); }
      id += 1;
      last = path === "/proxy/refresh" && !body.confirm_refresh
        ? { id: "j" + id, running: false, error: "更新订阅失败", recovery: "proxy-route-removed" }
        : { id: "j" + id, running: false, error: "" };
      return { id: last.id };
    }
    throw new Error(path);
  };
  const paths = () => posted.map(([path, body]) => path + " " + (body?.confirm_refresh || (body?.node_ids || []).join(">") || body?.id || ""));
  return { api, paths };
}

// The confirmation says the chain is paired again, and after the update it
// is, from the updated nodes (restoreFerry).
test("refreshSource pairs a Ferry chain again after the confirmed update", async () => {
  const { api, paths } = ferryBackend();
  const asked = [];
  const job = await refreshSource(api, "air", false, false, async (options) => { asked.push(options); return true; });
  assert.deepEqual(asked, [FERRY_ROUTE_REMOVED_CONFIRM]);
  assert.deepEqual(paths(), ["/proxy/refresh air", "/proxy/refresh j1", "/proxy/route au>ss"]);
  assert.equal(job.ferryRepaired, true);
  assert.equal(job.routeDropped, undefined);
});

// In the first-run wizard (recheck false) the chain is paired again only:
// a running environment that is not ready is not started (cage-4d).
test("refreshSource in the wizard pairs the Ferry chain again without starting the environment", async () => {
  const wizard = ferryBackend({ vmRunning: true });
  await refreshSource(wizard.api, "air", false, false, async () => true, { recheck: false });
  assert.deepEqual(wizard.paths(), ["/proxy/refresh air", "/proxy/refresh j1", "/proxy/route au>ss"]);
  // Elsewhere the network is checked again after the repair.
  const workbench = ferryBackend({ vmRunning: true });
  await refreshSource(workbench.api, "air", false, false, async () => true);
  assert.equal(workbench.paths().at(-1), "/start ");
});

// An account Ferry no longer serves is not a chain to pair again: the plain
// confirmation, and the route stays dropped.
test("refreshSource keeps the plain confirmation when Ferry no longer serves the account", async () => {
  for (const known of [{ account_off: "disabled" }, { revoked: 1 }, { subscription_off: true }]) {
    const { api, paths } = ferryBackend({ known });
    const asked = [];
    const job = await refreshSource(api, "air", false, false, async (options) => { asked.push(options); return true; });
    assert.deepEqual(asked, [ROUTE_REMOVED_CONFIRM], JSON.stringify(known));
    assert.equal(job.routeDropped, true);
    assert.deepEqual(paths(), ["/proxy/refresh air", "/proxy/refresh j1"]);
  }
});
