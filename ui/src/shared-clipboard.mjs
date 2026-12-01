import { reportDiagnostic } from "./diagnostics.mjs";

export async function copyGuestText({ request, sendCopy, valid }) {
  const before = await request({ phase: "prepare" });
  if (!valid() || typeof before.revision !== "number" || typeof before.session !== "string") throw new Error("复制窗口已变化，请重新选择文本。");
  await sendCopy();
  if (!valid()) throw new Error("复制窗口已变化，请重新选择文本。");
  const result = await request({ phase: "read", revision: before.revision, session: before.session });
  if (!valid() || result.session !== before.session || result.revision === before.revision || typeof result.text !== "string") {
    throw new Error("未收到新的选中文本，请重新选择后复制。");
  }
  return { text: result.text };
}

// A guest whose clipboard service keeps failing, for example while its
// components wait for an update, must not be hit every 1.5 seconds.
export const clipboardReconnectDelay = failures => Math.min(1500 * 2 ** Math.max(0, failures), 30000);

// Content that could not be shared is tried again after a growing pause.
export const clipboardContentDelay = attempts => Math.min(300 * 2 ** attempts, 300000);

// One copied item cannot be shared; the connection itself is fine.
class ClipboardContentError extends Error {}

// The guest's own limits. Larger content is not sent: the guest would refuse
// it, and the relay closes the connection for a message over 30 MiB, which
// would then be sent again after every reconnect.
const textLimit = 2 * 1024 * 1024, imageLimit = 20 * 1024 * 1024;
function sizeError({ text, png }) {
  if (text !== undefined && (text.length > textLimit || new TextEncoder().encode(text).length > textLimit)) return "文本不能超过 2 MB";
  if (png !== undefined && png.length / 4 * 3 - png.match(/=*$/)[0].length > imageLimit) return "图片不能超过 20 MB";
  return "";
}

// One connection owns clipboard synchronization for the workbench window,
// including while its remote canvas is hidden or the window is unfocused.
export function shareClipboard({ connect, native, onStatus, setActive, interval = 300, schedule = setTimeout, isVisible = () => true, now = Date.now, report = message => reportDiagnostic("frontend", message) }) {
  let socket, timer, retry, disposed = false, revision, generation = 0, guestReady = false, guestSession, failures = 0;
  let visible = Boolean(isVisible());
  let polling, writes = Promise.resolve(), serial = 0, errorShown = false, acknowledgedRevision;
  // The host content last read, and what both sides last held. guestChanged:
  // the guest may hold something else by now. guestNewer: it does, and that
  // is newer than what the host holds at `revision`.
  let hostContent, sharedContent, guestChanged = true, guestNewer = false;
  // The guest has answered on this connection, so it reports its own copies.
  let started = false;
  // The newest guest copy, until the host holds it or a newer copy on either
  // side replaces it. While it cannot be written, it is tried again.
  let guestCopy;
  // The guest copy being written to the host. The host can show it before
  // the native side reports its new revision.
  let hostWrite;
  // A host copy that was read but never reached the guest. The native side
  // may already count it as seen, so the next read asks for it in full.
  let undelivered = false;
  // The host content that could not be shared: locked by another program,
  // damaged, too large, or refused by the guest. Only this content waits.
  // Closing the connection for it would stop copies both ways, for as long
  // as it stays on the clipboard (16 hours on one PC, 2026-11-29).
  let unshareable;
  let sessionGeneration = 0, deferredFiles;
  let sessionController = new AbortController();
  const acknowledgements = new Map();
  const fileReferences = new Map();
  const retainFiles = value => {
    const id = value?.files;
    if (typeof id !== "string") return () => {};
    fileReferences.set(id, (fileReferences.get(id) || 0) + 1);
    return () => {
      const remaining = fileReferences.get(id) - 1;
      if (remaining) { fileReferences.set(id, remaining); return; }
      fileReferences.delete(id);
      void native("clipboardSyncRelease", { files: id }).catch(() => {});
    };
  };
  const disconnected = () => new Error("剪贴板连接已变化，请确认客机已连接后重新粘贴。");
  const replaceGuestCopy = next => {
    const previous = guestCopy;
    guestCopy = next;
    clearTimeout(previous?.timer);
    // A write in progress still reads the files, and releases them itself.
    if (previous && !previous.writing) previous.release();
  };
  const invalidateSession = () => {
    generation++; sessionGeneration++;
    sessionController.abort(); sessionController = new AbortController();
    guestReady = false; started = false; revision = undefined; acknowledgedRevision = undefined; deferredFiles = undefined;
    hostContent = undefined; sharedContent = undefined; guestChanged = true; guestNewer = false;
    unshareable = undefined;
    replaceGuestCopy(); hostWrite = undefined;
    polling = undefined; writes = Promise.resolve();
    for (const pending of acknowledgements.values()) pending.reject();
    acknowledgements.clear();
    setActive(false);
    void native("clipboardSyncCancel").catch(() => {});
  };
  const requireSession = signal => {
    if (disposed || signal.aborted || !guestReady || socket?.readyState !== 1) throw disconnected();
  };
  const waitForSession = (work, signal) => new Promise((resolve, reject) => {
    const abort = () => { signal.removeEventListener("abort", abort); reject(disconnected()); };
    Promise.resolve(work).then(resolve, reject).finally(() => signal.removeEventListener("abort", abort));
    if (signal.aborted) abort();
    else signal.addEventListener("abort", abort, { once: true });
  });
  const warn = () => { if (!disposed && !errorShown) { errorShown = true; onStatus("剪贴板共享暂未完成。请检查文件和大小；若格式无法安全清理，可在设置→通用中明确允许原样传递，元数据可能保留。"); } };
  const send = (connection, content) => new Promise((resolve, reject) => {
    const id = ++serial;
    const timeout = setTimeout(() => {
      acknowledgements.delete(id);
      report("clipboard: the guest did not acknowledge host content within 8 seconds");
      reject(new Error("Clipboard acknowledgement timed out"));
    }, 8000);
    const settle = (done, result) => { clearTimeout(timeout); done(result); };
    acknowledgements.set(id, {
      resolve: () => settle(resolve),
      reject: () => settle(reject, new Error("Clipboard disconnected")),
      refuse: () => settle(reject, new ClipboardContentError("剪贴板尚未同步，请重新复制后重试")),
    });
    try { connection.send(JSON.stringify({ ...content, serial: id })); }
    catch { acknowledgements.get(id)?.reject(); acknowledgements.delete(id); }
  });
  const payload = value => typeof value.text === "string" ? { text: value.text }
    : typeof value.png === "string" ? { png: value.png }
      : typeof value.files === "string" ? { files: value.files } : null;
  // An acknowledgement or a copy from the guest shows that the connection
  // works both ways. The hello alone is too early: the guest reports its
  // copies only after a first host message, and while sharing is active the
  // window does not copy by other means.
  const begin = () => { started = true; setActive(true); };
  // Something was copied in the guest. Older host content that could not be
  // shared is not tried again: it would replace this copy.
  const guestCopied = () => {
    guestChanged = true;
    if (unshareable) revision = unshareable.revision;
    unshareable = undefined;
    guestNewer = revision !== undefined;
  };
  // Returns false when the connection failed instead. An explicit paste tries
  // at once and reports its own failure, so it does not lengthen the pause.
  const postponeHost = async (current, explicit, connection, left) => {
    const same = unshareable?.revision === current;
    const attempts = same ? unshareable.attempts + (explicit ? 0 : 1) : 1;
    unshareable = { revision: current, attempts, next: now() + clipboardContentDelay(attempts) };
    undelivered = true;
    if (!explicit && attempts === 3) { errorShown = false; warn(); }
    if (started) return true;
    // The guest reports its own copies only after a first host message.
    try { await send(connection, { text: "" }); } catch { return false; }
    if (!left()) failures = 0;
    return true;
  };
  // Host files are read only for an explicit paste. Background polling asks
  // the native shell to report a file selection without opening its files.
  const readHost = async (initial = false, explicit = false) => {
    if (disposed || !guestReady || socket?.readyState !== 1) return;
    const currentSocket = socket, currentGeneration = generation, session = sessionGeneration;
    const left = () => disposed || socket !== currentSocket || session !== sessionGeneration;
    const replaced = () => disposed || !guestReady || socket !== currentSocket || currentGeneration !== generation;
    let releaseFiles = () => {}, current;
    try {
      current = await native("clipboardRevision");
      if (typeof current !== "number") throw new Error("Clipboard revision unavailable");
      // While the guest holds the newer copy, a paste needs nothing from the
      // host either.
      if (!initial && current === revision && (guestNewer || current === acknowledgedRevision || !explicit && current === deferredFiles)) return;
      if (!initial && !explicit && unshareable?.revision === current && now() < unshareable.next) return;
      const whole = initial || undelivered || !started;
      let value;
      try {
        value = await native("clipboardSyncRead", explicit ? (whole ? { initial: true } : {}) : (whole ? { defer_files: true, initial: true } : { defer_files: true }));
      } catch (error) {
        throw new ClipboardContentError(error?.message || "剪贴板尚未同步，请重新复制后重试");
      }
      releaseFiles = retainFiles(value);
      const deferred = value?.files_pending === true;
      if (deferred && explicit) throw new ClipboardContentError("剪贴板尚未同步，请重新复制后重试");
      if (!whole && value?.unchanged === true) {
        const finalRevision = await native("clipboardRevision");
        if (replaced() || value.revision !== finalRevision) return;
        revision = value.revision;
        unshareable = undefined;
        if (guestNewer) return;
        acknowledgedRevision = value.revision;
        errorShown = false;
        failures = 0;
        return;
      }
      // The guest only reports its own copies after a first host message, and
      // must not keep pasting an older selection while host files wait.
      const content = deferred ? { text: "" } : payload(value);
      const finalRevision = await native("clipboardRevision");
      if (replaced() || value.revision !== finalRevision) { undelivered = true; return; }
      current = value.revision;
      if (!content) throw new ClipboardContentError("剪贴板尚未同步，请重新复制后重试");
      // Another program may rewrite the same content, as clipboard managers
      // and remote desktops do: the revision changes, but nobody copied
      // anything. Files cannot be compared, and count as a new copy.
      const files = deferred || content.files !== undefined, oversized = sizeError(content);
      // Receiving files can take minutes, so only files may be our own then.
      if (hostWrite && current !== revision && (files || !hostWrite.content.files)) { undelivered = true; return; }
      // Content too large to share is not kept; its length tells it apart.
      const encoded = oversized ? `${oversized} ${(content.text ?? content.png).length}` : JSON.stringify(content);
      const copied = current !== revision && (files || encoded !== hostContent);
      // A guest copy that arrives before the acknowledgement is the newer one.
      revision = current;
      hostContent = files ? undefined : encoded;
      if (copied) {
        guestNewer = false;
        if (guestCopy) {
          report("clipboard: a newer host copy replaced a guest copy");
          replaceGuestCopy();
        }
      }
      if (guestNewer) {
        unshareable = undefined;
        // It waited until the host could be read.
        if (guestCopy && !guestCopy.writing) { clearTimeout(guestCopy.timer); writeGuestCopy(guestCopy); }
        return;
      }
      if (oversized) throw new ClipboardContentError(oversized);
      if (guestChanged || encoded !== sharedContent) {
        await send(currentSocket, content);
        failures = 0;
      }
      if (replaced()) return;
      unshareable = undefined;
      if (deferred) deferredFiles = current;
      else acknowledgedRevision = current;
      sharedContent = encoded; guestChanged = false;
      undelivered = false;
      errorShown = false;
      failures = 0;
    } catch (error) {
      if (left()) return;
      if (error instanceof ClipboardContentError) {
        // A guest copy made meanwhile is newer than this content.
        if (currentGeneration !== generation) { undelivered = true; return; }
        const connected = await postponeHost(current, explicit, currentSocket, left);
        if (left()) return;
        if (connected && explicit) throw error;
        if (connected) return;
      }
      warn();
      setActive(false);
      revision = undefined; undelivered = true;
      currentSocket.close();
      throw new Error("Clipboard synchronization failed");
    } finally { releaseFiles(); }
  };
  const poll = (initial = false, explicit = false) => {
    if (!polling) {
      const current = readHost(initial, explicit).finally(() => { if (polling === current) polling = undefined; });
      polling = current;
    }
    return polling;
  };
  const receive = (value) => {
    if (value.hello) {
      const hello = value.hello;
      const supported = hello.version === 1 && ["linux", "windows", "darwin"].includes(hello.os) &&
        typeof hello.session === "string" && hello.session.length > 0 &&
        ["text", "png", "files"].every(format => hello.formats?.includes(format));
      const previouslyReady = guestReady;
      if (previouslyReady && (guestSession !== hello.session || !supported || !hello.available)) invalidateSession();
      guestSession = hello.session;
      guestReady = supported && hello.available === true;
      if (!guestReady) setActive(false);
      if (guestReady && (!previouslyReady || revision === undefined)) void poll(true).catch(warn);
      return;
    }
    if (value.ack) {
      const pending = acknowledgements.get(value.ack);
      acknowledgements.delete(value.ack);
      if (pending) { begin(); pending.resolve(); }
      return;
    }
    if (value.error) {
      // With a serial, the guest could not take that host content. Without
      // one, it could not share a copy of its own; an older guest names no
      // serial for either. The connection works in all three cases.
      const refused = value.serial ? [value.serial] : [...acknowledgements.keys()];
      report(`clipboard: the guest could not ${value.serial || refused.length ? "take host content" : "share a copy"}`);
      for (const id of refused) {
        acknowledgements.get(id)?.refuse(); acknowledgements.delete(id);
      }
      // One display may have taken the content that another refused.
      if (refused.length) { guestChanged = true; return; }
      guestCopied();
      replaceGuestCopy();
      errorShown = false; warn();
      return;
    }
    const content = payload(value);
    if (!content) return;
    const release = retainFiles(content);
    if (!guestReady) { release(); return; }
    generation++;
    begin();
    guestCopied();
    // The guest takes host content that is still on its way after making
    // this copy. The copy wins on both sides, so the guest gets it back.
    const copy = { content, encoded: JSON.stringify(content), attempts: 0, release, crossed: acknowledgements.size > 0 };
    replaceGuestCopy(copy);
    writeGuestCopy(copy);
  };
  const writeGuestCopy = copy => {
    const currentSocket = socket, session = sessionGeneration;
    const left = () => disposed || socket !== currentSocket || session !== sessionGeneration;
    copy.writing = true;
    writes = writes.then(async () => {
      // The first read may be one that this guest copy has made void.
      for (let tries = 0; tries < 5; tries++) {
        if (copy !== guestCopy) return;
        const current = await native("clipboardRevision");
        if (copy !== guestCopy) return;
        if (current !== revision) {
          // A new host copy replaces this one. While the host cannot be read,
          // nobody knows whether there is one, so this copy waits.
          await poll().catch(() => {});
          if (unshareable?.revision === current) break;
          continue;
        }
        if (copy.encoded !== hostContent) {
          hostWrite = copy;
          let result;
          try { result = await native("clipboardSyncWrite", { ...copy.content, revision: current }); }
          finally { if (hostWrite === copy) hostWrite = undefined; }
          if (left()) return;
          if (result.superseded) continue;
          // Also when a newer guest copy follows: this is what the host holds.
          revision = result.revision; hostContent = copy.encoded;
          if (copy === guestCopy) onStatus(copy.content.files ? "文件已复制到本机，可在本机粘贴" : "已复制到本机");
        }
        if (copy !== guestCopy) return;
        guestCopy = undefined;
        guestNewer = false;
        errorShown = false;
        failures = 0;
        if (copy.crossed) {
          acknowledgedRevision = undefined;
          undelivered = true;
          void Promise.resolve(polling).catch(() => {}).then(() => poll()).catch(warn);
          return;
        }
        acknowledgedRevision = revision;
        sharedContent = copy.encoded; guestChanged = false;
        undelivered = false;
        return;
      }
      throw new Error("The host clipboard is not available");
    }).catch(() => {
      if (left() || copy !== guestCopy) return;
      copy.attempts++;
      if (copy.attempts === 3) { errorShown = false; warn(); }
      copy.timer = setTimeout(() => writeGuestCopy(copy), clipboardContentDelay(copy.attempts));
    }).finally(() => {
      copy.writing = false;
      if (copy !== guestCopy) copy.release();
    });
  };
  const startTimer = () => {
    if (disposed || timer !== undefined || !visible || socket?.readyState !== 1) return;
    timer = setInterval(() => void poll().catch(warn), interval);
  };
  const stopTimer = () => {
    if (timer !== undefined) { clearInterval(timer); timer = undefined; }
  };
  const open = () => {
    if (disposed) return;
    socket = connect();
    const connection = socket;
    socket.onopen = () => {
      if (disposed || socket !== connection) return;
      startTimer();
    };
    socket.onmessage = event => {
      if (disposed || socket !== connection) return;
      try { receive(JSON.parse(event.data)); } catch { /* Invalid transport data is not a clipboard change. */ }
    };
    socket.onclose = () => {
      if (disposed || socket !== connection) return;
      invalidateSession(); stopTimer();
      retry = schedule(open, clipboardReconnectDelay(failures++));
    };
    socket.onerror = () => { /* onclose owns reconnects. */ };
  };
  open();
  return { poll, setVisible(next) {
    visible = Boolean(next);
    if (visible) {
      startTimer();
      if (!disposed && guestReady && socket?.readyState === 1) void poll().catch(warn);
    } else {
      stopTimer();
    }
  }, async sync() {
    const signal = sessionController.signal;
    requireSession(signal);
    for (;;) {
      await waitForSession(poll(false, true), signal);
      const pendingWrites = writes;
      await waitForSession(pendingWrites, signal);
      const sequence = generation;
      const current = await waitForSession(native("clipboardRevision"), signal);
      requireSession(signal);
      if (typeof current !== "number") throw new Error("无法确认当前剪贴板版本，请重新粘贴。");
      if ((current === acknowledgedRevision || guestNewer && current === revision) &&
          sequence === generation && pendingWrites === writes) return;
    }
  }, dispose() {
    disposed = true; invalidateSession(); stopTimer(); clearTimeout(retry);
    socket?.close();
  } };
}
