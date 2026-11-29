import { exitRegion, pickRelay } from "./relay-pick.mjs";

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

// applyWorkingChain applies each pair in turn and keeps the first whose exit
// answers through its relay; null when none does. An apply that fails stops
// the search: it is not a property of the pair.
export async function applyWorkingChain({ pairs, apply, probe }) {
  for (const pair of pairs) {
    await apply(pair);
    try {
      await probe(pair);
      return pair;
    } catch {
      // The next pair.
    }
  }
  return null;
}
