import assert from "node:assert/strict";
import { chooseInline, createWorkbench } from "./workbench-fixture.mjs";

// Drives an account's exit and 前置 (card and 添加账号) against a stand-in for
// the backend's rules: a route the core lacks is refused until confirm_apply,
// then saved and applied by a job. Nothing here reaches a running Cage.
// With CAGE_SHOTS set to a folder, each state is saved there as an image.
const shots = process.env.CAGE_SHOTS || "";
const theme = process.env.CAGE_SHOTS_THEME || "light";
const { browser, page, state, errors } = await createWorkbench({ viewport: { width: 1180, height: 900 } });
await page.emulateMedia({ colorScheme: theme });

const sources = [
  { id: "airport", name: "机场", nodes: [
    { id: "hk", name: "香港 01" }, { id: "jp", name: "东京 02" }, { id: "old", name: "台湾 03", blocked_reason: "legacy" },
  ] },
  { id: "own", name: "自建", nodes: [{ id: "vps", name: "VPS 日本" }, { id: "vps2", name: "VPS 新加坡" }] },
  { id: "ferry", name: "Ferry", ferry: true, nodes: [{ id: "us", name: "洛杉矶" }] },
];
const account = { id: "a".repeat(24), number: 1, source: "managed", email: "work@example.test", status: "ready", enabled: true };
let applied = new Set();
let running = true;
let failJob = false;
let jobs = 0;
const changes = [];
const logins = [];
const key = (exit, via) => exit + ">" + via;
const missing = (exit, via) => running && exit && via && !applied.has(key(exit, via));
const refuse = (route) => route.fulfill({ status: 409, contentType: "text/plain; charset=utf-8", headers: { "X-Cage-Recovery": "account-route-confirm" }, body: "需要确认" });
const startJob = (pairs) => {
  const id = "route-job-" + ++jobs;
  state.status = { ...state.status, job: { id, kind: "proxy", running: true, message: "正在应用内置代理节点…" } };
  setTimeout(() => {
    if (!failJob) applied = new Set([...applied, ...pairs]);
    state.status = { ...state.status, job: { id, kind: "proxy", running: false, error: failJob ? "代理核心启动失败" : "" } };
  }, 900);
  return id;
};

await page.route("**/api/proxy", (route) => route.request().method() === "GET"
  ? route.fulfill({ json: { sources, selected: "us", route: ["hk", "us"], running: true, network_open: true, account_via: "香港 01" } })
  : route.fallback());
await page.route("**/api/claude-accounts*", async (route) => {
  const body = route.request().postDataJSON();
  let applyJob = "";
  if (body?.action === "update") {
    changes.push(body);
    const exit = body.proxy_node_id;
    const ferry = exit === "us";
    const via = !exit || ferry ? "" : body.proxy_via_id ?? account.proxy_via_id ?? "";
    if (missing(exit, via) && !body.confirm_apply) return refuse(route);
    Object.assign(account, { proxy_node_id: exit, proxy_via_id: via });
    if (missing(exit, via)) applyJob = startJob([key(exit, via)]);
  } else if (body?.action === "login_exit") {
    changes.push(body);
    if (missing(body.proxy_node_id, body.proxy_via_id)) {
      if (!body.confirm_apply) return refuse(route);
      applyJob = startJob([key(body.proxy_node_id, body.proxy_via_id)]);
    }
  }
  return route.fulfill({ json: {
    accounts: [{ ...account, route_pending: Boolean(missing(account.proxy_node_id, account.proxy_via_id)) }],
    detection_status: "signed_out", scheduling: { mode: "balanced", switch_policy: "ask" }, apply_job: applyJob || undefined,
  } });
});
await page.route("**/api/terminals", (route) => {
  const body = route.request().postDataJSON();
  if (!body) return route.fulfill({ json: [] });
  logins.push(body);
  if (missing(body.login_proxy_node, body.login_proxy_via)) return refuse(route);
  return route.fulfill({ json: { id: "t".repeat(24), kind: "claude-login", claude_account_id: "", closed: false } });
});

let step = 0;
const shot = async (name) => {
  if (!shots) return;
  await page.waitForTimeout(250);
  await page.screenshot({ path: `${shots}/${theme}-${String(++step).padStart(2, "0")}-${name}.png`, animations: "disabled" });
};

try {
  state.status = { ...state.status, ready: true, vm_running: true, account_desktops_supported: true };
  await page.reload(); // reads the nodes above
  await page.getByRole("button", { name: "Claude 账号管理", exact: true }).click();
  const card = page.getByRole("article", { name: /work@example\.test/ });
  await card.waitFor();
  await card.getByRole("button", { name: /设置|配置/ }).first().click();
  const exit = card.getByRole("combobox", { name: /的代理节点$/ });
  const via = card.getByRole("combobox", { name: /的前置$/ });
  const toggle = card.getByRole("switch", { name: "需要前置" });
  const dialog = page.getByRole("dialog").filter({ hasText: "应用账号线路？" });
  // Whatever the state, the fields on the left stay level with the ones beside them.
  const levels = () => card.evaluate((el) => {
    const top = (selector) => Math.round(el.querySelector(selector).getBoundingClientRect().top);
    return [top(".claude-account-setting-form input"), top(".claude-config-route .inline-select-trigger"),
      top(".claude-profile-config > .claude-account-setting-form:last-child input"), top(".claude-config-via .inline-select-trigger")];
  });
  const level = async () => {
    const [name, exitTop, group, viaTop] = await levels();
    assert.ok(Math.abs(name - exitTop) <= 1 && Math.abs(group - viaTop) <= 1, `not level: ${[name, exitTop, group, viaTop]}`);
  };

  // An exit without a 前置 needs no restart: no question. The select stays,
  // disabled, and the switch is off.
  await chooseInline(exit, "vps");
  await toggle.waitFor();
  assert.equal(await toggle.isChecked(), false);
  assert.equal(await via.isDisabled(), true);
  assert.match(await via.textContent(), /未选择/);
  assert.deepEqual(changes.at(-1), { action: "update", id: account.id, proxy_node_id: "vps" });
  await shot("off");

  // Choosing: the select opens up, and the switch stays off until the route is in.
  await toggle.click();
  assert.equal(await via.isEnabled(), true);
  assert.equal(await toggle.isChecked(), false);
  await level();
  await shot("choosing");
  // Clicked again: back to off, nothing sent.
  const sent = changes.length;
  await toggle.click();
  assert.equal(await via.isDisabled(), true);
  assert.equal(changes.length, sent);

  // No: nothing changes, and the 前置 is still to be chosen.
  await toggle.click();
  await chooseInline(via, "hk");
  await dialog.waitFor();
  await shot("confirm");
  await dialog.getByRole("button", { name: "取消", exact: true }).click();
  await dialog.waitFor({ state: "hidden" });
  assert.equal(account.proxy_via_id, "");
  assert.equal(await toggle.isChecked(), false);
  assert.match(await via.textContent(), /未选择/);

  // Yes: saved, applied, and only then on.
  await chooseInline(via, "hk");
  await dialog.getByRole("button", { name: "应用", exact: true }).click();
  await card.getByText("正在应用…", { exact: true }).waitFor();
  assert.equal(await toggle.isChecked(), false);
  await level();
  await shot("applying");
  await card.getByText("正在应用…", { exact: true }).waitFor({ state: "hidden" });
  await page.waitForFunction((el) => el.checked, await toggle.elementHandle());
  assert.equal(account.proxy_via_id, "hk");
  await shot("on");

  // Another exit keeps the 前置, after a question for the new pair.
  await chooseInline(exit, "vps2");
  await dialog.getByRole("button", { name: "应用", exact: true }).click();
  await page.waitForFunction(() => document.querySelector(".claude-config-via input")?.checked);
  assert.deepEqual([account.proxy_node_id, account.proxy_via_id], ["vps2", "hk"]);
  assert.deepEqual(changes.filter((c) => !c.confirm_apply).at(-1), { action: "update", id: account.id, proxy_node_id: "vps2" });

  // The 前置 itself as the exit: chosen again before anything is saved, and
  // shown as not saved. Three ways lead back to the saved route: 「撤销修改」,
  // the switch, and the saved exit.
  const before = changes.length;
  const unsaved = card.getByText("未保存", { exact: true });
  for (const back of [
    () => card.getByRole("button", { name: "撤销修改", exact: true }).click(),
    () => toggle.click(),
    () => chooseInline(exit, "vps2"),
  ]) {
    assert.equal(await unsaved.count(), 0);
    await chooseInline(exit, "hk");
    await page.waitForFunction(() => /未选择/.test(document.querySelector(".claude-config-via")?.textContent || ""));
    assert.equal(await toggle.isChecked(), false);
    await unsaved.waitFor();
    await level();
    await shot("exit-is-relay");
    await back();
    await page.waitForFunction(() => document.querySelector(".claude-config-via input")?.checked);
    assert.equal(changes.length, before);
  }
  // 「不用前置」 saves the new exit at once, without a question.
  await chooseInline(exit, "hk");
  await unsaved.waitFor();
  await via.click();
  assert.equal(await page.getByRole("option").first().textContent(), "不用前置");
  await shot("exit-is-relay-list");
  await page.getByRole("option", { name: "不用前置", exact: true }).click();
  await unsaved.waitFor({ state: "hidden" });
  assert.deepEqual(changes.slice(before), [{ action: "update", id: account.id, proxy_node_id: "hk", proxy_via_id: "" }]);
  assert.equal(await via.isDisabled(), true);
  // With the switch just turned on, nothing has changed yet: it goes back off.
  await toggle.click();
  assert.equal(await unsaved.count(), 0);
  await chooseInline(via, "none");
  assert.equal(await via.isDisabled(), true);
  assert.equal(changes.length, before + 1);
  Object.assign(account, { proxy_node_id: "vps2", proxy_via_id: "hk" });

  // A 前置 blocked since is named, not shown as an ID.
  account.proxy_via_id = "old";
  applied.add(key("vps2", "old"));
  await page.getByRole("button", { name: "工作台", exact: true }).click();
  await page.getByRole("button", { name: "Claude 账号管理", exact: true }).click();
  await card.waitFor();
  await page.waitForFunction(() => [...document.querySelectorAll("article")].some((el) => el.textContent.includes("前置节点不可用 → VPS 新加坡")));
  await card.getByRole("button", { name: /设置|配置/ }).first().click();
  assert.match(await via.textContent(), /前置节点不可用/);
  await shot("relay-blocked");

  // A Ferry exit: the environment's 前置, no switch, no question.
  await chooseInline(exit, "us");
  await card.getByText("经 香港 01", { exact: true }).waitFor();
  assert.equal(await toggle.count(), 0);
  assert.equal(account.proxy_via_id, "");
  await shot("ferry");

  // A route that could not be applied: the switch stays off, with the state
  // and a button to apply it, which asks again.
  await chooseInline(exit, "vps");
  await toggle.click();
  await chooseInline(via, "jp");
  failJob = true;
  await dialog.getByRole("button", { name: "应用", exact: true }).click();
  await page.getByText("代理核心启动失败", { exact: false }).first().waitFor();
  await card.getByText("线路未应用", { exact: true }).waitFor();
  await page.waitForFunction(() => !document.querySelector(".claude-config-pending button")?.disabled);
  assert.equal(await toggle.isChecked(), false);
  await level();
  await shot("not-applied");
  // The 前置 can go without being applied first, and without a question.
  const pending = changes.length;
  await chooseInline(via, "none");
  await card.getByText("线路未应用", { exact: true }).waitFor({ state: "hidden" });
  assert.deepEqual(changes.slice(pending), [{ action: "update", id: account.id, proxy_node_id: "vps", proxy_via_id: "" }]);
  assert.equal(await dialog.count(), 0);
  assert.equal(await via.isDisabled(), true);
  await toggle.click();
  await chooseInline(via, "jp");
  await dialog.getByRole("button", { name: "应用", exact: true }).click();
  await card.getByText("线路未应用", { exact: true }).waitFor();
  await page.waitForFunction(() => !document.querySelector(".claude-config-pending button")?.disabled);
  failJob = false;
  await card.getByRole("button", { name: "应用", exact: true }).click();
  await dialog.getByRole("button", { name: "应用", exact: true }).click();
  await page.waitForFunction(() => document.querySelector(".claude-config-via input")?.checked);
  assert.equal(await card.getByText("线路未应用", { exact: true }).count(), 0);

  // 添加账号 with a new pair: the route goes in before the sign-in starts.
  await page.getByRole("button", { name: "添加账号", exact: true }).click();
  const menu = page.getByRole("menu", { name: "添加账号" });
  await menu.getByRole("menuitemradio", { name: "VPS 新加坡" }).click();
  // The switch is reached and toggled with the keyboard.
  await menu.getByRole("menuitemradio", { name: "VPS 新加坡" }).focus();
  const menuSwitch = menu.getByRole("switch", { name: "需要前置" });
  for (let i = 0; i < 12 && !(await menuSwitch.evaluate((el) => el === document.activeElement)); i++) await page.keyboard.press("ArrowDown");
  assert.equal(await menuSwitch.evaluate((el) => el === document.activeElement), true, "the arrow keys reach the switch");
  await page.keyboard.press("Space");
  assert.equal(await menuSwitch.isChecked(), true);
  const startLogin = menu.getByRole("menuitem", { name: "开始授权" });
  assert.equal(await startLogin.isDisabled(), true);
  const vias = menu.getByRole("group", { name: "前置", exact: true });
  await vias.getByRole("menuitemradio", { name: "香港 01" }).click();
  await shot("add-menu");
  // Another exit keeps it; the 前置 itself must be chosen again.
  await menu.getByRole("menuitemradio", { name: "VPS 日本" }).first().click();
  assert.equal(await vias.getByRole("menuitemradio", { name: "香港 01" }).getAttribute("aria-checked"), "true");
  await menu.locator(".claude-add-exits").getByRole("menuitemradio", { name: "香港 01", exact: true }).click();
  assert.equal(await startLogin.isDisabled(), true);
  await menu.getByRole("menuitemradio", { name: "VPS 新加坡" }).first().click();
  await vias.getByRole("menuitemradio", { name: "东京 02" }).click();
  await startLogin.click();
  await dialog.getByRole("button", { name: "应用", exact: true }).click();
  await page.getByText("正在等待 Claude 授权…", { exact: true }).waitFor();
  assert.deepEqual(logins.map((l) => [l.login_proxy_node, l.login_proxy_via]), [["vps2", "jp"], ["vps2", "jp"]]);
  assert.deepEqual(changes.at(-1), { action: "login_exit", proxy_node_id: "vps2", proxy_via_id: "jp", confirm_apply: true });
  assert.deepEqual(errors, []);
  console.log("account route smoke passed");
} finally {
  await browser.close();
}
