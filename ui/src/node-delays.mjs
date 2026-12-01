import { translate } from "./message-catalog.mjs";

// Nodes timed at the same time, as the backend's own pool does.
const WORKERS = 4;

// SETTLE_MS is how long the other nodes get once one works.
export const SETTLE_MS = 5000;

// TEST_LIMIT_MS bounds a test in which no node answers: 300 of them would
// take about 12 minutes.
export const TEST_LIMIT_MS = 120_000;

// noWorkingNode says none of total nodes works, and how many were tested when
// the time limit ended the test before the others.
export const noWorkingNode = (tested, total) => tested < total
  ? translate("前置订阅没有可用节点（已测 {0}/{1} 个）", tested, total)
  : translate("前置订阅没有可用节点");

// measureNodes times nodes, each in its own request, in the order given. A
// node that does not answer takes 10 seconds, and a request forwarded to the
// backend fails after 30 seconds without a reply: one request for all of them
// failed although some worked (2026-12-01).
//
// It stops settle ms after the first node that works, and after limit ms (0:
// no such stop). The requests still waiting are then cancelled, and their
// nodes are in no result. The reply is as POST /api/proxy/delay's for several
// nodes: { results: [{ node_id, delay, target } | { node_id, error }], best }.
//
// The backend answers 400 only for a node that does not work. Anything else
// (the backend is gone or locked, the computer's network, the core, the view
// was switched) says nothing about the nodes: it ends the test, and is thrown
// when no node has worked.
export async function measureNodes(api, ids, { settle = SETTLE_MS, limit = TEST_LIMIT_MS, alive = () => true, onResult } = {}) {
  const controller = new AbortController();
  const { signal } = controller;
  const results = [];
  const timers = [];
  let next = 0;
  let best = null;
  let failure = null;
  let end;
  const ended = new Promise((resolve) => { end = resolve; });
  const stop = () => { controller.abort(); end(); };
  const work = async () => {
    while (next < ids.length && !signal.aborted && alive()) {
      const id = ids[next++];
      let result;
      try {
        const answer = await api("/proxy/delay", { node_id: id }, undefined, {}, { signal });
        result = { node_id: id, delay: answer.delay, target: answer.target };
      } catch (error) {
        if (signal.aborted) return;
        if (error?.status !== 400) {
          failure = error;
          stop();
          return;
        }
        result = { node_id: id, error: error.message };
      }
      if (signal.aborted) return;
      results.push(result);
      onResult?.(result);
      if (!(result.delay > 0)) continue;
      if (!best && settle) timers.push(setTimeout(stop, settle));
      if (!best || result.delay < best.delay) best = result;
    }
  };
  if (limit) timers.push(setTimeout(stop, limit));
  await Promise.race([Promise.all(Array.from({ length: Math.min(WORKERS, ids.length) }, work)), ended]);
  timers.forEach((timer) => clearTimeout(timer));
  if (!best && failure) throw failure;
  return { results, best: best?.node_id || "" };
}

// loadNodes applies one node so that the core runs with the current nodes,
// which is what measuring them needs; false when that node itself does not
// work. With the environment running, the job also checks the network through
// it, and a failed check leaves the core running with it applied: the other
// nodes can be measured all the same.
export async function loadNodes(api, runJob, id) {
  try {
    await runJob("select", { node_id: id });
    return true;
  } catch (error) {
    if (!error?.jobEnded) throw error;
    const proxy = await api("/proxy").catch(() => null);
    if (!proxy?.running || proxy.selected !== id) throw error;
    return false;
  }
}
