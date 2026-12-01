import test from "node:test";
import assert from "node:assert/strict";
import { RELAY_SOURCE, applyWorkingChain, chainCandidates, chooseFerryManual, ferryChainInUse, ferryStoppedPartWay, ferryUsageExpired, orderedExits, restoreFerryChain, routeIs } from "./ferry-chain.mjs";

// The customer's case (2026-11-29): Ferry lists its VLESS exit first, which
// no paid airport node carries; the Shadowsocks exit works.
const ferryNodes = [
  { id: "vless", name: "🇦🇺 AU" },
  { id: "ss", name: "🇦🇺 AU · SS" },
  { id: "old", name: "🇯🇵 JP", blocked_reason: "已停用" },
];
const ferryExits = [{ name: "🇦🇺 AU", region: "AU" }, { name: "🇦🇺 AU · SS", region: "AU" }];
const relays = [
  { id: "au", name: "🇦🇺 澳大利亚Y01" },
  { id: "hk", name: "🇭🇰 香港Y02 | IEPL" },
  { id: "jp", name: "🇯🇵 日本Y01 | IEPL" },
  { id: "dead", name: "🇦🇺 澳大利亚Y02" },
];
const results = [
  { node_id: "au", delay: 134 },
  { node_id: "hk", delay: 72 },
  { node_id: "jp", delay: 121 },
  { node_id: "dead", error: "测速超时" },
];

test("exits keep Ferry's order, blocked ones are left out, and the one in use can go first", () => {
  assert.deepEqual(orderedExits(ferryNodes, ferryExits).map((e) => e.node.id), ["vless", "ss"]);
  assert.equal(orderedExits(ferryNodes, ferryExits)[0].info.region, "AU");
  assert.deepEqual(orderedExits(ferryNodes, ferryExits, ferryNodes[1]).map((e) => e.node.id), ["ss", "vless"]);
  assert.deepEqual(orderedExits(ferryNodes, []).map((e) => e.node.id), ["vless", "ss"]);
});

test("pairs go round by round: every exit with its best relay before any second best", () => {
  const pairs = chainCandidates({ exits: orderedExits(ferryNodes, ferryExits), candidates: relays, results });
  assert.deepEqual(pairs.map((p) => `${p.relay.node.id}>${p.exit.id}`), [
    "au>vless", "au>ss", // the same-region relay first
    "hk>vless", "hk>ss", // then the fastest anywhere
    "jp>vless", "jp>ss",
  ]);
  assert.equal(pairs[0].relay.sameRegion, true);
  assert.equal(pairs[2].relay.sameRegion, false);
  assert.equal(chainCandidates({ exits: orderedExits(ferryNodes, ferryExits), candidates: relays, results, maxTries: 3 }).length, 3);
  assert.deepEqual(chainCandidates({ exits: orderedExits(ferryNodes, ferryExits), candidates: relays, results: [] }), []);
});

test("the first pair whose exit answers is kept", async () => {
  const pairs = chainCandidates({ exits: orderedExits(ferryNodes, ferryExits), candidates: relays, results });
  const applied = [];
  const chosen = await applyWorkingChain({
    pairs,
    apply: async ({ relay, exit }) => applied.push(`${relay.node.id}>${exit.id}`),
    probe: async ({ exit }) => { if (exit.id === "vless") throw new Error("测速超时"); },
  });
  assert.deepEqual(applied, ["au>vless", "au>ss"]);
  assert.equal(chosen.relay.node.id, "au");
  assert.equal(chosen.exit.id, "ss");
});

test("no working pair gives null after trying them all; a failed apply stops the search", async () => {
  const pairs = chainCandidates({ exits: orderedExits(ferryNodes, ferryExits), candidates: relays, results });
  let tries = 0;
  assert.equal(await applyWorkingChain({ pairs, apply: async () => tries++, probe: async () => { throw new Error("x"); } }), null);
  assert.equal(tries, pairs.length);
  await assert.rejects(applyWorkingChain({ pairs, apply: async () => { throw new Error("任务被占用"); }, probe: async () => {} }), /任务被占用/);
});

test("an apply job that ran and failed (its network check) is that pair's failure", async () => {
  const pairs = chainCandidates({ exits: orderedExits(ferryNodes, ferryExits), candidates: relays, results });
  const chosen = await applyWorkingChain({
    pairs,
    apply: async ({ exit }) => { if (exit.id === "vless") throw Object.assign(new Error("联网检查未通过"), { jobEnded: true }); },
    probe: async ({ exit }) => { if (exit.id === "vless") throw new Error("REALITY 认证失败"); },
  });
  assert.equal(chosen.exit.id, "ss");
});

// A route job refused before applying (or rolled back) leaves the previous
// route: its exit may answer, but that is not this pair working.
test("a failed apply that left another route in place is not probed", async () => {
  const pairs = chainCandidates({ exits: orderedExits(ferryNodes, ferryExits), candidates: relays, results });
  let route = ["old"];
  const probed = [];
  const chosen = await applyWorkingChain({
    pairs,
    apply: async ({ relay, exit }) => {
      if (exit.id === "vless") throw Object.assign(new Error("节点校验失败"), { jobEnded: true });
      route = [relay.node.id, exit.id];
    },
    probe: async (pair) => { probed.push(pair.exit.id); },
    inEffect: async (pair) => routeIs({ route }, pair),
  });
  assert.deepEqual(probed, ["ss"]);
  assert.equal(chosen.exit.id, "ss");
  assert.equal(routeIs({ route: ["au", "ss"] }, pairs[1]), true);
  assert.equal(routeIs({ route: ["ss"] }, pairs[1]), false);
});

// No relay in the exit's region: the nearest regions' relays are each tried
// through to the exit and the fastest whole chain is kept, applied again.
test("without a relay in the exit's region the fastest whole chain of the nearest relays is kept", () => {
  const exits = orderedExits([{ id: "ss", name: "🇦🇺 AU · SS" }], [{ name: "🇦🇺 AU · SS", region: "AU" }]);
  const relays = [
    { id: "us", name: "🇺🇸 美国 01" }, { id: "hk", name: "🇭🇰 香港 01" },
    { id: "sg", name: "🇸🇬 新加坡 01" }, { id: "jp", name: "🇯🇵 日本 01" },
  ];
  const measured = [{ node_id: "us", delay: 60 }, { node_id: "hk", delay: 72 }, { node_id: "sg", delay: 98 }, { node_id: "jp", delay: 121 }];
  const pairs = chainCandidates({ exits, candidates: relays, results: measured });
  assert.deepEqual(pairs.map((p) => p.relay.node.id), ["sg", "hk", "jp"]);
  const chain = { sg: 300, hk: 260, jp: 410 };
  return (async () => {
    const applied = [];
    const chosen = await applyWorkingChain({
      pairs,
      apply: async ({ relay }) => applied.push(relay.node.id),
      probe: async ({ relay }) => ({ delay: chain[relay.node.id] }),
    });
    assert.equal(chosen.relay.node.id, "hk");
    assert.equal(chosen.chainDelay, 260);
    // Each tried once, then the fastest applied again (Japan was the last on).
    assert.deepEqual(applied, ["sg", "hk", "jp", "hk"]);
    // A relay in the exit's region is kept at once, as before.
    const same = chainCandidates({ exits, candidates: [...relays, { id: "au", name: "🇦🇺 悉尼 01" }], results: [...measured, { node_id: "au", delay: 150 }] });
    applied.length = 0;
    const kept = await applyWorkingChain({ pairs: same, apply: async ({ relay }) => applied.push(relay.node.id), probe: async () => ({ delay: 500 }) });
    assert.equal(kept.relay.node.id, "au");
    assert.deepEqual(applied, ["au"]);
  })();
});

// The restore without a password, on the customer's case: the VLESS exit in
// use fails, the Shadowsocks one works.
test("restoreFerryChain keeps the first pair that answers, the exit in use first", async () => {
  const proxy = {
    running: true, selected: "vless",
    sources: [
      { id: "r", name: "前置订阅", remote: true, nodes: relays },
      { id: "f", name: "Ferry", remote: true, nodes: ferryNodes },
    ],
  };
  const jobs = [];
  const api = async (path, body) => {
    if (path === "/proxy") return proxy;
    if (path === "/ferry") return { source: "f", exits: ferryExits };
    if (path === "/proxy/delay") {
      const relay = results.find((r) => r.node_id === body.node_id);
      if (relay?.delay) return relay;
      if (relay || body.node_id === "vless") throw Object.assign(new Error("测速失败：连接节点或前置失败"), { status: 400 });
      return { delay: 300 };
    }
    throw new Error(path);
  };
  const chosen = await restoreFerryChain(api, async (action, input) => { jobs.push([action, ...(input.node_ids || [input.node_id])].join(" ")); });
  assert.deepEqual(jobs, ["route au vless", "route au ss"]);
  assert.equal(chosen.exit.id, "ss");

  // Nothing answers: the best relay alone keeps the network, and it says so.
  jobs.length = 0;
  const dead = async (path, body) => (path === "/proxy/delay" && ferryNodes.some((node) => node.id === body.node_id) ? Promise.reject(new Error("x")) : api(path, body));
  await assert.rejects(restoreFerryChain(dead, async (action, input) => { jobs.push([action, ...(input.node_ids || [input.node_id])].join(" ")); }), /前置节点都连不上 Ferry 出口（试了 6 个组合）/);
  assert.equal(jobs.at(-1), "select au");
});

test("restoreFerryChain applies nothing once its page was left", async () => {
  const proxy = {
    running: true, selected: "vless",
    sources: [
      { id: "r", name: "前置订阅", remote: true, nodes: relays },
      { id: "f", name: "Ferry", remote: true, nodes: ferryNodes },
    ],
  };
  let alive = true;
  const measured = [];
  const jobs = [];
  const api = async (path, body) => {
    if (path === "/proxy") return proxy;
    if (path === "/ferry") return { source: "f", exits: ferryExits };
    measured.push(body.node_id);
    alive = false;
    return { delay: 50 };
  };
  await assert.rejects(restoreFerryChain(api, async (action) => { jobs.push(action); }, { alive: () => alive }), { name: "AbortError" });
  assert.deepEqual(jobs, []);
  assert.ok(measured.length > 0 && measured.length <= 4);
});

test("a Ferry first run stopped part way: the relay imported, the route not at a Ferry exit", () => {
  const relay = { name: RELAY_SOURCE, remote: true, nodes: [{ id: "r1" }] };
  const ferry = { name: "Ferry", remote: true, nodes: [{ id: "f1" }] };
  assert.equal(ferryStoppedPartWay({ sources: [relay], selected: "r1" }), true);
  assert.equal(ferryStoppedPartWay({ sources: [relay, ferry], selected: "r1" }), true);
  assert.equal(ferryStoppedPartWay({ sources: [relay, ferry], selected: "f1" }), false);
  assert.equal(ferryStoppedPartWay({ sources: [{ name: "机场", remote: true, nodes: [{ id: "x" }] }], selected: "x" }), false);
  assert.equal(ferryStoppedPartWay(null), false);
  // 手动配置 chosen: the wizard opens as usual; a chain made later forgets it.
  const kept = new Map();
  const storage = { getItem: (k) => kept.get(k) ?? null, setItem: (k, v) => kept.set(k, v), removeItem: (k) => kept.delete(k) };
  chooseFerryManual(true, storage);
  assert.equal(ferryStoppedPartWay({ sources: [relay], selected: "r1" }, "", storage), false);
  chooseFerryManual(false, storage);
  assert.equal(ferryStoppedPartWay({ sources: [relay], selected: "r1" }, "", storage), true);
  // The Ferry source is the one ferry.json names, before one only named Ferry.
  const own = { id: "mine", name: "Ferry", remote: true, nodes: [{ id: "m1" }] };
  const real = { id: "ferry-src", name: "Ferry", remote: true, nodes: [{ id: "f2" }] };
  assert.equal(ferryStoppedPartWay({ sources: [relay, own, real], selected: "f2" }, "ferry-src", storage), false);
  assert.equal(ferryStoppedPartWay({ sources: [relay, own, real], selected: "m1" }, "ferry-src", storage), true);
});

// The chain in use: a 前置 (a node or an auto group in the saved hops) and a
// Ferry exit, on an account Ferry still serves (as the card's canRestore).
test("ferryChainInUse reads the saved hops and leaves out accounts Ferry no longer serves", () => {
  const sources = [{ id: "air", name: RELAY_SOURCE, remote: true, nodes: relays }, { id: "f", name: "Ferry", remote: true, nodes: ferryNodes }];
  const known = { source: "f" };
  assert.equal(ferryChainInUse({ sources, selected: "ss", route: ["au", "ss"] }, known), true);
  assert.equal(ferryChainInUse({ sources, selected: "ss", route: ["ss"] }, known), false);
  assert.equal(ferryChainInUse({ sources, selected: "au", route: ["hk", "au"] }, known), false);
  const auto = { sources, selected: "ss", route: ["CAGE-RELAY-0", "ss"], route_hops: [{ relay: { strategy: "url-test", source_id: "air" } }, { node_id: "ss" }] };
  assert.equal(ferryChainInUse(auto, known), true);
  for (const off of [{ account_off: "disabled" }, { revoked: 1 }, { subscription_off: true }]) {
    assert.equal(ferryChainInUse({ sources, selected: "ss", route: ["au", "ss"] }, { ...known, ...off }), false, JSON.stringify(off));
  }
  const expired = [sources[0], { ...sources[1], usage: "upload=0; download=0; expire=1" }];
  assert.equal(ferryChainInUse({ sources: expired, selected: "ss", route: ["au", "ss"] }, known), false);
  assert.equal(ferryUsageExpired("expire=1"), true);
  assert.equal(ferryUsageExpired("expire=4102444800"), false);
  assert.equal(ferryUsageExpired(""), false);
});
