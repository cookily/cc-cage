// The floating menus (src/popup-menu.jsx, src/terminal-menu.jsx and the
// project menu) and the browser's panels: all of a long list can be reached,
// one layer closes at a time.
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

await run("a right click on a project leaves only the project menu", {}, async ({ page, menus, openAccounts, openScheduling, openTerminalMenu }) => {
  const project = page.locator(".project-disclosure").first();
  const onlyProjectMenu = async (what) => {
    await project.click({ button: "right" });
    await page.locator(".project-action-menu").waitFor();
    await page.waitForTimeout(150);
    assert.equal(await menus(), 1, what + " is still open beside the project menu");
    await page.keyboard.press("Escape");
    await page.locator(".project-action-menu").waitFor({ state: "detached" });
  };
  await openTerminalMenu();
  await onlyProjectMenu("新建终端");
  await openAccounts();
  await openScheduling();
  await onlyProjectMenu("均衡分配");
  // A right click inside the menu keeps it.
  await openScheduling();
  await page.locator(".claude-scheduling-menu .popup-menu-label").first().click({ button: "right" });
  await page.waitForTimeout(150);
  assert.equal(await menus(), 1);
});

// Its items once counted as one line, and the menu was as wide as all of them
// together (349 px).
await run("the project menu is as wide as its widest item needs", {}, async ({ page }) => {
  await page.locator(".sidebar-project").first().click({ button: "right" });
  const menu = page.locator("#project-action-menu");
  await menu.waitFor();
  const { width, widest, least } = await menu.evaluate((element) => {
    const rows = [...element.querySelectorAll("button")].map((row) => {
      const kept = row.style.cssText;
      row.style.width = "max-content";
      const needed = row.getBoundingClientRect().width;
      row.style.cssText = kept;
      return needed;
    });
    return { width: element.getBoundingClientRect().width, widest: Math.max(...rows), least: parseFloat(getComputedStyle(element).minWidth) };
  });
  assert.ok(width <= Math.max(least, widest + 14) + 1, `the menu is ${width} px wide, its widest item ${widest} px`);
});

await run("Ctrl+W closes the menu, and only then the page under it", {}, async ({ page, menus, openAccounts, openScheduling }) => {
  const accountsPage = page.locator(".management-page");
  await openAccounts();
  const open = {
    "均衡分配": openScheduling,
    "项目菜单": async () => {
      await page.locator(".project-disclosure").first().click({ button: "right" });
      await page.locator(".project-action-menu").waitFor();
    },
    "新建终端": async () => {
      await page.getByRole("button", { name: /^在 .* 新建终端$/ }).first().click();
      await page.locator("#terminal-create-menu").waitFor();
    },
  };
  for (const [name, show] of Object.entries(open)) {
    await show();
    await page.keyboard.press("Control+w");
    await page.waitForTimeout(200);
    assert.equal(await menus(), 0, name + " did not close");
    assert.equal(await accountsPage.count(), 1, name + ": the page closed with the menu");
  }
  await page.keyboard.press("Control+w");
  await accountsPage.waitFor({ state: "detached" });
});

// While a choice is saved the rows take no clicks but keep the focus.
let saves = 0, release = () => {};
await run("the arrow keys still work in 均衡分配 during and after a save", {
  accounts: 3,
  hold: () => { saves++; return new Promise((resolve) => { release = resolve; }); },
}, async ({ page, openAccounts, openScheduling, order }) => {
  await openAccounts();
  await openScheduling();
  const label = () => page.evaluate(() => {
    const active = document.activeElement;
    return active.closest(".popup-menu") ? active.getAttribute("aria-label") || active.textContent : "outside the menu: " + active.tagName;
  });
  const held = async (count) => {
    for (let tries = 0; tries < 50 && saves < count; tries++) await page.waitForTimeout(50);
    assert.equal(saves, count);
  };
  const saved = (name) => page.getByRole("menuitemradio", { name, exact: true, checked: true }).waitFor();
  const settled = () => page.waitForFunction(() => !document.querySelector('.popup-menu-item[aria-disabled="true"]'));
  await page.keyboard.press("ArrowDown");
  assert.equal(await label(), "每次询问");
  await page.keyboard.press("ArrowDown");
  assert.equal(await label(), "自动换账号继续");
  await page.keyboard.press("Enter");
  await held(1);
  await page.waitForTimeout(200);
  assert.equal(await label(), "自动换账号继续", "the focus left the row being saved");
  await page.keyboard.press("ArrowDown");
  assert.equal(await label(), "等待原账号", "the arrow keys do nothing during the save");
  await page.keyboard.press("Enter");
  const row = page.getByRole("menuitemradio", { name: "等待原账号", exact: true });
  assert.equal(await row.getAttribute("aria-disabled"), "true");
  assert.equal(await row.evaluate((element) => getComputedStyle(element).opacity), "0.42", "the rows do not look unavailable");
  // Also under the mouse, where an available row would light up.
  const background = (locator) => locator.evaluate((element) => getComputedStyle(element).backgroundColor);
  const first = page.locator(".claude-menu-order-up").first();
  for (const target of [row, first]) {
    await page.mouse.move(2, 2);
    await page.waitForTimeout(250);
    const idle = await background(target);
    await target.hover({ force: true });
    await page.waitForTimeout(250);
    assert.equal(await background(target), idle, "an unavailable button lights up");
  }
  await row.click({ force: true });
  await page.waitForTimeout(200);
  assert.equal(saves, 1, "a choice during the save was taken");
  release();
  await saved("自动换账号继续");
  await settled();
  await page.keyboard.press("ArrowUp");
  assert.equal(await label(), "自动换账号继续", "the arrow keys do nothing after the save");

  // Moving an account up: the focus stays with it, at the top too.
  for (let presses = 0; presses < 4; presses++) await page.keyboard.press("ArrowDown");
  assert.match(await label(), /账号 3 的优先级$/);
  for (const expected of [["account-1", "account-3", "account-2"], ["account-3", "account-1", "account-2"]]) {
    const before = saves;
    await page.keyboard.press("Enter");
    await held(before + 1);
    release();
    await page.waitForFunction((numbers) => [...document.querySelectorAll(".claude-menu-order-name")]
      .every((name, index) => name.textContent.endsWith("账号 " + numbers[index])), expected.map((id) => id.split("-")[1]));
    await settled();
    await page.waitForTimeout(150);
    assert.deepEqual(order(), expected);
    assert.match(await label(), /账号 3 的优先级$/, "the focus left the moved account");
  }
  const before = saves;
  await page.keyboard.press("Enter");
  await page.waitForTimeout(200);
  assert.equal(saves, before, "the first account was moved up");
  await page.keyboard.press("ArrowDown");
  assert.match(await label(), /账号 1 的优先级$/, "the arrow keys do nothing at the top");
});

// The favourites and browsing history panels, which also cover the page under
// them. button: what has the focus once they close.
const panels = {
  "收藏夹": { button: "收藏夹", open: (page) => page.locator(".browser-chrome").getByRole("button", { name: "收藏夹", exact: true }).click() },
  "浏览历史": { button: "浏览器菜单", open: (page) => page.evaluate(() => document.dispatchEvent(new Event("cage-show-history"))) },
};
const webTab = async (_page, state) => {
  state.tabs = [{ id: "menu-web", kind: "web", title: "测试网页", url: "https://example.test" }];
  state.active = "menu-web";
};
const openBrowser = async (page) => {
  await page.getByRole("button", { name: "打开浏览器", exact: true }).click();
  await page.locator(".browser-chrome").getByRole("button", { name: "收藏夹", exact: true }).waitFor();
};
const onTop = (locator) => locator.evaluate((element) => {
  const { left, top, width, height } = element.getBoundingClientRect();
  return element.contains(document.elementFromPoint(left + width / 2, top + height / 2));
});
const focusIn = (page, selector) => page.evaluate((selector) => Boolean(document.activeElement.closest(selector)), selector);
const focusOn = (page, label) => page.waitForFunction((label) => document.activeElement?.getAttribute("aria-label") === label, label, { timeout: 2000 });
for (const [name, { button, open }] of Object.entries(panels)) {
  await run(`${name} closes when a dialog or settings opens, which keeps the focus`, { prepare: webTab }, async ({ page, state, command }) => {
    await openBrowser(page);
    const panel = page.getByRole("dialog", { name, exact: true });
    const dialog = page.getByRole("dialog", { name: "停止当前环境？", exact: true });
    const settings = page.locator(".settings-page");
    for (const [action, opened, selector, inside] of [
      ["stopEnvironment", dialog, '[aria-modal="true"]', dialog.getByRole("button", { name: "停止环境", exact: true })],
      ["about", settings, ".settings-page", page.locator("#settings-back")],
    ]) {
      await open(page);
      await panel.waitFor();
      await command(action);
      await opened.waitFor();
      // Past anything the closing panel could still do with the focus.
      await page.waitForTimeout(500);
      assert.equal(await panel.count(), 0, action + ": the panel is still there");
      assert.ok(await onTop(inside), action + ": something covers what opened");
      assert.ok(await focusIn(page, selector), action + ": the focus is not in what opened");
      await page.keyboard.press("Escape");
      await opened.waitFor({ state: "detached" });
      if (action === "stopEnvironment") await focusOn(page, button).catch(() => assert.fail("the focus did not go back to the panel's button"));
    }
    assert.equal(state.requests.filter(({ path }) => path === "/stop").length, 0);
    // Closed by itself, the focus goes back to its button too.
    for (const key of ["Escape", "Control+w"]) {
      await open(page);
      await panel.waitFor();
      await page.keyboard.press(key);
      await panel.waitFor({ state: "detached" });
      await focusOn(page, button).catch(() => assert.fail(key + ": the focus did not go back to the panel's button"));
    }
    // Not over a dialog that is already open.
    await command("stopEnvironment");
    await dialog.waitFor();
    await page.evaluate(() => {
      document.dispatchEvent(new Event("cage-show-favorites"));
      document.dispatchEvent(new Event("cage-show-history"));
    });
    await page.waitForTimeout(300);
    assert.equal(await page.locator(".favorites-panel").count(), 0, "a panel opened over the dialog");
    await page.keyboard.press("Escape");
    await dialog.waitFor({ state: "detached" });
    assert.equal(state.requests.filter(({ path }) => path === "/browser/close").length, 0, "the tab closed too");
  });
}

await run("the favourites editor keeps its panel, and each Ctrl+W or Escape closes one layer", { prepare: webTab }, async ({ page, state }) => {
  await openBrowser(page);
  const panel = page.getByRole("dialog", { name: "收藏夹", exact: true });
  const editor = page.getByRole("dialog", { name: "新建收藏夹", exact: true });
  for (const key of ["Control+w", "Escape"]) {
    await panels["收藏夹"].open(page);
    await panel.getByRole("button", { name: "新建收藏夹", exact: true }).click();
    await editor.waitFor();
    await page.waitForTimeout(500);
    assert.equal(await panel.count(), 1, "its own editor closed the panel");
    assert.ok(await focusIn(page, ".favorite-editor"), "the focus is not in the editor");
    await page.keyboard.press(key);
    await editor.waitFor({ state: "detached" });
    await page.waitForTimeout(300);
    assert.equal(await panel.count(), 1, key + " closed the panel with the editor");
    await page.keyboard.press(key);
    await panel.waitFor({ state: "detached" });
    await focusOn(page, "收藏夹").catch(() => assert.fail(key + ": the focus did not go back to the panel's button"));
  }
  assert.equal(await page.locator(".browser-chrome").count(), 1);
  assert.equal(state.requests.filter(({ path }) => path === "/browser/close").length, 0, "the tab closed too");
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
