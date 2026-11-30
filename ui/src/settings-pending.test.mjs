import test from "node:test";
import assert from "node:assert/strict";
import { followSaved, pendingSummary } from "./settings-pending.mjs";

test("the submit bar names what is pending", () => {
  const current = { dns_url: "https://1.1.1.1/dns-query", timezone: "Asia/Tokyo", auto_timezone: false, keyboard: "mac" };
  assert.equal(pendingSummary({ ...current }, current, null), "");
  assert.equal(pendingSummary({ ...current, dns_url: "https://dns.example/dns-query" }, current, null), "加密 DNS");
  assert.equal(pendingSummary({ ...current, timezone: "Europe/Paris" }, current, { summary: "出口 日本 01" }), "出口 日本 01 · 时区 Europe/Paris");
  assert.equal(pendingSummary({ ...current, dns_url: "x", timezone: "Europe/Paris", keyboard: "windows", clock_12_hour: true }, current, { summary: "出口 日本 01" }),
    "出口 日本 01 · 加密 DNS · 时区 Europe/Paris · 等 2 项");
});

test("settings the backend changed reach the draft unless the user changed them", () => {
  const unbound = { mode: "dynamic", scope: "country" };
  const bound = { mode: "dynamic", scope: "country", country_code: "PH" };
  const saved = { exit_policy: unbound, timezone: "Asia/Tokyo", dns_url: "https://1.1.1.1/dns-query" };
  // The start bound the new node's rule and moved the zone: nothing is pending.
  const backend = { ...saved, exit_policy: bound, timezone: "Asia/Manila" };
  const draft = { ...saved };
  const followed = followSaved(draft, saved, backend);
  assert.deepEqual(followed, backend);
  assert.equal(pendingSummary(followed, backend, null), "");
  // An edit stays the user's, and stays pending.
  const edited = { ...saved, exit_policy: { mode: "dynamic", scope: "any" }, dns_url: "https://dns.example/dns-query" };
  const kept = followSaved(edited, saved, backend);
  assert.deepEqual(kept.exit_policy, { mode: "dynamic", scope: "any" });
  assert.equal(kept.dns_url, "https://dns.example/dns-query");
  assert.equal(kept.timezone, "Asia/Manila");
  // Spellings of the same rule are not a change; nothing new, the same draft.
  assert.equal(followSaved(draft, saved, { ...saved, exit_policy: { mode: "dynamic", scope: "country", country_code: "" } }), draft);
  assert.equal(followSaved(draft, saved, saved), draft);
  // A setting the backend added appears in the draft.
  assert.equal(followSaved(draft, saved, { ...saved, auto_timezone: true }).auto_timezone, true);
});
