import { reportDiagnostic } from "./diagnostics.mjs";
import { translate } from "./message-catalog.mjs";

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

// Why something could not be shared: the kind the log names, then the fact
// and the advice the user sees.
export const clipboardCauses = {
  "text-size": ["文本超过 2 MB", "分段复制"],
  "image-size": ["图片超过 20 MB", "缩小图片后重新复制"],
  "image-pixels": ["图片超过 4000 万像素", "缩小图片后重新复制"],
  "image-limits": ["图片超过 20 MB 或 4000 万像素", "缩小图片后重新复制"],
  busy: ["剪贴板被其他程序占用", "稍后重试"],
  damaged: ["图片已损坏或格式不支持", "重新复制图片"],
  files: ["文件传递失败", "检查文件和大小；格式无法安全清理时，可在设置→通用中允许原样传递，元数据可能保留"],
  "guest-files": ["文件不存在或无法读取", "检查文件后重新复制"],
  "guest-limits": ["文件不存在，或内容超过大小限制", "检查文件和大小后重新复制"],
  "host-unread": ["本机剪贴板的新内容无法读取", "在本机重新复制"],
  refused: ["环境无法接收这份内容", "重新复制"],
  timeout: ["环境 8 秒内没有确认", "稍后重试"],
  unknown: ["未知错误", "重新复制；仍失败时导出诊断包"],
};
export const clipboardFailures = {
  paste: "粘贴失败，原因是{0}。解决建议：{1}。",
  toGuest: "复制到环境失败，原因是{0}。解决建议：{1}。",
  toHost: "复制到本机失败，原因是{0}。解决建议：{1}。",
};
// Messages of the desktop apps and the guest that tell a cause. They only
// choose a text above. Others can be system text, or come from a program in
// the guest, and are never shown.
const causeMessages = [
  [/^(文本不能超过 2 MB|剪贴板内容超过 2 MB)/, "text-size"],
  [/^图片不能超过 20 MB 或 4000 万像素/, "image-limits"],
  [/^图片不能超过 20 MB/, "image-size"],
  [/^图片不能超过 4000 万像素/, "image-pixels"],
  [/^剪贴板被其他程序占用/, "busy"],
  [/^图片无法读取/, "damaged"],
  [/^剪贴板文件无法共享/, "guest-files"],
  [/^剪贴板内容无法共享，请检查/, "guest-limits"],
  [/^(剪贴板文件|剪贴板支持普通文件|每个文件不能超过|文件已变化|请选择 1 至 100 个文件|无法读取所选剪贴板文件)/, "files"],
];
// native() translates what it throws and keeps the original as the cause.
const causeOf = error => {
  if (error?.kind) return error.kind;
  const message = typeof error === "string" ? error : error?.cause?.message || error?.message || "";
  return causeMessages.find(([pattern]) => pattern.test(message))?.[1] || "unknown";
};
const failureText = (failure, kind) => translate(clipboardFailures[failure], ...clipboardCauses[kind].map(text => translate(text)));

// One copied item cannot be shared; the connection itself is fine.
class ClipboardContentError extends Error {
  constructor(kind) { super(kind); this.kind = kind; }
}

// What the log may say about copied content: never the content itself, a
// file name or a path.
const describe = content => content?.text !== undefined ? `text, ${content.text.length} characters`
  : content?.png !== undefined ? `image, about ${Math.floor(content.png.length * 3 / 4)} bytes`
    : content?.files !== undefined ? "files" : "unknown content";

// Stands for a guest copy that cannot be shared.
const privateCopy = "private";
const isFiles = encoded => Boolean(encoded?.startsWith('{"files"'));

// The guest's own limits. Larger content is not sent: the guest would refuse
// it, and the relay closes the connection for a message over 30 MiB, which
// would then be sent again after every reconnect.
const textLimit = 2 * 1024 * 1024, imageLimit = 20 * 1024 * 1024;
function sizeError({ text, png }) {
  if (text !== undefined && (text.length > textLimit || new TextEncoder().encode(text).length > textLimit)) return "text-size";
  if (png !== undefined && png.length / 4 * 3 - png.match(/=*$/)[0].length > imageLimit) return "image-size";
  return "";
}

// What was shared with each recent desktop when its connection ended. Showing
// another desktop and coming back makes a new connection.
const memories = new Map();
export function clipboardMemory(target) {
  const memory = memories.get(target) || {};
  memories.delete(target); memories.set(target, memory);
  if (memories.size > 8) memories.delete(memories.keys().next().value);
  return memory;
}

// One connection owns clipboard synchronization for the workbench window,
// including while its remote canvas is hidden or the window is unfocused.
export function shareClipboard({ connect, native, onStatus, setActive, memory = {}, interval = 300, schedule = setTimeout, isVisible = () => true, now = Date.now, report = message => reportDiagnostic("frontend", message) }) {
  let socket, timer, retry, disposed = false, revision, generation = 0, guestReady = false, guestSession, failures = 0;
  let visible = Boolean(isVisible());
  let polling, writes = Promise.resolve(), serial = 0, errorShown = false, acknowledgedRevision;
  // The host content last read, what the guest last held, and what both
  // sides last held. guestUnsure: the guest may hold something else by now.
  // guestNewer: what it holds is newer than the host's content at `revision`.
  let hostContent, guestContent, sharedContent, guestUnsure = true, guestNewer = false;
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
  // Host content whose acknowledgement may still come after it was postponed.
  let late;
  // Connections tried since sharing last worked.
  let reconnects = 0;
  // shared-clipboard.py explains the features. Older guests have none.
  let features = [], seen = 0;
  const supports = feature => features.includes(feature);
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
  // Content is slow when the connection ended twice in a row before the guest
  // acknowledged it. Once could be the connection's fault.
  const lose = encoded => {
    if (encoded) memory.slow = { encoded, losses: memory.slow?.encoded === encoded ? memory.slow.losses + 1 : 1 };
  };
  const slow = encoded => Boolean(encoded) && memory.slow?.encoded === encoded && memory.slow.losses >= 2;
  const invalidateSession = () => {
    generation++; sessionGeneration++;
    sessionController.abort(); sessionController = new AbortController();
    // Host content from before this moment is older than what is copied in
    // the guest until the next connection.
    if (started) Object.assign(memory, {
      lost: native("clipboardRevision").catch(() => undefined),
      revision, acknowledgedRevision, deferredFiles, hostContent, guestContent, sharedContent, guestNewer, unshareable,
    });
    guestReady = false; started = false; revision = undefined; acknowledgedRevision = undefined; deferredFiles = undefined;
    hostContent = undefined; guestContent = undefined; sharedContent = undefined; guestUnsure = true; guestNewer = false;
    unshareable = undefined; late = undefined;
    replaceGuestCopy(); hostWrite = undefined;
    polling = undefined; writes = Promise.resolve();
    for (const pending of acknowledgements.values()) { lose(pending.encoded); pending.reject(); }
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
  const notify = (failure, kind) => { if (!disposed && !errorShown) { errorShown = true; onStatus(failureText(failure, kind)); } };
  const log = (direction, what, outcome) => report(`clipboard: ${direction}, ${what}, ${outcome}`);
  // `encoded` names the content, to notice when it is slow.
  const send = (connection, content, encoded) => new Promise((resolve, reject) => {
    const id = ++serial;
    const timeout = setTimeout(() => {
      acknowledgements.delete(id);
      // The guest has answered something else on this connection, so only
      // this content is slow. It may still arrive.
      if (started && slow(encoded)) {
        reject(Object.assign(new ClipboardContentError("timeout"), { late: id }));
        return;
      }
      lose(encoded);
      reject(Object.assign(new Error("Clipboard acknowledgement timed out"), { kind: "timeout" }));
    }, 8000);
    const settle = (done, result) => { clearTimeout(timeout); done(result); };
    acknowledgements.set(id, {
      encoded, files: content.files !== undefined,
      resolve: () => settle(resolve),
      reject: () => settle(reject, new Error("Clipboard disconnected")),
      refuse: () => settle(reject, new ClipboardContentError("refused")),
    });
    try { connection.send(JSON.stringify({ ...content, ...(supports("copies") ? { seen } : {}), serial: id })); }
    catch { acknowledgements.get(id)?.reject(); acknowledgements.delete(id); }
  });
  const payload = value => typeof value.text === "string" ? { text: value.text }
    : typeof value.png === "string" ? { png: value.png }
      : typeof value.files === "string" ? { files: value.files } : null;
  // An acknowledgement or a copy from the guest shows that the connection
  // works both ways. The hello alone is too early: the guest reports its
  // copies only after a first host message, and while sharing is active the
  // window does not copy by other means.
  const begin = () => {
    if (reconnects) report(`clipboard: shared again after ${reconnects} reconnects`);
    started = true; reconnects = 0;
    setActive(true);
  };
  // Something was copied in the guest. Older host content that could not be
  // shared is not tried again: it would replace this copy.
  // What the guest already held before reconnecting says nothing about it.
  const guestCopied = (content, again) => {
    guestContent = content; guestUnsure = false;
    if (unshareable && !again) { revision = unshareable.revision; unshareable = undefined; }
    guestNewer = revision !== undefined;
  };
  // Begins sharing without replacing anything in the guest. A display that
  // holds something other than what both sides last held reports it. If the
  // host still holds that content, it also goes back where nothing is copied:
  // what the host had put there went away with the connection.
  const resume = async (current, connection, left) => {
    const lost = await memory.lost;
    if (left()) return;
    let offer = {}, encoded, fill = false;
    if (memory.guestContent !== undefined) {
      ({ revision, acknowledgedRevision, deferredFiles, hostContent, guestContent, sharedContent, unshareable } = memory);
      // A copy made in the guest since then is newer than what the host held.
      if (typeof lost === "number") revision = lost;
      if (unshareable?.revision !== revision) unshareable = undefined;
      // A file reference ends with its connection.
      if (isFiles(hostContent)) hostContent = undefined;
      if (isFiles(guestContent)) guestContent = memory.guestContent = "";
      if (isFiles(sharedContent)) sharedContent = undefined;
      fill = Boolean(sharedContent) && sharedContent === hostContent && current === acknowledgedRevision && !slow(sharedContent);
      // Only to compare, it is not sent after any loss. Otherwise this and
      // slow host content could end the connection in turns.
      if (fill || sharedContent && !memory.slow) { offer = JSON.parse(sharedContent); encoded = sharedContent; }
      else offer = { text: "" };
    } else revision = current;
    guestUnsure = !fill;
    if (fill) guestContent = sharedContent;
    else acknowledgedRevision = undefined;
    undelivered = true;
    try { await send(connection, { ...offer, resume: true, ...(fill ? { fill } : {}) }, encoded); }
    catch (error) {
      if (left() || !(error instanceof ClipboardContentError)) throw error;
      guestUnsure = true; acknowledgedRevision = undefined;
      await send(connection, { text: "", resume: true }).catch(() => { throw new Error("The guest cannot resume sharing"); });
    }
  };
  // Returns false when the connection failed instead. An explicit paste tries
  // at once and reports its own failure, so it does not lengthen the pause.
  const postponeHost = async (current, kind, explicit, connection, left) => {
    const same = unshareable?.revision === current;
    const attempts = same ? unshareable.attempts + (explicit ? 0 : 1) : 1;
    unshareable = { revision: current, attempts, next: now() + clipboardContentDelay(attempts) };
    undelivered = true;
    if (!explicit && attempts === 3) { errorShown = false; notify("toGuest", kind); }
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
    const currentSocket = socket, session = sessionGeneration;
    let currentGeneration = generation;
    const left = () => disposed || socket !== currentSocket || session !== sessionGeneration;
    const replaced = () => disposed || !guestReady || socket !== currentSocket || currentGeneration !== generation;
    let releaseFiles = () => {}, current, what = describe(), step = "read";
    // While the guest holds the newer copy, a paste needs nothing from the
    // host either.
    const settled = () => !initial && current === revision &&
      (guestNewer || current === acknowledgedRevision || !explicit && current === deferredFiles);
    try {
      current = await native("clipboardRevision");
      if (typeof current !== "number") throw new Error("Clipboard revision unavailable");
      if (!started && supports("resume")) {
        await resume(current, currentSocket, left);
        if (left()) return;
        // The guest has answered. There may be nothing to send after this,
        // and the next reconnect must not wait longer for that.
        failures = 0;
        // Copies reported so far are compared with the host below.
        currentGeneration = generation; initial = false;
        current = await native("clipboardRevision");
      }
      if (settled()) return;
      if (!initial && !explicit && unshareable?.revision === current && now() < unshareable.next) return;
      const whole = initial || undelivered || !started;
      let value;
      try {
        value = await native("clipboardSyncRead", explicit ? (whole ? { initial: true } : {}) : (whole ? { defer_files: true, initial: true } : { defer_files: true }));
      } catch (error) {
        throw new ClipboardContentError(causeOf(error));
      }
      releaseFiles = retainFiles(value);
      const deferred = value?.files_pending === true;
      if (deferred && explicit) throw new ClipboardContentError("unknown");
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
      what = deferred ? "files" : describe(content);
      const finalRevision = await native("clipboardRevision");
      if (replaced() || value.revision !== finalRevision) { undelivered = true; return; }
      current = value.revision;
      // It may be a guest copy that was written to the host during the read.
      if (settled()) return;
      if (!content) throw new ClipboardContentError("unknown");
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
      step = "send";
      if (oversized) throw new ClipboardContentError(oversized);
      if (guestUnsure || encoded !== guestContent) {
        // Slow content waits like content that cannot be shared, and is never
        // the first message: without an answer to that, the connection ends.
        if (slow(encoded) && (!started || !explicit && unshareable?.revision !== current)) {
          throw new ClipboardContentError("timeout");
        }
        try { await send(currentSocket, content, encoded); }
        catch (error) {
          if (error.late) guestUnsure = true;
          if (error.late && !files) late = { serial: error.late, revision: current, encoded };
          throw error;
        }
        memory.slow = undefined;
        failures = 0;
      }
      if (replaced()) return;
      if (unshareable?.revision === current) log("host to guest", what, `shared after ${unshareable.attempts} failures`);
      unshareable = undefined;
      if (deferred) deferredFiles = current;
      else acknowledgedRevision = current;
      guestContent = sharedContent = encoded; guestUnsure = false;
      undelivered = false;
      errorShown = false;
      failures = 0;
    } catch (error) {
      if (left()) return;
      const kind = causeOf(error);
      if (error instanceof ClipboardContentError) {
        // A guest copy made meanwhile is newer than this content.
        if (currentGeneration !== generation) { undelivered = true; return; }
        log("host to guest", what, `${step} failed: ${kind}`);
        const connected = await postponeHost(current, kind, explicit, currentSocket, left);
        if (left()) return;
        if (connected && explicit) throw new Error(failureText("paste", kind));
        if (connected) return;
      }
      log("host to guest", what, `connecting again, ${step} failed: ${kind}`);
      notify("toGuest", kind);
      setActive(false);
      undelivered = true;
      currentSocket.close();
      throw new Error(failureText("paste", kind));
    } finally { releaseFiles(); }
  };
  const poll = (initial = false, explicit = false) => {
    if (!polling) {
      const current = readHost(initial, explicit).finally(() => { if (polling === current) polling = undefined; });
      polling = current;
    }
    return polling;
  };
  // After reconnecting, the guest reports again what it already held. That
  // is no new copy: it is newer than the host's content only if it was then,
  // and never when both sides held it.
  const heldBefore = content => {
    if (started || content !== memory.guestContent && content !== sharedContent) return "";
    if (content !== memory.guestContent || !memory.guestNewer) return "older";
    revision = memory.revision;
    return "newer";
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
      features = Array.isArray(hello.features) ? hello.features : [];
      guestReady = supported && hello.available === true;
      if (!guestReady) setActive(false);
      if (guestReady && (!previouslyReady || revision === undefined)) void poll(true).catch(() => {});
      return;
    }
    if (value.ack) {
      const pending = acknowledgements.get(value.ack);
      acknowledgements.delete(value.ack);
      if (pending) { begin(); pending.resolve(); }
      if (late && value.ack === late.serial) {
        if (revision === late.revision && !guestNewer) {
          report("clipboard: host to guest, slow content arrived");
          acknowledgedRevision = revision;
          guestContent = sharedContent = late.encoded; guestUnsure = false;
          unshareable = undefined; memory.slow = undefined;
          undelivered = false;
        }
        late = undefined;
      }
      return;
    }
    if (value.copy > seen) seen = value.copy;
    if (value.error) {
      // With a serial, the guest could not take that host content. Without
      // one, it could not share a copy of its own; an older guest names no
      // serial for either. The connection works in all three cases.
      const refused = value.serial ? [value.serial] : supports("refusals") ? [] : [...acknowledgements.keys()];
      const files = refused.some(id => acknowledgements.get(id)?.files);
      for (const id of refused) {
        acknowledgements.get(id)?.refuse(); acknowledgements.delete(id);
      }
      if (refused.length) {
        // One display may have taken the content that another refused.
        guestUnsure = true;
        // An older guest keeps files it refused until the connection ends.
        // The paste reports its failure first.
        const connection = socket;
        if (files && !supports("refusals")) setTimeout(() => { if (socket === connection) connection.close(); }, 0);
        return;
      }
      const again = heldBefore(privateCopy), kind = causeOf(value.error);
      log("guest to host", describe(), `read failed: ${kind}${again ? ", reported before" : ""}`);
      if (again === "older") return;
      // The guest does not use host content that is still on its way.
      if (acknowledgements.size) generation++;
      guestCopied(privateCopy, again);
      replaceGuestCopy();
      if (!again) { errorShown = false; notify("toHost", kind); }
      return;
    }
    const content = payload(value);
    if (!content) return;
    const release = retainFiles(content);
    if (!guestReady) { release(); return; }
    const encoded = JSON.stringify(content), again = heldBefore(encoded);
    begin();
    if (again === "older") { guestContent = encoded; guestUnsure = false; release(); return; }
    generation++;
    guestCopied(encoded, again);
    // This copy crossed host content that is still on its way. It wins on
    // both sides: the guest does not use that content. An older guest does,
    // after making this copy, so it gets the copy back.
    const copy = { content, encoded, attempts: 0, release, crossed: acknowledgements.size > 0 && !supports("copies") };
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
          if (unshareable?.revision === current) throw Object.assign(new Error("The host clipboard cannot be read"), { kind: "host-unread" });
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
        if (copy.attempts) log("guest to host", describe(copy.content), `shared after ${copy.attempts} failures`);
        guestCopy = undefined;
        guestNewer = false;
        errorShown = false;
        failures = 0;
        if (copy.crossed) {
          guestUnsure = true;
          acknowledgedRevision = undefined;
          undelivered = true;
          void Promise.resolve(polling).catch(() => {}).then(() => poll()).catch(() => {});
          return;
        }
        acknowledgedRevision = revision;
        sharedContent = copy.encoded;
        undelivered = false;
        return;
      }
      throw new Error("The host clipboard keeps changing");
    }).catch(error => {
      if (left() || copy !== guestCopy) return;
      const kind = causeOf(error);
      copy.attempts++;
      log("guest to host", describe(copy.content), `write failed: ${kind}`);
      if (copy.attempts === 3) { errorShown = false; notify("toHost", kind); }
      copy.timer = setTimeout(() => writeGuestCopy(copy), clipboardContentDelay(copy.attempts));
    }).finally(() => {
      copy.writing = false;
      if (copy !== guestCopy) copy.release();
    });
  };
  const startTimer = () => {
    if (disposed || timer !== undefined || !visible || socket?.readyState !== 1) return;
    timer = setInterval(() => void poll().catch(() => {}), interval);
  };
  const stopTimer = () => {
    if (timer !== undefined) { clearInterval(timer); timer = undefined; }
  };
  const open = () => {
    if (disposed) return;
    features = []; seen = 0;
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
      if (started) report("clipboard: the connection ended");
      reconnects++;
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
      if (!disposed && guestReady && socket?.readyState === 1) void poll().catch(() => {});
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
