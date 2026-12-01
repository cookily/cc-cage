// The floating menus (src/popup-menu.jsx, src/terminal-menu.jsx and the
// project menu): all of a long list can be reached, one layer closes at a time.
import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

const ready = { ready: true, vm_running: true, account_desktops_supported: true, safety: { gate: { mode: "open", until: new Date(Date.now() + 3600000).toISOString() } } };
const failures = [];
async function run(name, { accounts = 2, mode = "sequential", hold, prepare, ...options }, scenario) {
  const scheduling = { mode, switch_policy: "ask" };
  let profiles = Array.from({ length: accounts }, (_, index) => ({ id: `account-${index + 1}`, number: index + 1, label: `账号 ${index + 1}`,
    email: `account-${index + 1}@example.invalid`, status: "ready", enabled: true }));
  const fixture = await createWorkbench({
    waitForReady: false,
    nativeRequest: async () => null,
    ...options,
    beforeNavigate: async (page, state) => {
      page.setDefaultTimeout(10000);
      // Ctrl+W and Ctrl+, are the Windows shortcuts.
      await page.addInitScript(() => Object.defineProperty(navigator, "platform", { get: () => "Win32" }));
      Object.assign(state.status, ready);
      await page.route("**/api/claude-accounts*", async (route) => {
        const body = route.request().postDataJSON();
        if (body?.action === "scheduling") {
          await hold?.();
          Object.assign(scheduling, body.scheduling);
          if (body.order) profiles = body.order.map((id) => profiles.find((profile) => profile.id === id));
        }
        return route.fulfill({ json: { accounts: profiles, scheduling, detection_status: "signed_out" } });
      });
      await prepare?.(page, state);
    },
  });
  const { page } = fixture;
  const menus = () => page.locator(".popup-menu, .project-action-menu").count();
  const command = (value) => page.evaluate((value) => window.cageNativeAction(value), value);
  const openAccounts = () => page.getByRole("button", { name: "Claude 账号管理", exact: true }).click();
  const openScheduling = async () => {
    await page.getByRole("button", { name: mode === "sequential" ? "顺序优先" : "均衡分配", exact: true }).click();
    await page.locator(".claude-scheduling-menu").waitFor();
  };
  const start = page.locator('[data-terminal-location="start"]');
  const openTerminalMenu = async () => {
    await start.click();
    await page.locator("#terminal-create-menu").waitFor();
  };
  try {
    await page.getByRole("button", { name: "Claude 账号管理", exact: true }).waitFor();
    await scenario({ ...fixture, menus, command, openAccounts, openScheduling, openTerminalMenu, order: () => profiles.map((profile) => profile.id) });
    assert.deepEqual(fixture.errors, []);
    console.log("PASS: " + name);
  } catch (error) {
    failures.push(name);
    console.log(`FAIL: ${name}\n${error.message}`);
  } finally { await fixture.browser.close(); }
}

for (const [width, height] of [[1280, 720], [820, 540], [820, 400], [820, 280]]) {
  await run(`every account in 均衡分配 can be reached in ${width}x${height}`, { accounts: 20, viewport: { width, height } }, async ({ page, openAccounts, openScheduling }) => {
    await openAccounts();
    const pageHeight = () => page.evaluate(() => document.documentElement.scrollHeight);
    const before = await pageHeight();
    await openScheduling();
    const menu = page.locator(".claude-scheduling-menu");
    const rows = menu.locator(".claude-menu-order");
    assert.equal(await rows.count(), 20);
    const box = await menu.boundingBox();
    assert.ok(box.y >= 0 && box.y + box.height <= height, "the menu goes out of the window");
    // With the wheel: the last row ends up inside the menu, on top, and works.
    await page.mouse.move(box.x + box.width / 2, box.y + box.height - 24);
    const reached = (row) => row.evaluate((element) => {
      const menu = element.closest(".popup-menu").getBoundingClientRect();
      const up = element.querySelector("button");
      const { left, top, width, height, bottom } = up.getBoundingClientRect();
      return top >= menu.top && bottom <= menu.bottom && up.contains(document.elementFromPoint(left + width / 2, top + height / 2));
    });
    for (let turns = 0; turns < 60 && !await reached(rows.last()); turns++) {
      await page.mouse.wheel(0, 60);
      await page.waitForTimeout(30);
    }
    assert.ok(await reached(rows.last()), "the last account cannot be scrolled to");
    for (let turns = 0; turns < 60 && !await reached(rows.nth(1)); turns++) {
      await page.mouse.wheel(0, -60);
      await page.waitForTimeout(30);
    }
    assert.ok(await reached(rows.nth(1)), "the first accounts cannot be scrolled back to");
    // And with the keyboard.
    await page.keyboard.press("End");
    assert.match(await page.evaluate(() => document.activeElement.getAttribute("aria-label")), /账号 20 的优先级$/, "End is not the last account");
    await page.waitForTimeout(200);
    assert.ok(await reached(rows.last()), "the focused account is not in view");
    assert.equal(await pageHeight(), before, "the menu made the page taller");
  });
}

await run("a menu closes when settings open, and one Escape closes only settings", {}, async ({ page, menus, command, openTerminalMenu }) => {
  const settings = page.locator(".settings-page");
  for (const shortcut of [false, true]) {
    await openTerminalMenu();
    if (shortcut) await page.keyboard.press("Control+,");
    else await command("about");
    await settings.waitFor();
    assert.equal(await menus(), 0, "the menu is still there, over settings");
    await page.keyboard.press("Escape");
    await settings.waitFor({ state: "detached" });
    // Opened by the tray's command, settings give no focus back even without
    // a menu: nothing to compare with there.
    if (shortcut) await page.waitForFunction(() => document.activeElement?.dataset.terminalLocation === "start", null, { timeout: 2000 })
      .catch(() => assert.fail("the focus did not go back to the menu's button"));
  }
  await page.locator(".project-disclosure").first().hover();
  await page.locator(".project-more-button").first().click();
  await page.locator(".project-action-menu").waitFor();
  await command("about");
  await settings.waitFor();
  assert.equal(await menus(), 0, "the project menu is still there, over settings");
  await page.keyboard.press("Escape");
  await settings.waitFor({ state: "detached" });
  // The account menu is under settings: the same Escape must not close it too.
  await page.getByRole("button", { name: /^账户菜单，/ }).click();
  await page.locator(".account-menu").waitFor();
  await page.keyboard.press("Control+,");
  await settings.waitFor();
  assert.equal(await page.locator(".account-menu").count(), 0);
});

await run("Escape that something above settings took leaves settings open", {}, async ({ page, command }) => {
  await command("about");
  const settings = page.locator(".settings-page");
  await settings.waitFor();
  await page.evaluate(() => {
    window.takeEscape = (event) => { if (event.key === "Escape") event.preventDefault(); };
    document.addEventListener("keydown", window.takeEscape, true);
  });
  await page.keyboard.press("Escape");
  await page.waitForTimeout(200);
  assert.equal(await settings.count(), 1);
  await page.evaluate(() => document.removeEventListener("keydown", window.takeEscape, true));
  await page.keyboard.press("Escape");
  await settings.waitFor({ state: "detached" });
});

await run("a menu closes when a dialog opens, and one Escape closes only the dialog", { mode: "balanced" }, async ({ page, menus, command, openAccounts, openScheduling, openTerminalMenu }) => {
  const dialog = page.getByRole("dialog", { name: "停止当前环境？", exact: true });
  await openTerminalMenu();
  await command("stopEnvironment");
  await dialog.waitFor();
  assert.equal(await menus(), 0, "the menu is still there, over the dialog");
  await page.keyboard.press("Escape");
  await dialog.waitFor({ state: "detached" });
  await openAccounts();
  await openScheduling();
  await command("stopEnvironment");
  await dialog.waitFor();
  assert.equal(await menus(), 0, "均衡分配 is still there, over the dialog");
  await page.keyboard.press("Escape");
  await dialog.waitFor({ state: "detached" });
  assert.equal(await page.locator(".management-page").count(), 1, "the page behind the dialog closed too");
});

// The session's account options stay under their own confirmation
// (session-account-header-smoke.mjs), but not over settings.
const session = { id: "shared-session", title: "账号测试", workspace: "/projects/sample", account_id: "account-1", account_label: "账号 1",
  desktop_terminal_id: "terminal-original", terminal_available: true, can_send: true, running: true, generation: "fixture", revision: 1, turns: [] };
await run("a session's account options close when settings open", {
  mockWebSockets: false,
  prepare: async (page, state) => {
    state.status.environment_directory = state.settings.workspace = session.workspace;
    state.status.projects = [session.workspace];
    state.terminals = [{ id: session.desktop_terminal_id, kind: "claude", workspace: session.workspace, title: session.title, cli_session_id: session.id,
      claude_account_id: "account-1", claude_account_label: "账号 1", claude_account_source: "managed" }];
    await page.routeWebSocket("**/api/**", (socket) => socket.url().includes("/terminals/")
      ? socket.send(JSON.stringify({ type: "cli-startup", pending: false })) : socket.close());
  },
  cliRequest: (route, endpoint) => route.fulfill({ json: endpoint === "/cli/sessions" ? { sessions: [session] }
    : { session, supported: true, source_id: "source", switch_policy: "ask", candidates: [{ id: "account-2", label: "账号 2" }] } }),
}, async ({ page, command }) => {
  await page.locator(".workspace-sidebar").getByText(session.title, { exact: true }).first().click();
  await page.locator(".terminal-chrome .session-account-trigger").click();
  const options = page.locator(".session-account-popover");
  await options.waitFor();
  await command("about");
  const settings = page.locator(".settings-page");
  await settings.waitFor();
  await page.waitForTimeout(200);
  assert.equal(await options.count(), 0, "the options are still there, over settings");
  await page.keyboard.press("Escape");
  await settings.waitFor({ state: "detached" });
});

assert.deepEqual(failures, []);
