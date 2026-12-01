import assert from "node:assert/strict";
import test from "node:test";
import { changeAccountRoute, ferryNode, nodeName, startLoginOnRoute, viaChoices, viaForExit, viaUsable } from "./account-exit.mjs";

const sources = [
  { id: "airport", name: "iKuuu", nodes: [{ id: "hk", name: "香港 01" }, { id: "old", name: "台湾", blocked_reason: "legacy" }] },
  { id: "own", name: "自建", nodes: [{ id: "vps", name: "VPS 日本" }] },
  { id: "ferry", name: "Ferry", ferry: true, nodes: [{ id: "us", name: "洛杉矶" }] },
];

test("Ferry exits are known by their source", () => {
  assert.equal(ferryNode(sources, "us"), true);
  assert.equal(ferryNode(sources, "vps"), false);
  assert.equal(ferryNode(sources, ""), false);
});

test("a 前置 is any node but the exit itself, Ferry's and blocked ones", () => {
  const choices = viaChoices(sources, "vps");
  assert.deepEqual(choices.map((s) => s.id), ["airport"]);
  assert.deepEqual(choices[0].nodes.map((n) => n.id), ["hk"]);
  assert.deepEqual(viaChoices(sources, "hk").map((s) => s.id), ["own"]);
});

test("the draft keeps its 前置 when the exit changes, and asks again when it cannot", () => {
  assert.equal(viaForExit(sources, "vps", "hk"), "hk");
  assert.equal(viaForExit(sources, "hk", "hk"), ""); // the exit itself
  assert.equal(viaForExit(sources, "vps", "old"), ""); // blocked since
  assert.equal(viaForExit(sources, "vps", "gone"), "");
  assert.equal(viaForExit(sources, "us", "hk"), null); // Ferry's
  assert.equal(viaForExit(sources, "", "hk"), null); // the environment's
  assert.equal(viaForExit(sources, "vps", null), null); // off
  assert.equal(viaUsable(sources, "vps", "hk"), true);
  assert.equal(viaUsable(sources, "vps", "old"), false);
  assert.equal(viaUsable(sources, "vps", ""), false);
});

const asks = () => Object.assign(new Error("confirm"), { recovery: "account-route-confirm" });

test("a route that restarts the core is sent again only after the user agreed, then waited for", async () => {
  const sent = [];
  const waited = [];
  const flow = (agree, result = { apply_job: "job-1" }, job = {}) => ({
    send: async (input) => { sent.push(input); if (!input.confirm_apply) throw asks(); return result; },
    confirm: async () => agree,
    waitJob: async (id) => { waited.push(id); return job; },
  });
  assert.equal(await changeAccountRoute(flow(false), { id: "a" }), false);
  assert.deepEqual(sent, [{ id: "a" }]);
  assert.deepEqual(waited, []);
  assert.equal(await changeAccountRoute(flow(true), { id: "a" }), true);
  assert.deepEqual(sent.slice(1), [{ id: "a" }, { id: "a", confirm_apply: true }]);
  assert.deepEqual(waited, ["job-1"]);
  // Nothing to apply: no question, no wait.
  let asked = 0;
  assert.equal(await changeAccountRoute({ send: async () => ({}), confirm: async () => { asked += 1; return true; }, waitJob: async () => assert.fail("waited") }, {}), true);
  assert.equal(asked, 0);
  // A failed job and any other refusal are failures.
  await assert.rejects(changeAccountRoute(flow(true, { apply_job: "job-2" }, { error: "应用失败" }), {}), /应用失败/);
  await assert.rejects(changeAccountRoute({ send: async () => { throw new Error("请先关闭该账号的终端"); }, confirm: async () => assert.fail("asked") }, {}), /请先关闭/);
});

test("a sign-in waits for its route to be applied, and starts only once the user agreed", async () => {
  const steps = [];
  let applied = false;
  const flow = (agree) => ({
    start: async () => { steps.push("start"); if (!applied) throw asks(); return { id: "t" }; },
    send: async (input) => { steps.push(input.confirm_apply ? "apply" : "ask"); if (!input.confirm_apply) throw asks(); return { apply_job: "j" }; },
    confirm: async () => { steps.push("confirm"); return agree; },
    waitJob: async () => { steps.push("wait"); applied = true; return {}; },
  });
  assert.equal(await startLoginOnRoute(flow(false)), null);
  assert.deepEqual(steps.splice(0), ["start", "confirm"]);
  // One question, though the backend refuses twice.
  assert.deepEqual(await startLoginOnRoute(flow(true)), { id: "t" });
  assert.deepEqual(steps.splice(0), ["start", "confirm", "ask", "apply", "wait", "start"]);
  assert.deepEqual(await startLoginOnRoute(flow(true)), { id: "t" });
  assert.deepEqual(steps, ["start"]);
});

test("nodes are named across sources", () => {
  assert.equal(nodeName(sources, "us"), "洛杉矶");
  assert.equal(nodeName(sources, "gone"), "");
});
