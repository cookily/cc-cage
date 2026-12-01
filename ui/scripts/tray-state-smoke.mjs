// What the pages tell the Windows tray (src/tray-state.mjs), and what the
// tray's commands do on each of them.
import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

const local = { mode: "local", desktop_gateway: true, connection_id: "local", client_platform: "windows", server_platform: "windows", connection: { state: "connected" } };
const idle = { environment: "unknown", status: "", network: "", workbench: false };
const ready = { ready: true, vm_running: true, safety: { gate: { mode: "open", until: new Date(Date.now() + 3600000).toISOString() } } };
const runningState = { environment: "running", status: "运行中", network: "外网已放行", workbench: true };
const stoppedState = { environment: "stopped", status: "已停止", network: "", workbench: true };
const lost = (route) => route.fulfill({ status: 502, contentType: "text/plain; charset=utf-8", body: "测试：连接中断" });

// Each scenario runs on its own; the process fails if any did.
const failures = [];
async function run(name, options, scenario) {
  const reports = [], actions = [];
  const { prepare, ...fixtureOptions } = options;
  const context = structuredClone(local);
  const fixture = await createWorkbench({
    waitForReady: false,
    clientContext: context,
    nativeRequest: async ({ action, environment, status, network, workbench }) => {
      actions.push(action);
      if (action !== "trayState") return null;
      reports.push({ environment, status, network, workbench });
      return true;
    },
    ...fixtureOptions,
    beforeNavigate: async (page, state) => {
      // The shell that has this tray is the Windows one.
      await page.addInitScript(() => Object.defineProperty(navigator, "platform", { get: () => "Win32" }));
      page.setDefaultTimeout(15000);
      await prepare?.(page, state);
    },
  });
  const { page, state } = fixture;
  // The tray shows expected, and stays there.
  const shows = async (expected) => {
    const same = () => JSON.stringify(reports.at(-1)) === JSON.stringify(expected);
    for (let tries = 0; tries < 80; tries++) {
      if (same()) {
        await page.waitForTimeout(150);
        if (same()) return;
      }
      await page.waitForTimeout(100);
    }
    assert.deepEqual(reports.at(-1), expected);
  };
  const command = (value) => page.evaluate((value) => window.cageNativeAction?.(value), value);
  const requested = (path) => state.requests.filter((request) => request.path === path && request.method === "POST").length;
  try {
    await scenario({ ...fixture, context, reports, actions, shows, command, requested });
    console.log("PASS: " + name);
  } catch (error) {
    failures.push(name);
    console.log(`FAIL: ${name}\n${error.message}\nreports: ${reports.map((report) => JSON.stringify(report)).join("\n         ")}`);
  } finally { await fixture.browser.close(); }
}

// Opening the page with the environment running must not show it stopped, and
// before the state is read the commands do nothing.
let release;
const held = new Promise((resolve) => { release = resolve; });
await run("loading says nothing is known, then running; commands wait for the state", {
  prepare: async (page, state) => {
    Object.assign(state.status, ready);
    await page.route("**/api/status", async (route) => { await held; return route.fallback(); });
  },
}, async ({ page, reports, shows, command, requested }) => {
  await page.getByText("正在连接工作区…").waitFor();
  await page.waitForTimeout(500);
  assert.deepEqual(reports.filter((report) => report.environment !== "unknown"), [], "a state before any was read");
  for (const name of ["startEnvironment", "stopEnvironment", "about"]) await command(name);
  assert.equal(requested("/start"), 0);
  release();
  await shows(runningState);
  assert.equal(await page.locator(".settings-page, [role=dialog]").count(), 0, "a command from before the state was read ran afterwards");
  assert.deepEqual(reports.filter((report) => !["unknown", "running"].includes(report.environment)), []);
  // The window asks again when it shows the page.
  const before = reports.length;
  await page.evaluate(() => window.dispatchEvent(new Event("cage-tray-state")));
  await shows(runningState);
  assert.equal(reports.length, before + 1);
  // Stopping still asks first.
  await command("stopEnvironment");
  const confirm = page.getByRole("dialog", { name: "停止当前环境？", exact: true });
  await confirm.getByRole("button", { name: "取消", exact: true }).click();
  assert.equal(requested("/stop"), 0);
  await command("about");
  await page.getByRole("region", { name: "关于 Cage lite", exact: true }).waitFor();
});

await run("a workbench that cannot load is an error, not a stopped environment", {
  prepare: (page) => page.route("**/api/settings", (route) => route.fulfill({ status: 500, contentType: "text/plain; charset=utf-8", body: "测试：设置读取失败" })),
}, async ({ page, reports, shows, command, requested }) => {
  await page.getByRole("heading", { name: "连接工作台", exact: true }).waitFor();
  await shows({ ...idle, environment: "error", status: "连接失败" });
  for (const name of ["startEnvironment", "stopEnvironment", "about"]) await command(name);
  assert.equal(requested("/start"), 0);
  assert.equal(await page.locator(".settings-page, [role=dialog]").count(), 0);
  assert.deepEqual(reports.filter((report) => report.environment === "stopped"), []);
});

await run("only a job that starts the environment shows as starting; others are busy", {}, async ({ page, state, shows }) => {
  await shows(stoppedState);
  state.status.job = { id: "subscription", kind: "proxy-update", running: true, message: "正在下载节点订阅" };
  await shows({ ...stoppedState, environment: "busy", status: "应用中" });
  await page.locator(".environment-status-line").getByText("应用中", { exact: true }).waitFor();
  // 恢复配置 and 应用资源配置 start a stopped environment too. Each comes after
  // another state, so that its own is the one seen.
  for (const kind of ["start", "restore", "resources"]) {
    state.status.job = { id: "subscription-" + kind, kind: "proxy-update", running: true, message: "正在下载节点订阅" };
    await shows({ ...stoppedState, environment: "busy", status: "应用中" });
    state.status.job = { id: "boot-" + kind, kind, running: true, message: "正在启动环境…" };
    await shows({ ...stoppedState, environment: "starting", status: "启动中" });
  }
  state.status.job = { id: "down", kind: "stop", running: true, message: "正在停止环境" };
  await shows({ ...stoppedState, environment: "stopping", status: "停止中" });
  state.status.job = { id: "down", kind: "stop", running: false };
  await shows(stoppedState);
});

await run("a lost connection is an error until it is back, and nothing is stopped meanwhile", {
  prepare: (page, state) => { Object.assign(state.status, ready); },
}, async ({ page, shows, command }) => {
  await shows(runningState);
  await page.route("**/api/status", lost);
  await shows({ environment: "error", status: "连接中断", network: "", workbench: true });
  await command("stopEnvironment");
  assert.equal(await page.getByRole("dialog").count(), 0, "停止环境 acted on a state that is not current");
  await page.unroute("**/api/status", lost);
  await shows(runningState);
});

await run("locking or signing out leaves no environment state behind", {
  prepare: (page, state) => { Object.assign(state.status, ready); },
}, async ({ page, state, shows, command }) => {
  await shows(runningState);
  state.account.unlocked = false;
  await page.getByRole("button", { name: "解锁 Cage lite", exact: true }).waitFor();
  await shows({ ...idle, status: "已锁定" });
  for (const name of ["startEnvironment", "stopEnvironment", "about"]) await command(name);
  assert.equal(await page.getByRole("dialog").count(), 0);
  // Stopped while locked: the state is read again after unlocking.
  Object.assign(state.status, { ready: false, vm_running: false, safety: undefined });
  state.account.unlocked = true;
  await shows(stoppedState);
  Object.assign(state.status, ready, { job: { id: "down", kind: "stop", running: true, message: "正在停止环境" } });
  await shows({ ...stoppedState, environment: "stopping", status: "停止中" });
  state.account.unlocked = false;
  await shows({ ...idle, status: "已锁定" });
});

await run("the lock screen, a lost connection on it, and no account yet", {
  prepare: (page, state) => { Object.assign(state.account, { unlocked: false, require_authentication: true }); },
}, async ({ page, state, reports, shows }) => {
  await shows({ ...idle, status: "已锁定" });
  assert.deepEqual(reports.filter((report) => report.environment !== "unknown"), []);
  await page.route("**/api/account", lost);
  await shows({ ...idle, environment: "error", status: "连接中断" });
  await page.unroute("**/api/account", lost);
  await shows({ ...idle, status: "已锁定" });
  Object.assign(state.account, { exists: false, username: "" });
  await shows({ ...idle, status: "首次设置" });
});

await run("first run names itself, and is busy while it works", {
  initialization: { required: true, tracked: true, started: true },
  prepare: async (page) => {
    await page.route("**/api/environment/storage", (route) => route.fulfill({ json: { directory: "/preview/cage-state", has_environment: false } }));
    await page.route("**/api/environment/guest-systems", (route) => route.fulfill({ json: { fresh: true, available: false } }));
  },
}, async ({ page, state, shows, command }) => {
  await page.getByRole("heading", { name: /^(系统与存储|安装与检查)$/ }).waitFor();
  await shows({ ...idle, status: "首次设置" });
  await command("about");
  state.status.job = { id: "install", kind: "start", running: true, message: "正在准备环境…" };
  await shows({ ...idle, environment: "busy", status: "首次设置" });
  state.status.job = { id: "install", kind: "start", running: false };
  await shows({ ...idle, status: "首次设置" });
  // A lost connection is named as the icon shows it.
  await page.route("**/api/status", lost);
  await shows({ ...idle, environment: "error", status: "连接中断" });
  await page.unroute("**/api/status", lost);
  await shows({ ...idle, status: "首次设置" });
});

await run("the page shown once the local workbench is lost is an error", {
  prepare: (page, state) => { Object.assign(state.status, ready); },
}, async ({ page, context, shows }) => {
  await shows(runningState);
  context.connection = { state: "failed", error_code: "connection_lost" };
  await page.getByRole("heading", { name: "重新连接本机工作台", exact: true }).waitFor();
  await shows({ ...idle, environment: "error", status: "连接中断" });
  context.connection = { state: "connected" };
  await shows(runningState);
});

await run("choosing an environment is not an error", {
  clientContext: { ...local, mode: "none", client_only: true, connection: { state: "disconnected" } },
}, async ({ page, shows }) => {
  await page.getByRole("heading", { name: "连接 SSH 主机", exact: true }).waitFor();
  await shows({ ...idle, status: "未连接" });
});

await run("a page that breaks takes its state back and shows the error", {}, async ({ page, state, shows, command }) => {
  await shows(stoppedState);
  state.status.abandoned_guests = { length: 1 };
  await page.getByRole("heading", { name: "工作台显示遇到异常", exact: true }).waitFor();
  await shows({ ...idle, environment: "error", status: "界面异常" });
  await command("stopEnvironment");
  assert.equal(await page.getByRole("dialog").count(), 0);
});

await run("停止环境 and 启动环境 leave an open dialog alone", {
  prepare: (page, state) => { Object.assign(state.status, ready); },
}, async ({ page, state, shows, command, requested }) => {
  await shows(runningState);
  // Signing out waits for this answer.
  await page.getByRole("button", { name: /^账户菜单，/ }).click();
  await page.getByRole("menuitem", { name: /退出/ }).click();
  const signOut = page.getByRole("dialog", { name: "退出本地账户？", exact: true });
  await signOut.waitFor();
  await command("stopEnvironment");
  await page.waitForTimeout(300);
  assert.equal(await page.getByRole("dialog").count(), 1);
  assert.ok(await signOut.isVisible(), "停止环境 replaced the open confirmation");
  await signOut.getByRole("button", { name: "停止环境并退出账户", exact: true }).click();
  await page.getByRole("button", { name: "解锁 Cage lite", exact: true }).waitFor();
  assert.equal(requested("/account/logout"), 1, "the answer never reached what waited for it");
  assert.equal(requested("/stop"), 0);
  // 启动环境 neither.
  Object.assign(state.account, { unlocked: true, require_authentication: false });
  await shows(stoppedState);
  await page.evaluate(() => window.dispatchEvent(new CustomEvent("cage-app-update", { detail: { phase: "ready", latestVersion: "9.9.9" } })));
  await page.getByRole("dialog", { name: "安装 9.9.9", exact: true }).waitFor();
  await command("startEnvironment");
  await page.waitForTimeout(300);
  assert.equal(requested("/start"), 0, "启动环境 started the environment under a dialog");
  await page.getByRole("dialog").getByRole("button", { name: "取消", exact: true }).click();
  await command("startEnvironment");
  await shows(runningState);
  assert.equal(requested("/start"), 1);
});

// What is on top at the middle of the element, and which dialog has the focus.
const onTop = (locator) => locator.evaluate((element) => {
  const { left, top, width, height } = element.getBoundingClientRect();
  return element.contains(document.elementFromPoint(left + width / 2, top + height / 2));
});
const focused = (page, name) => page.waitForFunction((name) =>
  (document.activeElement?.closest('[aria-modal="true"]')?.getAttribute("aria-label") || "") === name, name, { timeout: 2000 });
const quitName = "退出 Cage lite";

await run("退出 asks above an open dialog, which still gets its answer", {
  prepare: (page, state) => { Object.assign(state.status, ready); },
}, async ({ page, shows, actions, command, requested }) => {
  await shows(runningState);
  // Signing out waits for this answer.
  await page.getByRole("button", { name: /^账户菜单，/ }).click();
  await page.getByRole("menuitem", { name: /退出/ }).click();
  const signOut = page.getByRole("dialog", { name: "退出本地账户？", exact: true });
  const quit = page.getByRole("dialog", { name: quitName, exact: true });
  await signOut.waitFor();
  const closes = {
    "取消": () => quit.getByRole("button", { name: "取消", exact: true }).click(),
    "Escape": () => page.keyboard.press("Escape"),
    "Ctrl+W": () => page.keyboard.press("Control+w"),
    "closeTab": () => command("closeTab"),
  };
  for (const [name, close] of Object.entries(closes)) {
    await command("quit");
    await quit.waitFor();
    // Asking again is still one question.
    await command("quit");
    await page.waitForTimeout(300);
    assert.equal(await quit.count(), 1);
    assert.equal(await signOut.count(), 1, "退出 replaced the open confirmation");
    assert.ok(await onTop(quit.getByRole("button", { name: "停止环境并退出", exact: true })), "the open confirmation covers the question");
    await focused(page, quitName).catch(() => assert.fail("the focus is not in the question"));
    await close();
    await quit.waitFor({ state: "detached" });
    await page.waitForTimeout(300);
    assert.equal(await signOut.count(), 1, name + " closed both");
    await focused(page, "退出本地账户？").catch(() => assert.fail(name + ": the focus did not go back to the open confirmation"));
  }
  assert.ok(!actions.includes("quitNow"));
  await signOut.getByRole("button", { name: "停止环境并退出账户", exact: true }).click();
  await page.getByRole("button", { name: "解锁 Cage lite", exact: true }).waitFor();
  assert.equal(requested("/account/logout"), 1, "the answer never reached what waited for it");
  assert.equal(requested("/stop"), 0);
});

await run("a dialog that opens under the question waits for the focus", {
  prepare: (page, state) => { Object.assign(state.status, ready); },
}, async ({ page, shows, command, requested }) => {
  await shows(runningState);
  const quit = page.getByRole("dialog", { name: quitName, exact: true });
  const update = page.getByRole("dialog", { name: "安装 9.9.9", exact: true });
  await command("quit");
  await quit.waitFor();
  await page.evaluate(() => window.dispatchEvent(new CustomEvent("cage-app-update", { detail: { phase: "ready", latestVersion: "9.9.9" } })));
  await update.waitFor();
  await page.waitForTimeout(300);
  assert.ok(await onTop(quit.getByRole("button", { name: "停止环境并退出", exact: true })));
  await focused(page, quitName).catch(() => assert.fail("the dialog took the focus from the question above it"));
  await page.keyboard.press("Escape");
  await quit.waitFor({ state: "detached" });
  assert.equal(await update.count(), 1, "Escape closed both");
  await focused(page, "安装 9.9.9").catch(() => assert.fail("the dialog left has no focus"));
  await page.keyboard.press("Escape");
  await update.waitFor({ state: "detached" });
  assert.equal(requested("/stop"), 0);
});

// Adding a host makes the workbench inert, and its save never ends here.
for (const offline of [false, true]) {
  await run(`退出 works over a dialog that cannot close, ${offline ? "without" : "with"} a connection`, {
    prepare: async (page, state) => {
      Object.assign(state.status, ready);
      await page.route("**/api/client/hosts", (route) => route.request().method() === "POST" ? undefined : route.fallback());
    },
  }, async ({ page, shows, actions, command, requested }) => {
    await shows(runningState);
    await page.getByRole("button", { name: "SSH 主机", exact: true }).click();
    await page.getByRole("button", { name: "添加远程主机", exact: true }).click();
    const host = page.getByRole("dialog", { name: "添加远程主机", exact: true });
    await host.waitFor();
    await page.evaluate(() => document.querySelector(".remote-host-form").dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })));
    await host.locator("fieldset:disabled").waitFor();
    await page.keyboard.press("Escape");
    await page.waitForTimeout(200);
    assert.equal(await host.count(), 1, "the dialog can be closed");
    if (offline) {
      await page.route("**/api/status", lost);
      await shows({ environment: "error", status: "连接中断", network: "", workbench: true });
    }
    await command("quit");
    const quit = page.getByRole("dialog", { name: quitName, exact: true });
    await quit.waitFor();
    assert.equal(await host.count(), 1);
    const leave = quit.getByRole("button", { name: offline ? "仅退出桌面应用" : "保留运行并退出", exact: true });
    assert.ok(await onTop(leave), "the dialog covers the question");
    await leave.click();
    for (let tries = 0; tries < 50 && !actions.includes("quitNow"); tries++) await page.waitForTimeout(100);
    assert.equal(actions.filter((action) => action === "quitNow").length, 1, "Cage did not quit");
    assert.equal(requested("/stop"), 0);
  });
}

await run("启动环境 opens 环境与恢复 while the storage needs recovery", {
  prepare: (page, state) => { state.status.storage_recovery = { required: true, error: "测试：存储不可用" }; },
}, async ({ page, shows, command, requested }) => {
  await shows(stoppedState);
  await command("startEnvironment");
  await page.getByRole("navigation", { name: "设置分组" }).locator('[aria-current="page"]').getByText("环境与恢复", { exact: true }).waitFor();
  assert.equal(requested("/start"), 0);
});

assert.deepEqual(failures, []);
