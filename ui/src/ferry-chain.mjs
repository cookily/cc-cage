import { exitRegion, pickRelay } from "./relay-pick.mjs";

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
// anywhere), then each with its second best, and so on. At most maxRelays
// relays per exit and maxTries pairs in all, since each try applies a route.
export function chainCandidates({ exits, candidates, results, maxRelays = 3, maxTries = 8 }) {
  const lists = (exits || []).map(({ node, info }) => {
    const region = exitRegion(info || { name: node.name });
    const picks = [];
    while (picks.length < maxRelays) {
      const pick = pickRelay({ region, candidates, results, exclude: picks.map((p) => p.node.id) });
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

// routeIs: the applied route is exactly relay → exit.
export function routeIs(proxy, { relay, exit }) {
  const route = proxy?.route || [];
  return route.length === 2 && route[0] === relay.node.id && route[1] === exit.id;
}

// applyWorkingChain applies each pair in turn and keeps the first whose exit
// answers through its relay; null when none does. An apply job that ran and
// failed (jobEnded: with the environment running, the job checks the network
// through the new chain) is that pair's failure; any other failure to apply
// (another job running) stops the search. After a failed job the pair is
// probed only when inEffect says the route is the pair's: a job refused
// before applying, or rolled back, leaves the previous route, whose exit
// may answer and would be taken for this pair.
export async function applyWorkingChain({ pairs, apply, probe, inEffect = async () => true }) {
  for (const pair of pairs) {
    try {
      await apply(pair);
    } catch (e) {
      if (!e?.jobEnded) throw e;
      if (!(await inEffect(pair).catch(() => false))) continue;
    }
    try {
      await probe(pair);
      return pair;
    } catch {
      // The next pair.
    }
  }
  return null;
}

// restoreFerryChain builds the Ferry chain again from the relay subscription
// and the Ferry exits already imported, with no password: the relay nodes are
// measured, and each relay → exit pair is applied and tried through to the
// exit, the exit in use first. runJob(action, input) runs a proxy job and
// waits for it, throwing with jobEnded set when the job itself failed.
export async function restoreFerryChain(api, runJob) {
  const [proxy, known] = await Promise.all([api("/proxy"), api("/ferry")]);
  const sources = proxy?.sources || [];
  const relaySource = sources.find((source) => source.name === RELAY_SOURCE && source.remote) || null;
  const ferrySource = sources.find((source) => source.id && source.id === known?.source) || sources.find((source) => source.name === "Ferry" && source.remote) || null;
  if (!ferrySource) throw new Error("Ferry 账号没有可用出口");
  const ids = (relaySource?.nodes || []).filter((node) => !node.blocked_reason).map((node) => node.id).slice(0, 300);
  if (!ids.length) throw new Error("前置订阅没有可用节点");
  // Measuring needs the core: apply a relay node first when it is stopped.
  if (!proxy.running) await runJob("select", { node_id: ids[0] });
  const measured = await api("/proxy/delay", { node_ids: ids });
  const exitNode = ferrySource.nodes.find((node) => node.id === proxy.selected) || null;
  const exits = orderedExits(ferrySource.nodes, known?.exits || [], exitNode);
  if (!exits.length) throw new Error("Ferry 账号没有可用出口");
  const pairs = chainCandidates({ exits, candidates: relaySource.nodes, results: measured.results || [] });
  if (!pairs.length) throw new Error("前置订阅没有可用节点");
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
  return chosen;
}
