import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

const en = process.env.SMOKE_LANG === "en";
const labels = en
  ? { settings: "Settings", recovery: "Environment and recovery", incomplete: "Quick switch incomplete", stage: "Write hardware identity", complete: "Quick in-place switch complete", skipped: "Uncleaned items", browser: "Full browser profile and sign-ins" }
  : { settings: "设置", recovery: "环境与恢复", incomplete: "快速换机未完成", stage: "写入硬件身份", complete: "已完成原地快速换机", skipped: "未清理项目", browser: "浏览器完整资料与登录态" };
const info = {
  supported: true, ready: true, vm_running: true, runtime_kind: "qemu", host_os: "windows",
  current: { hostname: "ORIGINAL" }, targets: [{ id: "browser_profile", title: "浏览器完整资料与登录态" }], protected: [], archives: [], recovery_batches: [], audio_models: [],
  last_result: {
    mode: "quick", incomplete: true, stage: "写入硬件身份", completed_at: 0,
    os_rotated: true, cleaned_items: ["browser_profile"], skipped_items: [],
    before: { hostname: "ORIGINAL" }, after: {},
  },
};
const { browser, page, errors } = await createWorkbench({
  waitForReady: false,
  beforeNavigate: async (page, state) => {
    Object.assign(state.status, { vm_running: true, ready: true });
    if (en) await page.route("**/api/client/language", route => route.fulfill({ json: { language: "en", active: "en", system: "en" } }));
    await page.route("**/api/host-tools", route => route.fulfill({ json: { plugins: [] } }));
    await page.route("**/api/environment/device-reset", route => route.fulfill({ json: info }));
    await page.route("**/api/environment/storage", route => route.fulfill({ json: { directory: "test-storage", custom: false, has_environment: true } }));
  },
});
async function openSummary() {
  await page.getByRole("button", { name: labels.settings, exact: true }).click();
  await page.getByRole("navigation").getByRole("button", { name: labels.recovery, exact: true }).click();
  await page.locator(".environment-device-reset .cache-result").waitFor();
  return page.locator(".environment-device-reset .cache-result");
}
try {
  const summary = await openSummary();
  assert.equal(await summary.locator("strong").first().textContent(), labels.incomplete);
  await summary.getByText(labels.stage, { exact: true }).waitFor();
  assert.equal(await summary.locator(".device-reset-diff").count(), 0, "incomplete reset showed a committed identity");
  assert.equal((await summary.textContent()).includes("1970"), false, "incomplete reset showed an epoch completion time");
  await page.reload();
  const reloaded = await openSummary();
  await reloaded.getByText(labels.incomplete, { exact: true }).waitFor();
  info.last_result = {
    ...info.last_result, incomplete: false, stage: "", completed_at: 1806422400,
    after: { hostname: "REPLACEMENT", mac_suffix: "..:12:34", uuid_prefix: "abcd1234" },
  };
  await page.reload();
  const completed = await openSummary();
  assert.ok((await completed.locator("strong").first().textContent()).includes(labels.complete));
  assert.ok((await completed.textContent()).includes("REPLACEMENT"));
  // Older results can have skipped items without the new incomplete flag.
  info.last_result = { ...info.last_result, skipped_items: ["browser_profile"] };
  await page.reload();
  const partial = await openSummary();
  assert.equal(await partial.locator("strong").first().textContent(), labels.incomplete);
  assert.ok((await partial.textContent()).includes(labels.skipped));
  assert.ok((await partial.textContent()).includes(labels.browser));
  assert.equal((await partial.textContent()).includes(labels.complete), false);
  assert.deepEqual(errors, []);
  console.log(`${en ? "en" : "zh"}: incomplete and partial resets stay incomplete after reload; completed reset shows its committed identity.`);
} finally {
  await browser.close();
}
