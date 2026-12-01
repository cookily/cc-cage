import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

// The block above the status bar, with the clipboard's own notices: a
// stand-in guest reports a failure and then a copy. Nothing here reaches a
// running Cage. With CAGE_SHOTS set to a folder, each state is saved there.
const shots = process.env.CAGE_SHOTS || "";

for (const [width, height, theme] of [[1280, 760, "light"], [900, 620, "dark"]]) {
  let revision = 1, guest, copy = 0;
  const { browser, page, errors } = await createWorkbench({
    viewport: { width, height },
    mockWebSockets: false,
    nativeRequest: async ({ action }) => {
      if (action === "clipboardRevision") return revision;
      if (action === "clipboardSyncRead") return { text: "host", revision };
      if (action === "clipboardSyncWrite") return { revision: ++revision };
      return null;
    },
    beforeNavigate: async (page, state) => {
      await page.emulateMedia({ colorScheme: theme });
      Object.assign(state.status, { ready: true, vm_running: true, network_open: true });
      await page.routeWebSocket("**/api/**", (socket) => {
        if (!new URL(socket.url()).pathname.endsWith("/api/clipboard")) return socket.close();
        guest = socket;
        socket.onMessage((data) => {
          const message = JSON.parse(data);
          if (message.serial) socket.send(JSON.stringify({ ack: message.serial }));
        });
        socket.send(JSON.stringify({ hello: { version: 1, os: "linux", session: "s", formats: ["text", "png", "files"], available: true, features: ["refusals", "copies", "resume"] } }));
      });
    },
  });
  const notice = page.locator(".notice");
  const fail = () => guest.send(JSON.stringify({ error: "剪贴板文件无法共享，请检查文件是否仍存在及读取权限。", copy: ++copy }));
  const succeed = () => guest.send(JSON.stringify({ text: "copy " + copy, copy: ++copy }));
  const gone = async () => {
    const started = Date.now();
    await notice.waitFor({ state: "detached", timeout: 15000 });
    return Date.now() - started;
  };
  const shot = async (name) => {
    if (shots) await page.screenshot({ path: `${shots}/${theme}-${width}-${name}.png`, animations: "disabled" });
  };
  try {
    await page.waitForTimeout(3000);
    await page.mouse.move(5, 5);
    // Another notice, such as the sound's, may show first.
    if (await notice.count()) await gone();

    // A failure: its whole text, above the status bar, for 10 seconds.
    fail();
    await notice.getByText("复制到本机失败", { exact: true }).waitFor();
    await notice.getByText("文件不存在或无法读取，请检查后重新复制", { exact: true }).waitFor();
    assert.equal(await notice.getAttribute("data-state"), "fail");
    const place = await notice.evaluate((element) => {
      const box = element.getBoundingClientRect(), bar = document.querySelector(".status-bar").getBoundingClientRect();
      const cut = [...element.querySelectorAll("p")].some((p) => p.scrollWidth > p.clientWidth + 1);
      return { inside: box.left >= 0 && box.right <= innerWidth, above: box.bottom <= bar.top, cut };
    });
    assert.deepEqual(place, { inside: true, above: true, cut: false });
    await page.waitForTimeout(500);
    await shot("failure");
    const failure = await gone();
    assert.ok(failure > 8000 && failure < 11000, `a failure stayed ${failure + 500} ms`);

    // A success: 2.5 seconds.
    succeed();
    await notice.getByText("已复制到本机", { exact: true }).waitFor();
    assert.equal(await notice.getAttribute("data-state"), "done");
    await page.waitForTimeout(400);
    await shot("success");
    const success = await gone();
    assert.ok(success > 1200 && success < 3500, `a success stayed ${success + 400} ms`);

    // Not while the pointer is on it. Away from it, its time starts again.
    succeed();
    await notice.waitFor();
    await notice.hover();
    await page.waitForTimeout(4000);
    assert.equal(await notice.count(), 1, "it went away under the pointer");
    await page.mouse.move(5, 5);
    const left = await gone();
    assert.ok(left > 1500 && left < 3500, `it stayed ${left} ms after the pointer left`);

    // A newer one replaces it, and the cross closes it.
    fail();
    await notice.getByText("复制到本机失败", { exact: true }).waitFor();
    succeed();
    await notice.getByText("已复制到本机", { exact: true }).waitFor();
    assert.equal(await notice.count(), 1);
    await gone();
    fail();
    await notice.getByRole("button", { name: "关闭", exact: true }).click();
    assert.ok(await gone() < 500);
    assert.deepEqual(errors, []);
    console.log(`PASS: ${width} px, ${theme}`);
  } finally { await browser.close(); }
}
