import test from "node:test";
import assert from "node:assert/strict";
import { applyWorkingChain, chainCandidates, orderedExits } from "./ferry-chain.mjs";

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
