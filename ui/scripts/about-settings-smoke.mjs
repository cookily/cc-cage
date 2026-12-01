import assert from "node:assert/strict";
import fs from "node:fs/promises";
import { fileURLToPath } from "node:url";
import { createWorkbench } from "./workbench-fixture.mjs";

// About shows the App's own updater (the sidebar's update button): no
// comparison with the main branch, no second request to GitHub of its own.
const output = new URL("../../output/about-settings/", import.meta.url);
await fs.mkdir(output, { recursive: true });
const epoch = new Date("2026-11-26T12:00:00Z");
for (const platform of ["darwin", "windows"]) {
  const build = { version: "0.2.3", commit: "a".repeat(40), modified: true };
  const context = { mode: "local", connection_id: "local", client_platform: platform, server_platform: platform, connection: { state: "disconnected" } };
  const calls = [];
  let controllerChecks = 0;
  let update = { phase: "current", currentVersion: "0.2.3", retryAt: "" };
  let next = update;
  const fixture = await createWorkbench({
    clientContext: context,
    beforeNavigate: page => page.clock.install({ time: epoch }),
    clientRequest: async (route, path) => {
      if (path === "/client/context") return route.fulfill({ json: context });
      if (path !== "/client/about") return route.fulfill({ json: {} });
      if (route.request().method() !== "GET") controllerChecks++;
      return route.fulfill({ json: build });
    },
    nativeRequest: async body => {
      if (body.action === "appReference") { calls.push("reference:" + body.kind); return true; }
      if (body.action !== "appUpdate") return null;
      calls.push(body.operation);
      if (body.operation === "check") update = next;
      return update;
    },
  });
  const { page, browser, errors } = fixture;
  try {
    await page.getByRole("button", { name: "设置", exact: true }).click();
    await page.getByRole("navigation", { name: "设置分组" }).getByRole("button", { name: "关于", exact: true }).click();
    const about = page.getByRole("region", { name: "关于 Cage lite", exact: true });
    await about.getByText("0.2.3 · 正式版", { exact: true }).waitFor();
    await about.getByText("aaaaaaaaaaaa", { exact: true }).waitFor();
    assert.ok(await about.getByText("含未提交修改", { exact: true }).isVisible());
    await about.getByText("已是最新版本", { exact: true }).waitFor();
    assert.equal(await about.getByText(/源码|主分支/).count(), 0, "the main-branch comparison is gone");

    next = { phase: "available", currentVersion: "0.2.3", latestVersion: "0.2.4", retryAt: "" };
    await about.getByRole("button", { name: "检查更新", exact: true }).click();
    await about.getByText("有新版本 0.2.4", { exact: true }).waitFor();
    await about.getByText(/^检查于 /).waitFor();
    await about.getByRole("button", { name: "下载更新", exact: true }).click();
    assert.ok(calls.includes("install"), "About's button runs the App's own update");
    await about.getByRole("link", { name: "发行说明" }).click();
    await about.getByRole("link", { name: "许可证" }).click();
    await about.getByRole("link", { name: "第三方许可" }).click();
    assert.ok(["reference:releases", "reference:license", "reference:third-party"].every((call) => calls.includes(call)), "the links open through the App");
    await page.screenshot({ path: fileURLToPath(new URL(`${platform}-available.png`, output)), fullPage: true });

    next = { phase: "failed", currentVersion: "0.2.3", message: "更新源请求受限，请稍后重试", retryable: true, retryAt: new Date(+epoch + 30 * 60 * 1000).toISOString() };
    update = { phase: "current", currentVersion: "0.2.3", retryAt: "" };
    await page.evaluate(() => window.dispatchEvent(new CustomEvent("cage-app-update", { detail: { phase: "current", currentVersion: "0.2.3", retryAt: "" } })));
    await about.getByText("已是最新版本", { exact: true }).waitFor();
    await about.getByRole("button", { name: "检查更新", exact: true }).click();
    await about.getByText("更新源请求受限，请稍后重试", { exact: true }).waitFor();
    await about.getByText(/ 后可重试$/).waitFor();
    await about.getByRole("button", { name: "等待重试", exact: true }).waitFor();
    assert.ok(await about.getByRole("button", { name: "等待重试", exact: true }).isDisabled());

    assert.equal(controllerChecks, 0, "About in the App must not check through the controller as well");
    assert.equal(await page.evaluate(() => document.querySelector(".settings-content").scrollWidth > document.querySelector(".settings-content").clientWidth), false);
    assert.deepEqual(errors, []);
    console.log(`PASS: ${platform} About shows the App's updater: current, available with its button, release notes, cooldown; no source comparison`);
  } finally { await browser.close(); }
}

// One state of the App's updater on a freshly opened About page.
async function about(update, build, check) {
  const context = { mode: "local", connection_id: "local", client_platform: "windows", server_platform: "windows", connection: { state: "disconnected" } };
  const { page, browser, errors } = await createWorkbench({
    clientContext: context,
    clientRequest: (route, path) => path === "/client/context" ? route.fulfill({ json: context })
      : path === "/client/about" ? build(route) : route.fulfill({ json: {} }),
    nativeRequest: async body => body.action === "appUpdate" ? update : null,
  });
  try {
    await page.getByRole("button", { name: "设置", exact: true }).first().click();
    await page.getByRole("navigation", { name: "设置分组" }).getByRole("button", { name: "关于", exact: true }).click();
    const region = page.getByRole("region", { name: "关于 Cage lite", exact: true });
    await region.locator(".about-update-row").waitFor();
    await check(page, region);
    assert.deepEqual(errors, []);
  } finally { await browser.close(); }
}
const known = route => route.fulfill({ json: { version: "0.2.5", commit: "b".repeat(40) } });

// The system installs updates (phase "manual"): a newer version is only
// named, and offered, when there is one.
await about({ phase: "manual", currentVersion: "0.2.5", message: "Linux 版本使用系统安装包更新。" }, known, async (page, region) => {
  await region.getByText("尚未检查", { exact: true }).waitFor();
  assert.equal(await region.getByText(/有新版本/).count(), 0);
  assert.equal(await region.getByRole("button", { name: "查看新版本", exact: true }).count(), 0);
  await region.getByRole("button", { name: "检查更新", exact: true }).click();
  await page.waitForTimeout(600);
  await region.getByText("尚未检查", { exact: true }).waitFor();
  assert.equal(await region.getByText(/^检查于 /).count(), 0, "not checked, yet checked at a time");
});
await about({ phase: "manual", currentVersion: "0.2.5", latestVersion: "0.2.6", message: "" }, known, async (page, region) => {
  await region.getByText("有新版本 0.2.6", { exact: true }).waitFor();
  await region.getByRole("button", { name: "查看新版本", exact: true }).waitFor();
});
console.log("PASS: a manual update names a newer version only when there is one");

// The release channel is only named with a version: not while it is read, nor
// when it is unknown.
const current = { phase: "current", currentVersion: "0.2.5" };
const versionLine = region => region.locator(".about-identity-copy > span").first();
let answer;
const answered = new Promise(resolve => { answer = resolve; });
await about(current, async route => { await answered; return route.fulfill({ json: { version: "0.2.5" } }); }, async (page, region) => {
  await page.waitForTimeout(300);
  assert.equal(await versionLine(region).innerText(), "正在读取…");
  answer();
  await region.getByText("0.2.5 · 正式版", { exact: true }).waitFor();
});
await about(current, route => route.fulfill({ json: {} }), async (page, region) => {
  await region.getByText("未知", { exact: true }).waitFor();
  assert.equal(await versionLine(region).innerText(), "未知");
});
await about(current, route => route.fulfill({ json: { version: "0.3.0-rc.1" } }), async (page, region) => {
  await region.getByText("0.3.0-rc.1 · 预发行版", { exact: true }).waitFor();
});
console.log("PASS: the release channel is only named with a version");

// The reason of a failed update is on the page once: in its card.
const failed = "更新失败，原因是下载中断（最后一条错误：unexpected EOF）。解决建议：检查网络后重试更新。";
const reasons = page => page.evaluate(() => [...document.querySelectorAll("body *")].filter(element =>
  element.checkVisibility() && [...element.childNodes].some(node => node.nodeType === 3 && node.data.includes("下载中断"))).length);
await about({ phase: "failed", currentVersion: "0.2.5", latestVersion: "0.2.6", message: failed, retryable: true }, known, async (page, region) => {
  await region.locator(".failure-card").getByText("下载中断").waitFor();
  assert.equal(await region.locator(".about-update-row strong").innerText(), "更新失败");
  assert.equal(await reasons(page), 1);
  // Away from About the sidebar's notice is the only one, so it shows.
  await page.getByRole("navigation", { name: "设置分组" }).getByRole("button", { name: "通用", exact: true }).click();
  await page.locator(".app-update-error").getByText("下载中断").waitFor();
  assert.equal(await reasons(page), 1);
});
// Another failure (the update before this start) is not on the page.
const previous = { phase: "failed", currentVersion: "0.2.5", latestVersion: "0.2.6", message: "上次更新未完成", retryable: true };
await about(previous, known, async (page, region) => {
  await page.locator(".app-update-error").getByText("上次更新未完成").first().waitFor({ state: "attached" });
  await page.evaluate(message => window.dispatchEvent(new CustomEvent("cage-app-update", { detail: { phase: "failed", currentVersion: "0.2.5", message } })), failed);
  await region.locator(".failure-card").getByText("下载中断").waitFor();
  await page.locator(".app-update-error").getByText("上次更新未完成").waitFor();
});
console.log("PASS: a failed update's reason shows once, and a notice about another failure stays");
