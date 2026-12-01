// Account exits (账号出口) and their 前置 (user, 2026-12-01).
// - A Ferry exit always goes through the environment's 前置; no switch.
// - Any other node goes out directly unless 「需要前置」 is on; then the
//   account picks the 前置 from every node but the exit itself and Ferry's.
//   It stays when the exit changes, and is chosen again when it cannot.
// - A route the running core lacks is saved and applied only after the user
//   agreed: the core restarts, which drops every connection.

export function ferryNode(sources, id) {
  return Boolean(id) && sources.some((source) => source.ferry && source.nodes.some((node) => node.id === id));
}

export function nodeName(sources, id) {
  for (const source of sources) {
    const found = source.nodes.find((node) => node.id === id);
    if (found) return found.name;
  }
  return "";
}

// viaUsable: via can be the 前置 of exit (it may be blocked or removed since).
export function viaUsable(sources, exit, via) {
  return viaChoices(sources, exit).some((source) => source.nodes.some((node) => node.id === via));
}

// viaForExit is the draft's 前置 once its exit changes: null is off, "" is on
// with nothing chosen. Off with the environment's or a Ferry exit.
export function viaForExit(sources, exit, via) {
  if (!exit || ferryNode(sources, exit) || via === null) return null;
  return viaUsable(sources, exit, via) ? via : "";
}

// The backend changed nothing and asks for the user's consent first
// (accountRouteConfirm in account_network.go).
const asksToConfirm = (error) => error?.recovery === "account-route-confirm";

// changeAccountRoute sends a change of an account's route, asks first when
// the core must restart for it, and waits until the route is in. false: the
// user said no, and nothing changed.
export async function changeAccountRoute({ send, confirm, waitJob }, input = {}) {
  let reply;
  try {
    reply = await send(input);
  } catch (error) {
    if (!asksToConfirm(error)) throw error;
    if (!(await confirm())) return false;
    reply = await send({ ...input, confirm_apply: true });
  }
  const job = reply?.apply_job ? await waitJob(reply.apply_job) : null;
  if (job?.error) throw Object.assign(new Error(job.error), { failure: job.failure });
  return true;
}

// startLoginOnRoute starts the sign-in of an account to be added. When its
// route must go in first, that is done before the sign-in, which holds the
// lock the restart of the core needs. null: the user said no.
export async function startLoginOnRoute({ start, send, confirm, waitJob }) {
  try {
    return await start();
  } catch (error) {
    if (!asksToConfirm(error)) throw error;
  }
  // Already asked here, not again for the same route.
  if (!(await confirm())) return null;
  await changeAccountRoute({ send, confirm: async () => true, waitJob });
  return start();
}

// The nodes an account may use as the 前置 of exit, by source.
export function viaChoices(sources, exit) {
  return sources
    .filter((source) => !source.ferry)
    .map((source) => ({ ...source, nodes: source.nodes.filter((node) => node.id !== exit && !node.blocked_reason) }))
    .filter((source) => source.nodes.length > 0);
}
