import assert from "node:assert/strict";
import { mkdir } from "node:fs/promises";
import { fileURLToPath } from "node:url";
import { createWorkbench } from "./workbench-fixture.mjs";

// A Claude terminal's account sits in its title bar; its options float over
// the terminal and the hand-over asks first (2026-11-30: a row above the
// terminal pushed it down and nobody knew what 「会话绑定」 was for).
const out = new URL("../../docs/test-reports/2026-11-30-session-account/", import.meta.url);
await mkdir(out, { recursive: true });
const workspace = "/projects/sample";
const view = {
  id: "shared-session", title: "账号测试", workspace, account_id: "a", account_label: "账号 A",
  desktop_terminal_id: "terminal-original", terminal_available: true, can_send: true,
  running: true, generation: "fixture", revision: 1, updated_at: "2026-01-03T10:00:00Z", turns: [],
};
let policy = "ask";
const switches = [];
const account = () => ({ session: view, supported: true, source_id: "source", switch_policy: policy, candidates: [{ id: "b", label: "账号 B" }] });
const fixture = await createWorkbench({
  mockWebSockets: false,
  beforeNavigate: async (page, state) => {
    state.status.ready = state.status.vm_running = true;
    state.status.environment_directory = state.settings.workspace = workspace;
    state.status.projects = [workspace];
    state.terminals = [{ id: view.desktop_terminal_id, kind: "claude", workspace, title: view.title, cli_session_id: view.id,
      claude_account_id: "a", claude_account_label: "账号 A", claude_account_source: "managed" }];
    await page.routeWebSocket("**/api/**", ws => {
      if (!ws.url().includes("/terminals/")) return ws.close();
      ws.send(JSON.stringify({ type: "cli-startup", pending: false }));
      ws.send(Buffer.from("\r\nClaude Code\r\n\r\n> 你好\r\n"));
    });
  },
  cliRequest: async (route, endpoint, body) => {
    if (endpoint === "/cli/sessions") return route.fulfill({ json: { sessions: [view] } });
    if (endpoint.endsWith("/account")) {
      if (body?.action === "policy") policy = body.policy;
      if (body?.action === "switch") switches.push(body);
      return route.fulfill({ json: account() });
    }
    return route.fulfill({ json: {} });
  },
});
const { page, errors, browser } = fixture;
try {
  await page.locator(".workspace-sidebar, aside").getByText(view.title, { exact: true }).first().click();
  await page.locator(".terminal-startup").waitFor({ state: "hidden" });
  const trigger = page.locator(".terminal-chrome .session-account-trigger");
  await trigger.waitFor();
  assert.match(await trigger.innerText(), /^Claude · /);
  assert.equal(await page.locator(".terminal-view .session-account").count(), 0, "no account row above the terminal");
  const host = page.locator(".terminal-host").first();
  const before = await host.boundingBox();
  await trigger.click();
  const panel = page.getByRole("dialog", { name: "会话账号" });
  await panel.waitFor();
  assert.deepEqual(await host.boundingBox(), before, "the options float: the terminal does not move");
  const box = await panel.boundingBox();
  assert.ok(box.y >= (await trigger.boundingBox()).y, "the options open below the title bar button");
  // Not clipped by the title bar: the panel is what lies at its own center.
  assert.ok(await panel.evaluate((node) => { const r = node.getBoundingClientRect(); return node.contains(document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2)); }),
    "the options are on top, not cut off");
  for (const name of ["额度用完时", "换成"]) await panel.getByRole("combobox", { name, exact: true }).waitFor();
  assert.equal(await panel.getByRole("checkbox", { name: "允许将此会话历史交给所选账号" }).count(), 0, "the desktop asks in a dialog instead");
  await page.screenshot({ path: fileURLToPath(new URL("header-panel-light.png", out)) });

  // The policy, in the same words as the account panel.
  await panel.getByRole("combobox", { name: "额度用完时", exact: true }).click();
  await panel.getByRole("option", { name: "自动换账号继续", exact: true }).click();
  await page.waitForTimeout(200);
  assert.equal(policy, "allow");
  assert.ok(await panel.isVisible(), "choosing in the list keeps the options open");

  // The hand-over asks first; 取消 sends nothing.
  await panel.getByRole("button", { name: "换账号继续", exact: true }).click();
  const confirm = page.getByRole("dialog", { name: "把这段对话交给 账号 B 继续？" });
  await confirm.waitFor();
  await page.evaluate(() => Promise.allSettled(document.getAnimations().map((a) => a.finished)));
  // The dialog's scrim covers the options, not the other way round.
  assert.ok(await panel.evaluate((node) => { const r = node.getBoundingClientRect(); return !node.contains(document.elementFromPoint(r.x + r.width / 2, r.y + 10)); }),
    "the dialog is above the options");
  await page.screenshot({ path: fileURLToPath(new URL("header-confirm-light.png", out)) });
  await confirm.getByRole("button", { name: "取消", exact: true }).click();
  await page.waitForTimeout(200);
  assert.equal(switches.length, 0);
  await panel.getByRole("checkbox", { name: "换好后继续未完成的任务" }).check();
  await panel.getByRole("button", { name: "换账号继续", exact: true }).click();
  await page.getByRole("dialog", { name: "把这段对话交给 账号 B 继续？" }).getByRole("button", { name: "换账号继续", exact: true }).click();
  await page.waitForTimeout(300);
  assert.equal(switches.length, 1);
  assert.equal(switches[0].target, "b");
  assert.equal(switches[0].confirm, true);
  assert.equal(switches[0].continue, true);

  // Escape and a click elsewhere close it.
  if (!(await panel.isVisible())) await trigger.click();
  await panel.waitFor();
  await page.keyboard.press("Escape");
  await panel.waitFor({ state: "detached" });
  await trigger.click();
  await panel.waitFor();
  await page.mouse.click(Math.round(before.x + before.width / 2), Math.round(before.y + before.height - 40));
  await panel.waitFor({ state: "detached" });

  await page.emulateMedia({ colorScheme: "dark" });
  await trigger.click();
  await panel.waitFor();
  await page.screenshot({ path: fileURLToPath(new URL("header-panel-dark.png", out)) });
  assert.deepEqual(errors, []);
  console.log("Session account: title bar button, floating options, policy words, confirmed hand-over passed.");
} finally {
  await browser.close();
}
