import { isMac, terminalModifier } from "./platform.mjs";
import React, {
  useEffect,
  useRef,
  useState,
  useImperativeHandle,
  forwardRef,
} from "react";
import { useAppearance } from "./appearance";
import { terminalTheme, systemCodeFont } from "./appearance-state.mjs";
import { Terminal } from "../.generated/xterm.mjs";
import { WebLinksAddon } from "@xterm/addon-web-links";
import { claudeLoginLink, isClaudeLoginLink } from "./terminal-login-link.mjs";
import { FitAddon } from "@xterm/addon-fit";
import { Unicode11Addon } from "@xterm/addon-unicode11";
import { WebglAddon } from "@xterm/addon-webgl";
import RFB from "../.generated/novnc/core/rfb.js";
import { api, writeClipboard, nativeAvailable } from "./api";
import { runtimeSocketURL } from "./client-context.mjs";
import { readClipboardContent, transferFiles, hasFiles, imagePayload, prepareClipboardPaste, sendImage } from "./image-transfer";
import { terminalClipboardText } from "./terminal-clipboard.mjs";
import { nextLiveControl, pendingControl } from "./terminal-replay.mjs";
import {
  terminalConnectTimeoutMs, terminalHistoryPlan, terminalLiveness, terminalNoticeDelayMs,
  terminalPingMessage, terminalReconnectPlan, terminalStreamPath, terminalWatchdogMs,
} from "./terminal-reconnect.mjs";
import { sendFiles, shellFilePaths } from "./file-transfer";
import { installRemoteInput } from "./remote-input";
import { desktopTextInput } from "./desktop-text-input.mjs";
import { useWindowVisibility } from "./window-visibility";
import { followDisplaySize } from "./remote-display.mjs";
import { guestKeys } from "./guest-keys.mjs";
import { RefreshCw, Clipboard, ArrowUpRight } from "lucide-react";
import { SessionAccount } from "./session-account";
import { PausedSession } from "./paused-session";
import "@xterm/xterm/css/xterm.css";
import { useTranslation, translate } from "./interface-language.mjs";

const terminalAccountRequest = (path, options) => api("/cli" + path, options.body);

export const RemoteView = forwardRef(function RemoteView(
  { visible, focused = true, keyboard, systemClipboard = true, tabId, copyScope = tabId, onStatus, onFallback, desktop = false, zoom = 1, minWidth = 0 },
  ref,
) {
  const windowVisible = useWindowVisibility();
  const screenVisible = visible && windowVisible;
  const box = useRef(),
    rfb = useRef(),
    input = useRef(),
    current = useRef({ visible, keyboard, onStatus, onFallback }),
    displayResize = useRef();
  current.current = { visible: screenVisible && focused, keyboard, systemClipboard, tabId, onStatus, onFallback, zoom, minWidth };
  const failures = useRef(0);
  const [connection, setConnection] = useState("connecting"),
    [attempt, setAttempt] = useState(0),
    [sizeError, setSizeError] = useState(false);
  useEffect(() => { displayResize.current?.update(); }, [zoom]);
  useEffect(() => { input.current?.cancelCopy(); }, [copyScope]);
  useImperativeHandle(ref, () => ({
    focus: () => rfb.current?.focus(),
    edit: (action) =>
      input.current?.focused()
        ? input.current?.edit(action)
        : false,
    copy: () => input.current?.copy(),
    receiveCopy: (value) => input.current?.receiveCopy(value),
    paste: () => input.current?.readAndPaste(),
    pasteText: (text) => input.current?.paste(text),
    transfer: () =>
      onFallback(input.current?.text() || "", "可在此使用本机复制、粘贴。"),
  }));
  useEffect(() => {
    if (!screenVisible) return;
    const container = box.current;
    if (!container) return;
    let disposed = false,
      client,
      sizing,
      keys,
      reconnectTimer;
    setConnection("connecting");
    setSizeError(false);
    const retry = () => {
      if (disposed) return;
      setConnection("disconnected");
      clearTimeout(reconnectTimer);
      reconnectTimer = setTimeout(
        () => setAttempt((v) => v + 1),
        Math.min(1000 * 2 ** failures.current++, 5000),
      );
    };
    const desktopPrefix = desktop ? "/claude-desktop" : "";
    api(`${desktopPrefix}/vnc-credentials`)
      .then(({ password, display_scale, dynamic_scale, pixel_wheel }) => {
        if (disposed) return;
        client = new RFB(
          container,
          runtimeSocketURL(`${desktopPrefix}/vnc`),
          {
            credentials: { password }, cageBrowserDisplay: !desktop,
            // The Linux browser scrolls its page by the distance of a trackpad
            // gesture. A menu or a second pane declines it and gets wheel steps.
            cageWheelSink: !desktop && pixel_wheel === true
              ? wheel => api("/browser/wheel", wheel).then(reply => reply?.handled === true)
              : undefined,
          },
        );
        rfb.current = client;
        // A Linux guest takes key events as sent; see guest-keys.mjs.
        keys = guestKeys(client.sendKey.bind(client));
        client.sendKey = keys.sendKey;
        client.scaleViewport = true;
        client.resizeSession = false;
        client.background = "#ffffff";
        client.qualityLevel = 8;
        client.compressionLevel = 2;
        client.addEventListener("connect", () => {
          if (disposed) return;
          failures.current = 0;
          setConnection("connected");
          sizing = followDisplaySize({
            client, container, desktop, density: display_scale, follow: dynamic_scale === true,
            zoom: () => current.current.zoom,
            minWidth: () => current.current.minWidth,
            resize: (size) => api(desktop ? "/claude-desktop/resize" : "/browser/resize", size),
            onError: () => setSizeError(true),
            onSuccess: () => setSizeError(false),
          });
          displayResize.current = sizing;
          const desktopText = desktop && desktopTextInput(
            client, value => api("/input", { target: "desktop", id: "desktop", ...value }),
            committed => !disposed && (committed || current.current.visible),
            () => window.cageSharedClipboardActive,
          );
          const preparePaste = () => {
            const id = current.current.tabId;
            return prepareClipboardPaste(desktop ? "desktop" : "browser", id, {
              valid: () => !disposed && current.current.visible && current.current.tabId === id,
            });
          };
          input.current = installRemoteInput({
            events: client,
            setKeyboardTarget: target => client.cageSetKeyboardTarget(target),
            sendKey: (...key) => client.sendKey(...key),
            focus: () => client.focus(),
            pasteText: text => {
              if (desktop || current.current.systemClipboard) return client.cagePasteText(text);
              const prepared = preparePaste();
              return client.cageRunInput(() => prepared.send({ text })).finally(() => prepared.dispose());
            },
            runKeyAction: action => client.cageRunInput(action),
          }, container, {
            systemClipboard: () => current.current.systemClipboard,
            claudeDesktop: desktop,
            copyText: !desktop
              ? (_sendCopy, valid, { id, context, key }) => {
                if (current.current.systemClipboard !== false) return undefined;
                if (!valid()) throw new Error("复制位置已切换，请重新复制");
                return api("/browser/" + (key === "x" ? "cut" : "copy"), { id, context });
              }
              : undefined,
            setCopyContext: desktop ? undefined : (context, valid) => client.cageRunInput(async () => {
              if (!valid()) return;
              try { await api("/browser/copy-context", { id: current.current.tabId, context }); }
              catch {
                if (valid()) {
                  input.current?.cancelCopy();
                  current.current.onStatus("复制按钮同步暂未就绪，可使用复制快捷键或文本传递");
                }
                // A metadata failure must not cancel the user's queued click.
              }
            }),
            preparePaste,
            pasteContent: (content, prepared) => {
              const id = current.current.tabId;
              const valid = () => !disposed && current.current.visible && current.current.tabId === id;
              return client.cagePasteContent(content,
                (payload) => {
                  if (!valid()) throw new Error("输入目标已切换，请重新粘贴图片");
                  return payload.files || payload.fileSelection
                    ? sendFiles(payload, desktop ? "desktop" : "browser", id, { valid })
                    : sendImage(payload, desktop ? "desktop" : "browser", id, { prepared });
                }, valid, !desktop && !current.current.systemClipboard ? text => prepared.send({ text }) : undefined);
            },
            insertText: desktop ? desktopText.insert : (text) => {
              const id = current.current.tabId;
              return client.cageRunInput(() => {
                if (disposed || !current.current.visible || current.current.tabId !== id)
                  throw new Error("输入位置已切换，请重新输入");
                return api("/browser/insert-text", { id, text });
              });
            },
            insertComposition: (id, value) => client.cageRunInput(async () => {
              if (value.mode !== "cancel" && (disposed || !current.current.visible ||
                  (desktop ? "desktop" : current.current.tabId) !== id))
                throw new Error("输入位置已切换，请重新输入");
              const result = await api("/input", { target: desktop ? "desktop" : "browser", id, ...value });
              if (value.mode !== "cancel" && !result.available)
                throw new Error("输入位置已失去焦点，请重新输入");
              return result;
            }),
            tabId: () => desktop ? "desktop" : current.current.tabId,
            caretRect: async (session) => {
              const id = desktop ? "desktop" : current.current.tabId;
              const value = desktop ? await desktopText.status(session)
                : await api("/input", { target: "browser", id, mode: "status", session });
              return !disposed && current.current.visible &&
                (desktop ? "desktop" : current.current.tabId) === id ? value : null;
            },
            mode: () => current.current.keyboard,
            isActive: () => current.current.visible,
            onStatus: (t) => current.current.onStatus(t),
            onFallback: (...args) => current.current.onFallback(...args),
          });
          if (current.current.visible && !document.activeElement?.closest(".chrome")) client.focus();
        });
        client.addEventListener("disconnect", () => {
          keys?.stop();
          if (disposed) return;
          input.current?.dispose();
          input.current = null;
          sizing?.dispose();
          displayResize.current = null;
          retry();
        });
        client.addEventListener("securityfailure", () => {
          retry();
        });
      })
      .catch(() => {
        retry();
      });
    return () => {
      disposed = true;
      sizing?.dispose();
      displayResize.current = null;
      clearTimeout(reconnectTimer);
      input.current?.dispose();
      input.current = null;
      keys?.stop();
      client?.disconnect();
      rfb.current = null;
    };
  }, [attempt, screenVisible, desktop]);
  useEffect(() => {
    if (focused && screenVisible && connection === "connected") {
      const t = setTimeout(() => { if (!document.activeElement?.closest(".chrome")) rfb.current?.focus(); }, 80);
      return () => clearTimeout(t);
    }
  }, [focused, screenVisible, connection]);
  return (
    <div className={`remote-view ${visible ? "" : "concealed"}`}>
      <div className="remote-canvas" ref={box} />
      {sizeError && connection === "connected" && (
        <div className="remote-size-warning connection-banner" role="alert">
          {translate("画面尺寸未能同步，显示比例可能不准确。")}
          <button onClick={() => displayResize.current?.retry()}>{translate("重试调整")}</button>
        </div>
      )}
      {connection !== "connected" && (
        // Once an attempt has failed, retries (automatic or from the button)
        // only spin the icon: the title and button stay put instead of
        // swapping with "connecting" on every attempt.
        <div className="view-overlay">
          <RefreshCw className={connection === "connecting" ? "spin" : ""} />
          <h3>
            {connection === "connecting" && failures.current === 0 ? translate("正在连接画面") : translate("画面连接已断开")}
          </h3>
          {(connection === "disconnected" || failures.current > 0) && (
            <button
              className="primary"
              onClick={() => setAttempt((v) => v + 1)}
            >
              {translate("重新连接画面")}
            </button>
          )}
        </div>
      )}
    </div>
  );
});

export function TerminalView({ session, visible, focused = true, onStatus, onControls, onAccountChanged, onLoginTab, onOpenPage, onContinued }) {
  const tr = useTranslation();
  const { appearance, theme, variant } = useAppearance();
  const box = useRef(),
    instance = useRef(),
    resizeTerminal = useRef(),
    restoreRenderer = useRef(),
    socket = useRef();
  const [connected, setConnected] = useState(false),
    [preparing, setPreparing] = useState(Boolean(session.cli_session_id && !session.closed));
  const revealStartup = useRef();
  const reconnectNow = useRef();
  const hostInput = useRef(false);
  hostInput.current = Boolean(session.host_input);
  const paused = useRef(false);
  paused.current = Boolean(session.paused);
  const replaying = useRef(false);
  useEffect(() => {
    if (instance.current) instance.current.options.disableStdin = Boolean(session.paused || replaying.current);
  }, [session.paused]);
  const visibleRef = useRef(visible);
  visibleRef.current = visible;
  const focusedRef = useRef(focused);
  focusedRef.current = focused;
  const openPageRef = useRef(onOpenPage);
  openPageRef.current = onOpenPage;
  useEffect(() => {
    let disposed = false, emittingPaste = false, inputChain = Promise.resolve();
    const enqueue = (action) => {
      const result = inputChain.then(action);
      inputChain = result;
      const reset = () => { if (inputChain === result) inputChain = Promise.resolve(); };
      result.then(reset, reset);
      return result;
    };
    const activateLogin = async (_event, uri) => {
      if (disposed || !visibleRef.current || !focusedRef.current || !isClaudeLoginLink(uri)) return;
      try {
        const tab = await api(`/terminals/${session.id}/login-link`, { url: uri });
        if (!disposed && visibleRef.current && focusedRef.current) await onLoginTab?.({ ...tab, url: uri });
      } catch (error) { if (!disposed) onStatus(error.message); }
    };
    const terminal = new Terminal({
      disableStdin: paused.current,
      linkHandler: { activate(event, uri) {
        if (isClaudeLoginLink(uri)) return void activateLogin(event, uri);
        // Other explicit HTTP(S) links come from the guest: after the user
        // confirms, they open in the environment's browser, never on the host.
        // (The desktop shell blocks window.open, so this did nothing before.)
        if (window.confirm(translate("打开此终端链接？\n{0}", uri))) void openPageRef.current?.(uri);
      } },
      fontFamily: theme.fonts.code || systemCodeFont,
      fontSize: appearance.codeFontSize,
      lineHeight: 1,
      cursorBlink: true,
      macOptionClickForcesSelection: true,
      minimumContrastRatio: 4.5,
      scrollback: 6000,
      theme: terminalTheme(theme, variant),
      // Block elements and box drawing (Claude Code's logo, borders, quote
      // bars) are drawn to fill the cell, not taken from the font: Consolas
      // has no ▘▛▝▜▎. Line height 1 keeps the cell shape of other terminals,
      // which that art is drawn for; 1.3 stretched it vertically.
      customGlyphs: true,
      // terminal.unicode, for the Unicode 11 widths below.
      allowProposedApi: true,
    });
    const fitter = new FitAddon();
    terminal.loadAddon(fitter);
    // Emoji such as 😀 and ✅ take two cells, as Claude Code and the shell
    // count them; xterm's default (Unicode 6) gives them one, which shifts
    // the cursor for the rest of their line.
    terminal.loadAddon(new Unicode11Addon());
    terminal.unicode.activeVersion = "11";
    terminal.loadAddon(new WebLinksAddon(activateLogin, { urlRegex: claudeLoginLink }));
    terminal.open(box.current);
    // customGlyphs needs the WebGL renderer; the DOM renderer draws those
    // characters from the font. Without WebGL, or after the browser drops
    // the context (it keeps about 16 and drops the oldest), xterm returns to
    // the DOM, whose cells are wider: refit at once so the right edge and the
    // PTY width stay right, and take WebGL back when the tab is shown again.
    let webgl = null;
    const attachWebgl = () => {
      if (webgl || disposed) return;
      try {
        const addon = new WebglAddon();
        addon.onContextLoss(() => {
          addon.dispose();
          if (webgl === addon) webgl = null;
          resizeTerminal.current?.();
        });
        terminal.loadAddon(addon);
        webgl = addon;
      } catch {}
    };
    attachWebgl();
    restoreRenderer.current = attachWebgl;
    instance.current = terminal;
    // The stream is replaced on every reconnect; the terminal and its screen
    // stay. offset is the absolute position of the next byte expected.
    let ws = null, offset = null, historyRemaining = 0, historyFrame = false, exited = false;
    // Live output right after a replay waits in liveQueue until xterm has
    // parsed the replay (terminal-replay.mjs): afterReplay while the replay
    // may have left a control open, liveC1Lead when live bytes ended in a
    // UTF-8 C1 lead.
    let afterReplay = false, liveC1Lead = false, liveQueue = null;
    let failures = 0, opened = 0, attemptStarted = 0, lastReceived = 0, probe = 0;
    let reconnectTimer = null, noticeTimer = null;
    let startupPending = Boolean(session.cli_session_id && !session.closed);
    let startupVisible = !startupPending;
    setPreparing(startupPending);
    const reveal = () => {
      if (disposed || startupVisible) return;
      startupVisible = true;
      clearTimeout(startupTimer);
      setPreparing(false);
      if (visibleRef.current && focusedRef.current) terminal.focus();
    };
    revealStartup.current = reveal;
    // A stalled launch or login prompt must remain accessible. The output is
    // retained in xterm throughout preparation, including on reconnect.
    const startupTimer = startupPending ? setTimeout(reveal, 8000) : null;
    const painted = () => {
      if (disposed || startupPending || startupVisible) return;
      const buffer = terminal.buffer.active;
      const screen = Array.from({ length: terminal.rows }, (_, row) =>
        buffer.getLine(buffer.viewportY + row)?.translateToString(true) || "",
      ).join("").replace(/\s/g, "");
      // Channel registration can precede the TUI's final repaint. Reveal only
      // after the confirmation has left the visible screen.
      if (!screen.includes("WARNING:Loadingdevelopmentchannels")) reveal();
    };
    const startupRender = terminal.onRender(painted);
    // The size last sent on the current stream: a resize goes out only when
    // the rows or columns change (a divider drag fits many times).
    let lastSize = null;
    const resize = () => {
      if (!visibleRef.current) return;
      try {
        fitter.fit();
        if (hostInput.current) {
          lastSize = null;
          return;
        }
        if (ws?.readyState !== WebSocket.OPEN) return;
        const { cols, rows } = terminal;
        if (lastSize?.cols === cols && lastSize.rows === rows) return;
        ws.send(JSON.stringify({ type: "resize", cols, rows }));
        lastSize = { cols, rows };
      } catch {}
    };
    replaying.current = false;
    const clipboardHandler = terminal.parser.registerOscHandler(52, async (data) => {
      if (disposed || replaying.current || !visibleRef.current || !focusedRef.current || !box.current?.contains(document.activeElement)) return true;
      const text = terminalClipboardText(data);
      if (text === undefined) return true;
      try {
        await writeClipboard(text);
        if (!disposed) onStatus("已复制终端选中文本");
      } catch { if (!disposed) onStatus("无法写入本机剪贴板"); }
      return true;
    });
    // drainLive writes the waiting live output. It runs from a write
    // callback, so xterm's parser has caught up: bytes that finish a control
    // the replay left open are parsed under the replay guard, the rest after.
    const drainLive = () => {
      while (!disposed && liveQueue?.length) {
        const bytes = liveQueue.shift();
        if (!afterReplay) { terminal.write(bytes); continue; }
        const continuation = pendingControl(terminal);
        const boundary = continuation ? nextLiveControl(bytes, liveC1Lead) : 0;
        afterReplay = continuation && !boundary;
        liveC1Lead = afterReplay && bytes.at(-1) === 0xc2;
        if (!continuation) { terminal.write(bytes); continue; }
        if (boundary) liveQueue.unshift(bytes.subarray(boundary));
        replaying.current = true;
        terminal.options.disableStdin = true;
        terminal.write(boundary ? bytes.subarray(0, boundary) : bytes, () => {
          if (disposed) return;
          replaying.current = false;
          terminal.options.disableStdin = paused.current;
          drainLive();
        });
        return;
      }
      liveQueue = null;
    };
    const receive = (event) => {
      lastReceived = Date.now();
      probe = 0;
      if (typeof event.data === "string") {
        let state;
        try { state = JSON.parse(event.data); } catch { return; }
        if (state.type === "cli-startup") {
          startupPending = state.pending;
          terminal.refresh(0, terminal.rows - 1);
        }
        if (state.type === "exit") exited = true;
        if (state.type === "history") {
          // Live output still waiting belongs before the new replay.
          for (const bytes of liveQueue || []) terminal.write(bytes);
          liveQueue = null;
          afterReplay = false;
          const plan = terminalHistoryPlan(offset, state);
          // The replay does not continue this screen: start it over.
          if (plan.reset && offset !== null) terminal.reset();
          offset = plan.offset;
          historyRemaining = plan.size ?? 0;
          historyFrame = plan.size === null;
        }
        return;
      }
      const bytes = new Uint8Array(event.data);
      if (offset !== null) offset += bytes.length;
      if (historyFrame || historyRemaining > 0) {
        historyRemaining = historyFrame ? 0 : historyRemaining - bytes.length;
        historyFrame = false;
        replaying.current = true;
        // History includes old device/color queries. Answering them again can
        // overflow the remote PTY input queue and close the new connection.
        // Keep input disabled until xterm has finished parsing the replay;
        // subsequent live output must still receive normal terminal replies.
        terminal.options.disableStdin = true;
        terminal.write(bytes, historyRemaining > 0 ? undefined : () => {
          if (!disposed) {
            replaying.current = false;
            terminal.options.disableStdin = paused.current;
          }
        });
        afterReplay = true;
        liveC1Lead = false;
      } else if (liveQueue) liveQueue.push(bytes);
      else if (afterReplay) {
        liveQueue = [bytes];
        terminal.write(new Uint8Array(0), drainLive);
      } else terminal.write(bytes);
    };
    // A stream that dropped reconnects on its own; a short gap is not shown.
    const dropped = (current) => {
      if (disposed || current !== ws) return;
      ws = null;
      socket.current = null;
      lastSize = null;
      try { current.close(); } catch {}
      reveal();
      clearTimeout(noticeTimer);
      if (exited) { setConnected(false); return; }
      const plan = terminalReconnectPlan(failures, opened ? Date.now() - opened : 0);
      failures = plan.failures;
      if (!plan.delay) { setConnected(false); return; }
      noticeTimer = setTimeout(() => { if (!disposed && !ws?.readyState) setConnected(false); }, terminalNoticeDelayMs);
      reconnectTimer = setTimeout(connect, plan.delay);
    };
    const connect = () => {
      if (disposed || exited) return;
      clearTimeout(reconnectTimer);
      reconnectTimer = null;
      if (ws) return;
      const current = new WebSocket(runtimeSocketURL(terminalStreamPath(session.id, offset)));
      current.binaryType = "arraybuffer";
      ws = current;
      socket.current = current;
      lastSize = null;
      opened = 0;
      attemptStarted = Date.now();
      current.onopen = () => {
        if (disposed || current !== ws) return;
        opened = lastReceived = Date.now();
        probe = 0;
        clearTimeout(noticeTimer);
        setConnected(true);
        resize();
        if (startupVisible && visibleRef.current && focusedRef.current) terminal.focus();
      };
      current.onmessage = (event) => { if (!disposed && current === ws) receive(event); };
      current.onclose = () => dropped(current);
    };
    reconnectNow.current = () => {
      failures = 0;
      if (!ws) connect();
    };
    resizeTerminal.current = resize;
    // Come back at once when the page shows again or the network returns.
    const resume = () => {
      if (!disposed && !ws && !exited && document.visibilityState === "visible") {
        failures = 0;
        connect();
      }
    };
    document.addEventListener("visibilitychange", resume);
    window.addEventListener("online", resume);
    const watchdog = setInterval(() => {
      const current = ws, now = Date.now();
      if (!current) return;
      if (current.readyState === WebSocket.CONNECTING) {
        if (now - attemptStarted >= terminalConnectTimeoutMs) dropped(current);
        return;
      }
      if (current.readyState !== WebSocket.OPEN) return;
      const verdict = terminalLiveness({ now, lastReceived, probe });
      if (verdict === "probe") {
        probe = now;
        try { current.send(terminalPingMessage); } catch {}
      } else if (verdict === "dead") dropped(current);
    }, terminalWatchdogMs);
    connect();
    let inputTimer = null, pendingInput = [];
    const send = (data) => {
      if (hostInput.current || paused.current) return;
      if (disposed || ws?.readyState !== WebSocket.OPEN) throw new Error("终端已断开，请重新连接后重试");
      // A redraw can produce several synchronous device replies. Preserve
      // byte order but send each event-loop batch as one PTY input message.
      pendingInput.push(data);
      if (inputTimer === null) inputTimer = setTimeout(() => {
        inputTimer = null;
        const data = pendingInput.join("");
        pendingInput = [];
        if (!disposed && !paused.current && ws?.readyState === WebSocket.OPEN)
          ws.send(JSON.stringify({ type: "input", data }));
      }, 0);
    };
    terminal.onData((data) => {
      // Replayed history can contain DA/DSR/OSC queries; xterm's answers to
      // them belong to a past screen and would flood the shell's input.
      if (disposed || replaying.current || paused.current) return;
      if (emittingPaste) send(data);
      else void enqueue(() => send(data)).catch(() => {});
    });
    const receiveClipboard = (content) => {
      if (hostInput.current || paused.current) return;
      // Attach rejection immediately, even while another image is in flight.
      const ready = Promise.resolve(content).then(value => ({ value }), error => ({ error }));
      onStatus("正在传递剪贴板内容…");
      void enqueue(async () => {
        const { value, error } = await ready;
        if (error) throw error;
        if (disposed || !visibleRef.current || !focusedRef.current || ws?.readyState !== WebSocket.OPEN) throw new Error("终端已切换或断开，请重新粘贴");
        let text = value.text || "";
        if (value.files || value.fileSelection) {
          const result = await sendFiles(value, "terminal", session.id, { valid: () => !disposed && visibleRef.current && focusedRef.current && ws?.readyState === WebSocket.OPEN });
          text = shellFilePaths(result.paths);
        }
        if (value.png) {
          const result = await sendImage(value, "terminal", session.id, { valid: () => !disposed && visibleRef.current && focusedRef.current && ws?.readyState === WebSocket.OPEN });
          text = shellFilePaths([result.path]);
        }
        if (disposed || !visibleRef.current || !focusedRef.current) throw new Error("终端已切换，请回到原终端重新粘贴");
        // Paused while the content was on its way: nothing reaches Claude.
        if (paused.current) throw new Error("Claude 已暂停，请先继续对话");
        // Honor xterm's bracketed-paste mode without enqueuing behind this job.
        emittingPaste = true;
        try { terminal.paste(text); } finally { emittingPaste = false; }
        onStatus(value.png || value.files || value.fileSelection ? "附件已保存到 Cage lite，路径已插入终端" : "已粘贴");
      }).catch((error) => { if (!disposed) onStatus(error.message); });
    };
    const host = box.current;
    const onPaste = (event) => {
      if (!visibleRef.current || !focusedRef.current) return;
      event.preventDefault(); event.stopImmediatePropagation();
      const files = transferFiles(event.clipboardData);
      if (files.length === 1 && files[0].type.startsWith("image/")) receiveClipboard(imagePayload(files[0]));
      else if (files.length) receiveClipboard({ files });
      else if (event.clipboardData?.types.includes("text/plain")) receiveClipboard({ text: event.clipboardData.getData("text/plain") });
    };
    const onDragOver = (event) => {
      if (!visibleRef.current || !hasFiles(event.dataTransfer)) return;
      event.preventDefault(); event.dataTransfer.dropEffect = "copy";
    };
    const onDrop = (event) => {
      if (!visibleRef.current || !hasFiles(event.dataTransfer)) return;
      event.preventDefault(); event.stopPropagation();
      receiveClipboard({ files: transferFiles(event.dataTransfer), kind: "drop" });
      terminal.focus();
    };
    host.addEventListener("paste", onPaste, true);
    host.addEventListener("dragover", onDragOver);
    host.addEventListener("drop", onDrop);
    const copySelection = () => {
      const text = terminal.getSelection();
      if (!text) {
        // Claude owns its TUI selection while mouse reporting is enabled. CSI-u
        // preserves Ctrl+Shift+C, which cannot be represented as plain Ctrl+C.
        if (terminal.modes.mouseTrackingMode !== "none")
          void enqueue(() => send("\x1b[99;6u")).catch(() => {});
        onStatus(terminal.modes.mouseTrackingMode === "none"
          ? translate("请先拖选要复制的终端文字")
          : translate("当前程序接管了鼠标。请按住 {0} 拖选文字，再复制。", isMac ? "Option" : "Shift"));
        return;
      }
      void writeClipboard(text)
        .then(() => onStatus("已复制终端选中文本"))
        .catch(() => onStatus("无法写入本机剪贴板"));
    };
    const onCopy = (event) => {
      if (!visibleRef.current || !focusedRef.current) return;
      event.preventDefault(); event.stopImmediatePropagation();
      const text = terminal.getSelection();
      if (text) event.clipboardData?.setData("text/plain", text);
      copySelection();
    };
    host.addEventListener("copy", onCopy, true);
    onControls?.({
      edit(action) {
        if (!box.current?.contains(document.activeElement)) return false;
        if (action === "copy") {
          copySelection();
          return true;
        }
        if (action === "paste") {
          receiveClipboard(readClipboardContent());
          return true;
        }
        if (action === "selectAll") {
          terminal.selectAll();
          return true;
        }
        return false;
      },
    });
    terminal.attachCustomKeyEventHandler((event) => {
      if (event.key === "Enter" && event.shiftKey && !event.metaKey && !event.ctrlKey && !event.altKey &&
          !event.isComposing && event.keyCode !== 229) {
        event.preventDefault();
        if (event.type === "keydown") {
          // Bracketed insertion adds a line inside shell/CLI editors. Programs
          // without paste mode receive the distinct CSI-u Shift+Enter key.
          void enqueue(() => send(terminal.modes.bracketedPasteMode
            ? "\x1b[200~\n\x1b[201~" : "\x1b[13;2u")).catch(() => {});
        }
        return false;
      }
      if (event.type !== "keydown") return true;
      const claudeImagePaste = ((session.terminalKind || session.kind) === "claude" || session.cli_session_id) &&
        event.ctrlKey && !event.metaKey && !event.altKey && !event.shiftKey && event.key.toLowerCase() === "v";
      if (claudeImagePaste && nativeAvailable()) {
        event.preventDefault();
        receiveClipboard(readClipboardContent());
        return false;
      }
      if (!terminalModifier(event)) return true;
      const key = event.key.toLowerCase();
      if (key === "c") {
        event.preventDefault();
        copySelection();
        return false;
      }
      if (key === "v") {
        if (!nativeAvailable()) return true;
        event.preventDefault();
        receiveClipboard(readClipboardContent());
        return false;
      }
      if (key === "a") {
        event.preventDefault();
        terminal.selectAll();
        return false;
      }
      if (["+", "=", "-"].includes(key)) {
        event.preventDefault();
        terminal.options.fontSize = Math.max(
          10,
          Math.min(26, terminal.options.fontSize + (key === "-" ? -1 : 1)),
        );
        resize();
        return false;
      }
      return !terminalModifier(event);
    });
    const observer = new ResizeObserver(resize);
    observer.observe(box.current);
    resize();
    return () => {
      disposed = true;
      clearTimeout(inputTimer);
      pendingInput = [];
      clearTimeout(startupTimer);
      revealStartup.current = null;
      startupRender.dispose();
      clipboardHandler.dispose();
      host.removeEventListener("paste", onPaste, true);
      host.removeEventListener("copy", onCopy, true);
      host.removeEventListener("dragover", onDragOver);
      host.removeEventListener("drop", onDrop);
      onControls?.(null);
      observer.disconnect();
      clearTimeout(reconnectTimer);
      clearTimeout(noticeTimer);
      clearInterval(watchdog);
      document.removeEventListener("visibilitychange", resume);
      window.removeEventListener("online", resume);
      reconnectNow.current = null;
      resizeTerminal.current = null;
      restoreRenderer.current = null;
      const current = ws;
      ws = null;
      socket.current = null;
      current?.close();
      terminal.dispose();
      instance.current = null;
    };
  }, [session.id, session.cli_session_id]);
  useEffect(() => {
    if (visible) {
      restoreRenderer.current?.();
      resizeTerminal.current?.();
      if (focused && !preparing) instance.current?.focus();
    }
  }, [visible, focused, preparing, session.host_input]);
  useEffect(() => {
    if (!instance.current) return;
    instance.current.options.theme = terminalTheme(theme, variant);
    instance.current.options.fontFamily = theme.fonts.code || systemCodeFont;
    instance.current.options.fontSize = appearance.codeFontSize;
    resizeTerminal.current?.();
  }, [theme, variant, appearance.codeFontSize]);
  return (
    <div className={`terminal-view ${visible ? "" : "concealed"}`}>
      {session.workspace_notice && <p className="connection-banner" role="status">{session.workspace_notice}</p>}
      {session.paused && <PausedSession id={session.cli_session_id} request={terminalAccountRequest} onContinued={onContinued} disabled={!connected} />}
      {session.host_input && <p className="connection-banner" role="status">{tr("本机终端输入中")}</p>}
      {visible && session.cli_session_id && <SessionAccount id={session.cli_session_id} request={terminalAccountRequest} paused={session.paused} compact
        onChanged={onAccountChanged} />}
      <div className={`terminal-host ${preparing ? "terminal-preparing" : ""}`} ref={box} aria-hidden={preparing || undefined} />
      {preparing && (
        <div className="terminal-startup" role="status">
          <span>{tr("正在准备 Claude 会话…")}</span>
          <button onClick={() => revealStartup.current?.()}>{tr("显示启动过程")}</button>
        </div>
      )}
      {!connected && (
        <div className="terminal-note">
          {session.closed
            ? session.login_notice || tr("终端会话已结束。可点击项目右侧的终端图标新建终端。")
            : tr("正在连接终端…")}
          {!session.closed && (
            <button onClick={() => reconnectNow.current?.()}>
              <RefreshCw size={13} />
              {tr("重新连接")}
            </button>
          )}
        </div>
      )}
    </div>
  );
}

export { Modal } from "./modal";
