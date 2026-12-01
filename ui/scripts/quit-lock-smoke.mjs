import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

// Quits while a stand-in backend does not answer, or cannot lock. Nothing here
// reaches a running Cage. With CAGE_SHOTS set to a folder, each question is
// saved there as an image.
const shots = process.env.CAGE_SHOTS || "";
const theme = process.env.CAGE_SHOTS_THEME || "light";
const language = process.env.CAGE_SHOTS_LANGUAGE || "zh-CN";
const quitName = "退出 Cage lite", failedName = "未能完成退出";

async function open(prepare, waitForReady = true) {
  const actions = [], locks = [];
  let answer = null; // null: no answer; or a status
  const fixture = await createWorkbench({
    viewport: { width: 1000, height: 620 },
    waitForReady,
    nativeRequest: async (body) => { actions.push(body.action); return null; },
    beforeNavigate: async (page, state) => {
      prepare?.(state);
      await page.emulateMedia({ colorScheme: theme });
      await page.route("**/api/client/language", (route) => route.fulfill({ json: { language, active: language } }));
      await page.route("**/api/account/suspend", (route) => {
        locks.push(route);
        if (answer) return route.fulfill({ status: answer, json: {} });
      });
    },
  });
  const { page } = fixture;
  const dialog = (name) => page.getByRole("dialog", { name, exact: true });
  return {
    ...fixture, actions, locks, dialog,
    answers: (status) => { answer = status; },
    command: (name) => page.evaluate((value) => { void window.cageNativeAction(value); }, name),
    quits: () => actions.filter((action) => action === "quitNow").length,
    press: (name, button) => dialog(name).getByRole("button", { name: button, exact: true }).click(),
    shot: async (name) => {
      if (!shots) return;
      await page.waitForTimeout(250);
      await page.screenshot({ path: `${shots}/${language}-${theme}-${name}.png`, animations: "disabled" });
    },
  };
}

async function run(name, prepare, check, waitForReady) {
  const fixture = await open(prepare, waitForReady);
  try {
    await check(fixture);
    assert.deepEqual(fixture.errors, []);
    console.log("PASS: " + name);
  } finally { await fixture.browser.close(); }
}
const ready = (state) => Object.assign(state.status, { ready: true, vm_running: true });
const workbench = async ({ page }) => {
  await page.waitForFunction(() => typeof window.cageWorkbenchAction === "function");
  await page.waitForTimeout(1500); // The state is read.
};

if (shots && language !== "zh-CN") {
  // Only the images: the buttons have other names.
  const fixture = await open(undefined, false);
  await workbench(fixture);
  await fixture.command("quit");
  await fixture.page.locator("[data-quit-prompt] [role=dialog]").waitFor({ timeout: 15000 });
  await fixture.shot("slow");
  await fixture.locks[0].fulfill({ status: 500, json: {} });
  await fixture.page.waitForTimeout(500);
  await fixture.shot("failed");
  await fixture.browser.close();
  process.exit(0);
}

await run("a backend that does not answer: quitting asks after 10 seconds, never by itself skips the lock", undefined, async (fixture) => {
  const { page, command, dialog, press, quits, locks, shot } = fixture;
  await workbench(fixture);
  const started = Date.now();
  await command("quit"); // A stopped environment: no other question.
  await page.waitForTimeout(1000);
  await command("quit"); // Nothing showed that it waits.
  const asked = dialog(quitName);
  await asked.waitFor({ timeout: 15000 });
  assert.ok(Date.now() - started > 9500, "asked too early");
  assert.equal(locks.length, 1);
  assert.match(await asked.innerText(), /锁定 Cage lite 超时，原因是后台没有响应（已等 10 秒）。[\s\S]*再次打开不用解锁。/);
  // Enter must not skip the lock.
  assert.notEqual(await page.evaluate(() => document.activeElement?.textContent), "不锁定，直接退出");
  assert.equal(await page.evaluate(() => Boolean(document.activeElement?.closest("[data-quit-prompt]"))), true);
  await shot("slow");
  // Quitting again neither covers it nor adds another.
  await command("quit");
  await page.waitForTimeout(300);
  assert.equal(await page.getByRole("dialog").count(), 1);
  assert.equal(quits(), 0);
  // Staying: the request is given up.
  const given = page.waitForEvent("requestfailed", (request) => request.url().endsWith("/api/account/suspend"));
  await page.keyboard.press("Escape");
  await asked.waitFor({ state: "detached" });
  await given;
  assert.equal(quits(), 0);

  // Waiting on: the same request. Locked while it asks again: Cage quits.
  await command("quit");
  await asked.waitFor({ timeout: 15000 });
  assert.equal(locks.length, 2);
  await press(quitName, "继续等");
  await asked.waitFor({ state: "detached" });
  await asked.waitFor({ timeout: 15000 });
  assert.match(await asked.innerText(), /已等 2\d 秒/);
  assert.equal(locks.length, 2);
  assert.equal(quits(), 0);
  await locks[1].fulfill({ json: {} });
  await asked.waitFor({ state: "detached" });
  await page.waitForTimeout(300);
  assert.equal(quits(), 1);
});

await run("the user can quit without the lock", undefined, async (fixture) => {
  const { page, command, dialog, press, quits } = fixture;
  await workbench(fixture);
  await command("quit");
  await dialog(quitName).waitFor({ timeout: 15000 });
  await press(quitName, "不锁定，直接退出");
  await page.waitForTimeout(300);
  assert.equal(quits(), 1);
});

await run("a lock that fails says why, above the running environment's own question too", ready, async (fixture) => {
  const { page, command, dialog, press, quits, locks, answers, requests, shot } = fixture;
  await workbench(fixture);
  answers(500);
  await command("quit");
  await press(quitName, "保留运行并退出");
  const failed = dialog(failedName);
  await failed.waitFor();
  assert.match(await failed.innerText(), /退出失败，原因是锁定 Cage lite 失败（HTTP 500）。解决建议：重试；仍失败时导出诊断包。/);
  // Nothing here stops the environment.
  assert.deepEqual(await failed.locator("footer button, .modal-foot button").allInnerTexts(), ["留在 Cage lite", "重试"]);
  await shot("failed");
  await press(failedName, "重试");
  await page.waitForTimeout(500);
  assert.equal(locks.length, 2);
  await press(failedName, "留在 Cage lite");
  await failed.waitFor({ state: "detached" });
  assert.equal(quits(), 0);
  assert.equal(await page.getByRole("dialog").count(), 0);
  assert.ok(!(requests || []).some(({ path }) => path === "/stop"));
  // Ctrl+W closes it like any dialog, and Cage stays.
  await command("quit");
  await press(quitName, "保留运行并退出");
  await failed.waitFor();
  await command("closeTab");
  await failed.waitFor({ state: "detached" });
  assert.equal(quits(), 0);
  answers(200);
  await command("quit");
  await press(quitName, "保留运行并退出");
  await page.waitForTimeout(500);
  assert.equal(quits(), 1);
});

await run("staying after the environment was stopped leaves no dialog behind", ready, async (fixture) => {
  const { page, state, command, dialog, press, quits, answers } = fixture;
  await workbench(fixture);
  answers(500);
  await page.route("**/api/stop", (route) => {
    Object.assign(state.status, { ready: false, vm_running: false, job: { id: "stop-1", kind: "stop", running: false } });
    return route.fulfill({ json: { id: "stop-1", kind: "stop", running: true } });
  });
  await command("quit");
  await press(quitName, "停止环境并退出");
  await dialog(failedName).waitFor({ timeout: 10000 });
  await press(failedName, "留在 Cage lite");
  await page.waitForTimeout(500);
  assert.equal(await page.getByRole("dialog").count(), 0);
  assert.equal(quits(), 0);
});

await run("the page for signing in asks too", (state) => {
  Object.assign(state.account, { exists: true, unlocked: false, require_authentication: true });
}, async (fixture) => {
  const { page, command, dialog, press, quits, answers } = fixture;
  await page.getByRole("button", { name: "解锁 Cage lite", exact: true }).waitFor();
  answers(500);
  await page.locator(".account-exit-app").click();
  await dialog(failedName).waitFor();
  await press(failedName, "留在 Cage lite");
  assert.equal(quits(), 0);
  // Already locked.
  answers(423);
  await command("quit");
  await page.waitForTimeout(500);
  assert.equal(quits(), 1);
}, false);
