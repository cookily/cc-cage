import { loadNodes, measureNodes, noWorkingNode } from "./node-delays.mjs";
import { exitRegion, nearestFirst, pickRelay } from "./relay-pick.mjs";
import { hopsFromProxy } from "./relay-group.mjs";

// ferryUsageExpired: the subscription's Subscription-Userinfo expire is past.
// Ferry still serves the subscription of an expired or disabled user
// (disabled: expire=1), but its nodes refuse them.
export function ferryUsageExpired(usage, now = Date.now()) {
  const at = Number(/(?:^|;\s*)expire=(\d+)/.exec(usage || "")?.[1] || 0);
  return at > 0 && at * 1000 <= now;
}

// RELAY_SOURCE is the name the Ferry steps import the relay subscription as
// (the backend's ferryRelaySourceName).
export const RELAY_SOURCE = "前置订阅";

// A relay can reach the internet on its own and still not carry a Ferry exit:
// an airport node may refuse the exit's port, or break its protocol (a VLESS
// Reality exit behind some airport nodes, 2026-11-29). So a chain is applied
// and tried through to the exit before it is kept.

// orderedExits: the usable nodes of the Ferry source, in the order Ferry
// lists its exits (with Ferry's info, for the region), then the others.
// first, when given, goes before all of them.
export function orderedExits(nodes, exits = [], first = null) {
  const usable = (nodes || []).filter((node) => !node.blocked_reason);
  const out = [];
  const add = (node, info = null) => {
    if (node && !out.some((item) => item.node.id === node.id)) out.push({ node, info });
  };
  if (first) add(usable.find((node) => node.id === first.id), (exits || []).find((exit) => exit.name === first.name));
  for (const exit of exits || []) add(usable.find((node) => node.name === exit.name), exit);
  for (const node of usable) add(node);
  return out;
}

// chainCandidates: the relay → exit pairs to try, round by round: each exit
// in order with its best relay (the fastest working one in its region, else
// the nearest region's, see pickRelay), then each with its second best, and
// so on. Relays outside the exit's region spread over regions, nearest first.
// At most maxRelays relays per exit and maxTries pairs in all, since each try
// applies a route.
export function chainCandidates({ exits, candidates, results, maxRelays = 3, maxTries = 8 }) {
  const lists = (exits || []).map(({ node, info }) => {
    const region = exitRegion(info || { name: node.name });
    const picks = [];
    while (picks.length < maxRelays) {
      const avoidRegions = picks.filter((p) => !p.sameRegion && p.region).map((p) => p.region);
      const pick = pickRelay({ region, candidates, results, exclude: picks.map((p) => p.node.id), avoidRegions });
      if (!pick) break;
      picks.push(pick);
    }
    return { exit: node, region, picks };
  });
  const pairs = [];
  for (let round = 0; round < maxRelays; round++) {
    for (const { exit, region, picks } of lists) {
      if (picks[round] && pairs.length < maxTries) pairs.push({ relay: picks[round], exit, region });
    }
  }
  return pairs;
}

const exitRegions = (exits) => exits.map(({ node, info }) => exitRegion(info || { name: node.name }));

// The first run measures the relays before it knows the exits, and stops soon
// after one works. measureNearExits then measures the others for at most this
// long, the ones nearest to the exits first, and returns all the results.
const NEAR_LIMIT_MS = 10_000;
export async function measureNearExits(api, { exits, candidates, results }) {
  const measured = new Set(results.map((result) => result.node_id));
  const others = (candidates || []).filter((node) => !node.blocked_reason && !measured.has(node.id));
  if (!others.length) return results;
  const ids = nearestFirst(exitRegions(exits), others).map((node) => node.id);
  const more = await measureNodes(api, ids, { limit: NEAR_LIMIT_MS });
  return [...results, ...more.results];
}

// routeIs: the applied route is exactly relay → exit.
export function routeIs(proxy, { relay, exit }) {
  const route = proxy?.route || [];
  return route.length === 2 && route[0] === relay.node.id && route[1] === exit.id;
}

// applyWorkingChain applies each pair in turn and keeps the first whose exit
// answers through its relay; null when none does. A relay outside the exit's
// region is not kept at once: up to compare relays of that exit are tried
// and the one whose whole chain answers fastest (the probe's delay) is
// applied again and kept, since the way on from the relay to the exit counts
// as much as the way to it. An apply job that ran and
// failed (jobEnded: with the environment running, the job checks the network
// through the new chain) is that pair's failure; any other failure to apply
// (another job running) stops the search. After a failed job the pair is
// probed only when inEffect says the route is the pair's: a job refused
// before applying, or rolled back, leaves the previous route, whose exit
// may answer and would be taken for this pair.
export async function applyWorkingChain({ pairs, apply, probe, inEffect = async () => true, compare = 3 }) {
  // tryPair: the chain's delay through to the exit, or null.
  const tryPair = async (pair) => {
    try {
      await apply(pair);
    } catch (e) {
      if (!e?.jobEnded) throw e;
      if (!(await inEffect(pair).catch(() => false))) return null;
    }
    try {
      const answer = await probe(pair);
      return Number.isFinite(answer?.delay) && answer.delay > 0 ? answer.delay : Infinity;
    } catch {
      return null;
    }
  };
  for (const [i, pair] of pairs.entries()) {
    const delay = await tryPair(pair);
    if (delay === null) continue;
    if (pair.relay.sameRegion || compare <= 1) return pair;
    // Other relays of the same exit from other regions, nearest first.
    const answered = [{ pair, delay }];
    let lastTried = pair;
    for (const other of pairs.slice(i + 1)) {
      if (answered.length >= compare) break;
      if (other.exit.id !== pair.exit.id || other.relay.sameRegion) continue;
      lastTried = other;
      const otherDelay = await tryPair(other);
      if (otherDelay !== null) answered.push({ pair: other, delay: otherDelay });
    }
    const best = answered.reduce((a, b) => (b.delay < a.delay ? b : a));
    // The route now is the last one tried: the fastest goes back on.
    if (best.pair !== lastTried) await apply(best.pair);
    return { ...best.pair, chainDelay: Number.isFinite(best.delay) ? best.delay : undefined };
  }
  return null;
}

// restoreFerryChain builds the Ferry chain again from the relay subscription
// and the Ferry exits already imported, with no password: the relay nodes are
// measured, and each relay → exit pair is applied and tried through to the
// exit, the exit in use first. runJob(action, input) runs a proxy job and
// waits for it, throwing with jobEnded set when the job itself failed.
// alive false: the page was left, so a test still running ends and nothing
// more is applied.
export async function restoreFerryChain(api, runJob, { alive = () => true } = {}) {
  const [proxy, known] = await Promise.all([api("/proxy"), api("/ferry")]);
  const sources = proxy?.sources || [];
  const relaySource = sources.find((source) => source.name === RELAY_SOURCE && source.remote) || null;
  const ferrySource = sources.find((source) => source.id && source.id === known?.source) || sources.find((source) => source.name === "Ferry" && source.remote) || null;
  if (!ferrySource) throw new Error("Ferry 账号没有可用出口");
  const relays = (relaySource?.nodes || []).filter((node) => !node.blocked_reason);
  if (!relays.length) throw new Error("前置订阅没有可用节点");
  const exitNode = ferrySource.nodes.find((node) => node.id === proxy.selected) || null;
  const exits = orderedExits(ferrySource.nodes, known?.exits || [], exitNode);
  if (!exits.length) throw new Error("Ferry 账号没有可用出口");
  const ids = nearestFirst(exitRegions(exits), relays).map((node) => node.id).slice(0, 300);
  // Measuring needs the core: apply a relay node first when it is stopped.
  if (!proxy.running) await loadNodes(api, runJob, ids[0]);
  const measured = await measureNodes(api, ids, { alive });
  if (!alive()) throw new DOMException("The page was left", "AbortError");
  const pairs = chainCandidates({ exits, candidates: relaySource.nodes, results: measured.results });
  if (!pairs.length) throw new Error(noWorkingNode(measured.results.length, ids.length));
  const chosen = await applyWorkingChain({
    pairs,
    apply: ({ relay, exit }) => runJob("route", { node_ids: [relay.node.id, exit.id] }),
    probe: ({ exit }) => api("/proxy/delay", { node_id: exit.id }),
    inEffect: async (pair) => routeIs(await api("/proxy"), pair),
  });
  if (!chosen) {
    // Keep the network working through the best relay alone.
    await runJob("select", { node_id: pairs[0].relay.node.id }).catch(() => {});
    throw new Error(`前置节点都连不上 Ferry 出口（试了 ${pairs.length} 个组合）`);
  }
  // A Ferry chain again: a 手动配置 chosen before is forgotten.
  chooseFerryManual(false);
  return chosen;
}

// ferryChainInUse: the applied route is a Ferry chain, a 前置 and then an
// exit of the Ferry source, and Ferry still lets this computer use it, as
// the card's canRestore and the backend's ferryRouteInUse read it: not after
// the account expired or was disabled, nor signed out of a limited account,
// nor on shared exits Ferry no longer serves. The Ferry source is the one
// ferry.json names (known.source), else one named Ferry.
export function ferryChainInUse(proxy, known) {
  const sources = proxy?.sources || [];
  const ferrySource = sources.find((source) => source.id && source.id === known?.source) || sources.find((source) => source.name === "Ferry" && source.remote);
  if (!ferrySource || ferryUsageExpired(ferrySource.usage) || known?.account_off || known?.revoked || known?.subscription_off) return false;
  // proxy.route names an auto 前置 by its core group: read the saved hops.
  const route = hopsFromProxy(proxy) || proxy?.route || [];
  return Boolean(proxy?.selected && route.length > 1 && (ferrySource.nodes || []).some((node) => node.id === proxy.selected));
}

// ferryStoppedPartWay: a 从 Ferry 配置 stopped part way — the relay
// subscription it imports is there, and the route does not end at a node of
// the Ferry source. The first-run wizard's 网络代理 then opens on the Ferry
// card (proxy-settings.jsx).
// The Ferry source is the one ferry.json names (sourceId, from /api/ferry),
// else one named Ferry, as everywhere else.
export function ferryStoppedPartWay(proxy, sourceId = "", storage = globalThis.localStorage) {
  if (ferryManualChosen(storage)) return false;
  const sources = proxy?.sources || [];
  if (!sources.some((source) => source.name === RELAY_SOURCE && source.remote && source.nodes?.length)) return false;
  const ferry = sources.find((source) => sourceId && source.id === sourceId) || sources.find((source) => source.name === "Ferry" && source.remote);
  return !ferry?.nodes?.some((node) => node.id === proxy.selected);
}

// 手动配置 after the chain failed is the user's own choice: the wizard then
// opens 网络代理 as usual, not on the Ferry card. A Ferry chain that comes
// together later forgets it.
const MANUAL_KEY = "cage.ferry-manual";
export function chooseFerryManual(chosen, storage = globalThis.localStorage) {
  try {
    if (chosen) storage?.setItem(MANUAL_KEY, "1");
    else storage?.removeItem(MANUAL_KEY);
  } catch { /* Not kept: the wizard opens on the Ferry card. */ }
}
export function ferryManualChosen(storage = globalThis.localStorage) {
  try { return storage?.getItem(MANUAL_KEY) === "1"; } catch { return false; }
}
