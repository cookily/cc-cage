import React, { useEffect, useRef, useState } from "react";
import { ChevronLeft, CircleHelp, Settings, X } from "lucide-react";
import { api } from "./api";
import { CageLogo } from "./cage-logo.jsx";
import { useTranslation } from "./interface-language.mjs";
import { localizeBackendMessage } from "./backend-message.mjs";
import { RELAY_SOURCE, applyWorkingChain, chainCandidates, chooseFerryManual, measureNearExits, orderedExits, routeIs } from "./ferry-chain.mjs";
import { loadNodes, measureNodes, noWorkingNode } from "./node-delays.mjs";
import { ferryOwnLink } from "./ferry-link.mjs";
import { regionLabel } from "./proxy-region.mjs";
import { FERRY_SERVER } from "./ferry-preset.mjs";
import { deviceState, sortDevices } from "./ferry-devices.mjs";
import { StatusIcon } from "./status-icon";
import { Modal } from "./modal";
import "./ferry-setup.css";

// The Ferry mark, as the Ferry console draws it: a hull on the water and a sail.
export function FerryMark({ size = 64, className = "" }) {
  return (
    <svg className={`ferry-mark ${className}`} width={size} height={size} viewBox="0 0 48 48" aria-hidden="true">
      <path d="M24 7v23" fill="none" stroke="#2f8cf6" strokeWidth="5" strokeLinecap="round" />
      <path d="M28.5 10.5 38 27.5H28.5z" fill="#1fd27a" stroke="#1fd27a" strokeWidth="3" strokeLinejoin="round" />
      <path d="M8 33.5h32l-4.5 7.5h-23z" fill="#2f8cf6" stroke="#2f8cf6" strokeWidth="3" strokeLinejoin="round" />
    </svg>
  );
}

// The first screen of a new profile: set up by hand, or from the
// organisation's Ferry panel (its exits, behind the employee's own relay).
export function SetupChooser({ onCage, onFerry }) {
  const tr = useTranslation();
  return (
    <section className="setup-chooser" aria-label={tr("首次设置")}>
      <button type="button" className="setup-choice" onClick={onCage}>
        <CageLogo className="setup-choice-logo" />
        <span>{tr("从 Cage 配置")}</span>
      </button>
      <button type="button" className="setup-choice" onClick={onFerry}>
        <FerryMark size={64} />
        <span>{tr("从 Ferry 配置")}</span>
      </button>
    </section>
  );
}

// The back button of every first-run card, in its top left corner.
export function SetupBack({ onClick, disabled }) {
  const tr = useTranslation();
  return (
    <button type="button" className="setup-back" disabled={disabled} onClick={onClick}>
      <ChevronLeft size={16} />{tr("返回")}
    </button>
  );
}

// What each page of the Ferry first run is for, behind its 「?」 (the user
// asked for it, 2026-11-30): the page itself only names things.
export const FERRY_HELP = {
  relay: ["前置订阅", [
    "前置订阅是你自己的代理订阅（例如机场订阅）。在国内直接连不上 Ferry，Cage 先经它连到外网，再经它连接 Ferry。",
    "点「下一步」会下载这个订阅、连接其中的节点并逐个测速；不通的话会在这里写明原因。",
    "这一步不会创建账户，也不会联系 Ferry。",
  ]],
  login: ["登录 Ferry", [
    "用 Ferry 管理员给你的用户名和密码登录。登录经刚才连好的前置进行，成功后导入 Ferry 的出口。",
    "登录成功后，用这个密码创建这台电脑上的 Cage 账户；之后两边的密码各改各的，互不影响。",
    "勾选「记住我」，以后在这台电脑上打开 Cage 不用再输入密码。",
  ]],
  welcome: ["保存恢复密钥", [
    "恢复密钥是忘记 Cage 密码时唯一的找回方式，只在这里完整显示一次。",
    "请复制或下载后保存到安全的地方，例如密码管理器。",
    "Cage 密码和恢复密钥都丢失后，这台电脑上加密保存的资料（Claude 登录状态、网站密码）无法找回。",
  ]],
  run: ["组成代理链", [
    "Cage 把前置和 Ferry 出口连成一条代理链：先到前置，再到出口。网站看到的是 Ferry 出口的 IP 和地区。",
    "会逐个尝试「前置 → 出口」的组合，实际测到出口才算通过。优先用和出口同一地区的前置；没有的话用最近地区的前置，并比较整条链路的延迟。",
  ]],
  summary: ["代理链已就绪", [
    "代理已经配置好：前置负责连出去，出口决定网站看到的 IP 和地区。",
    "之后可以在「设置 → 网络与代理」查看或更换。点「继续」进入环境安装。",
  ]],
  devices: ["已登录的电脑", [
    "这个 Ferry 账号同时登录的电脑数有上限，现在已经登满，这台电脑不在其中。",
    "注销其中一台后，这台电脑会自动登录。被注销的电脑立即断开 Ferry 出口，改用它的前置节点；之后可以在那台电脑上重新登录。",
    "列表里的名称是各台电脑的计算机名。",
  ]],
};

// FerryDevices is the dialog of a sign-in refused because every computer the
// account may use is signed in (409 device_limit): those computers, each
// with 注销. Signing one out signs this computer in (onRevoke does both).
export function FerryDevices({ limit, devices, thisName, onRevoke, onClose }) {
  const tr = useTranslation();
  const [working, setWorking] = useState("");
  const [error, setError] = useState("");
  const revoke = async (id) => {
    if (working) return;
    setWorking(id);
    setError("");
    try {
      await onRevoke(id);
    } catch (e) {
      setError(e.message);
      setWorking("");
    }
  };
  return (
    <Modal
      title={tr("已登录的电脑")}
      icon={<StatusIcon state="warn" size={20} />}
      onClose={() => { if (!working) onClose(); }}
      footer={<button type="button" className="ferry-confirm-cancel" autoFocus disabled={Boolean(working)} onClick={onClose}>{tr("取消")}</button>}
    >
      <div className="ferry-devices">
        <p className="ferry-devices-state">
          <span>{tr("已达上限 · {0} 台", limit)}</span>
          {thisName && <span className="ferry-muted">{tr("本机")} · {thisName}</span>}
          <FerryHelp topic="devices" className="ferry-devices-help" />
        </p>
        <ul className="ferry-device-list" aria-label={tr("已登录的电脑")}>
          {sortDevices(devices).map((device) => {
            const [state, ...values] = deviceState(device);
            return (
              <li key={device.id} data-online={device.online || undefined}>
                <StatusIcon state={device.online ? "done" : "idle"} size={16} />
                <span className="ferry-device-text">
                  <span className="ferry-device-name">{device.name || tr("未命名电脑")}</span>
                  <span className="ferry-muted">{tr(state, ...values)}</span>
                </span>
                <button type="button" className="ferry-device-revoke" disabled={Boolean(working)} aria-busy={working === device.id || undefined} onClick={() => revoke(device.id)}>
                  {working === device.id && <StatusIcon state="busy" size={14} className="ferry-button-spin" />}
                  {tr(working === device.id ? "正在注销…" : "注销")}
                </button>
              </li>
            );
          })}
        </ul>
        {error && <p className="account-error" role="alert">{localizeBackendMessage(error, tr)}</p>}
      </div>
    </Modal>
  );
}

// FerryHelp is a page's 「?」 and the dialog it opens.
export function FerryHelp({ topic, className = "" }) {
  const tr = useTranslation();
  const [open, setOpen] = useState(false);
  const [title, lines] = FERRY_HELP[topic] || [];
  if (!title) return null;
  return <>
    <button type="button" className={`ferry-help ${className}`} aria-label={tr("帮助")} title={tr("帮助")} onClick={() => setOpen(true)}>
      <CircleHelp size={17} />
    </button>
    {open && (
      <Modal title={title} onClose={() => setOpen(false)} footer={<button type="button" className="primary" autoFocus onClick={() => setOpen(false)}>{tr("知道了")}</button>}>
        <div className="ferry-help-text">{lines.map((line) => <p key={line}>{tr(line)}</p>)}</div>
      </Modal>
    )}
  </>;
}

// FerryCard is every page of the Ferry first run, the welcome with the
// recovery key included: one size, and the same rows in the same places (the
// heading, the page's fields, its progress or failure, its buttons), so
// nothing moves when a step starts, ends or fails. With onSubmit the fields
// and the buttons are one form. The top right holds the page's 「?」, then the
// Ferry address gear when it can still change.
export function FerryCard({ label, back, help, tools, head, body, status, actions, onSubmit, children }) {
  const rows = <>
    <div className="ferry-card-body">{body}</div>
    <div className="ferry-card-status">{status}</div>
    <div className="ferry-card-actions">{actions}</div>
  </>;
  return (
    <section className="account-entry ferry-card" aria-label={label}>
      <div className="ferry-card-top">
        {back}
        <span className="ferry-card-tools">{help && <FerryHelp topic={help} />}{tools}</span>
      </div>
      <div className="ferry-card-head">{head}</div>
      {onSubmit ? <form className="ferry-card-form" onSubmit={(event) => { event.preventDefault(); onSubmit(); }}>{rows}</form> : rows}
      {children}
    </section>
  );
}

const STEPS = [
  ["relay", "导入前置订阅"],
  ["connect", "连接前置"],
  ["ferry", "登录 Ferry"],
  ["exit", "导入出口"],
  ["account", "创建账户"],
  ["chain", "组成代理链"],
];
// What a step's button says while it runs (literal, for the translations).
const RUNNING = {
  relay: "正在导入前置订阅…",
  connect: "正在连接前置…",
  ferry: "正在登录 Ferry…",
  exit: "正在导入出口…",
  account: "正在创建账户…",
  chain: "正在组成代理链…",
};
// The steps each page runs: the relay page checks the link for real, the
// sign-in page signs in to Ferry and only then makes the account.
const RELAY_STEPS = ["relay", "connect"];
const LOGIN_STEPS = ["relay", "connect", "ferry", "exit", "account"];
const STATE_ICON = { running: "busy", done: "done", failed: "fail" };
export { RELAY_SOURCE } from "./ferry-chain.mjs";
const FERRY_SOURCE = "Ferry";
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const httpsAddress = (value) => {
  try { const u = new URL(value.trim()); return u.protocol === "https:" && Boolean(u.hostname); } catch { return false; }
};
const newSource = (before, after) => after.sources.find((s) => !before.sources.some((b) => b.id === s.id)) || null;
// Ferry's own subscription refused as the relay (ferry-link.mjs).
const RELAY_IS_FERRY = "前置订阅不能用 Ferry 的订阅链接";

// Ferry first run (2026-11-30), in pages, each doing its part for real before
// the next:
//   1. 前置订阅: 下一步 downloads the employee's own subscription, applies a
//      node and measures them all; a link that does not work stops here.
//   2. Ferry user name and password: 登录 signs in to Ferry through the relay
//      and imports its exits, and only then makes the Cage account, with the
//      password Ferry has just accepted (Cage's and Ferry's are separate
//      afterwards). Before the account exists the backend lets only this
//      window do this much (firstRunRoute).
//   3. The welcome, with the account's recovery key (account.jsx), shown
//      while the steps wait (waitRecovery).
//   4. The proxy chain, then what it is.
// Finished steps are kept, so a retry continues where it stopped. The Ferry
// address is preset; the gear shows it.
//
// With an account already there (inline, the 「从 Ferry 导入」 card of the proxy
// settings), the same pages run without the account. Either way what was
// filled in before is kept (user, 2026-11-30): the relay subscription imported
// before is used again unless replaced (only its host is shown: the link is a
// credential), and the Ferry address and user name last typed come from
// ferry.json (last_server, last_user). The password never is.
// The Ferry source is updated in place.
export function FerrySetup({ account, act, rememberLogin, waitRecovery, onBack, onManual, onDone, inline = false, known = {}, relaySource = null }) {
  const tr = useTranslation();
  const [page, setPage] = useState(relaySource ? "login" : "relay");
  const typedServer = known.last_server || known.server || FERRY_SERVER;
  const [form, setForm] = useState({ server: typedServer, username: known.last_user || known.user || (inline ? account?.username || "" : ""), password: "", relay: "" });
  const [showServer, setShowServer] = useState(!httpsAddress(typedServer));
  // The first run reads what it kept itself (the card passes it in): the
  // backend answers these before the account exists (firstRunRoute).
  const [loaded, setLoaded] = useState(null);
  // A first run starts afresh: a 手动配置 chosen in an earlier one (kept in
  // localStorage, across profiles) does not hold for this one.
  useEffect(() => { if (!inline) chooseFerryManual(false); }, [inline]);
  const keptRelay = relaySource || loaded?.relay || null;
  useEffect(() => {
    if (inline) return undefined;
    let live = true;
    Promise.all([api("/ferry").catch(() => ({})), api("/proxy").catch(() => ({}))]).then(([ferry, proxy]) => {
      if (!live) return;
      const relay = (proxy?.sources || []).find((source) => source.name === RELAY_SOURCE && source.remote && source.nodes?.length) || null;
      setLoaded({ relay, deviceName: ferry?.device_name || "" });
      setForm((current) => ({
        ...current,
        server: current.server === FERRY_SERVER && ferry?.last_server ? ferry.last_server : current.server,
        username: current.username || ferry?.last_user || "",
      }));
      if (relay) setPage((current) => (current === "relay" ? "login" : current));
    });
    return () => { live = false; };
  }, [inline]);
  const [remember, setRemember] = useState(true);
  const [states, setStates] = useState({});
  const [running, setRunning] = useState("");
  const [error, setError] = useState("");
  const [loginFailed, setLoginFailed] = useState(false);
  const [summary, setSummary] = useState(null);
  // A sign-in refused because every computer the account may use is signed
  // in: { limit, devices } for the dialog that signs one out.
  const [devices, setDevices] = useState(null);
  const thisName = inline ? known.device_name : loaded?.deviceName;
  const run = useRef({ done: new Set() });
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    return () => { alive.current = false; };
  }, []);
  const accountMade = run.current.done.has("account");
  const field = (key) => ({ value: form[key], onChange: (event) => setForm({ ...form, [key]: event.target.value }) });
  const serverValid = httpsAddress(form.server);
  // Inline, an empty field keeps the relay subscription imported before.
  const relayIsFerry = Boolean(form.relay.trim()) && ferryOwnLink(form.relay, form.server);
  const relayValid = httpsAddress(form.relay) && !relayIsFerry || Boolean(keptRelay) && !form.relay.trim();
  const stepList = inline ? STEPS.filter(([key]) => key !== "account") : STEPS;
  const loginValid = form.username.trim() && [...form.username.trim()].length <= 40 && [...form.password].length >= 8;
  const firstRunAccount = !inline && !account?.exists;

  const mark = (key, state) => setStates((current) => ({ ...current, [key]: state }));
  const waitJob = async (job) => {
    if (!job?.id) throw new Error(tr("操作未返回任务编号，请核对状态后重试。"));
    for (;;) {
      await sleep(500);
      const current = (await api("/status")).job;
      if (current?.id !== job.id) throw new Error(tr("操作已被其他任务替代，请查看当前状态"));
      if (!current.running) {
        if (current.error) throw Object.assign(new Error(current.error), { jobEnded: true });
        return current;
      }
    }
  };
  const proxyJob = async (action, input) => waitJob(await api(`/proxy/${action}`, input));

  const steps = {
    relay: async (ctx) => {
      const url = form.relay.trim();
      // The relay imported before — by this run, or before the inline card —
      // gets the new link in place instead of a second copy.
      const kept = ctx.relaySource || keptRelay;
      if (kept) {
        if (url) {
          await proxyJob("edit", { id: kept.id, name: kept.name, url, interval_hours: kept.interval_hours || 24 });
          await proxyJob("refresh", { id: kept.id, host_download: true });
        }
        ctx.relaySource = (await api("/proxy")).sources.find((s) => s.id === kept.id) || null;
      } else {
        const before = await api("/proxy");
        await proxyJob("import", { name: RELAY_SOURCE, url, interval_hours: 24, host_download: true });
        ctx.relaySource = newSource(before, await api("/proxy"));
      }
      ctx.relayUrl = url;
      if (!ctx.relaySource?.nodes.length) throw new Error(tr("前置订阅没有可用节点"));
    },
    connect: async (ctx) => {
      const ids = ctx.relaySource.nodes.filter((n) => !n.blocked_reason).map((n) => n.id).slice(0, 300);
      if (!ids.length) throw new Error(tr("前置订阅没有可用节点"));
      // The core runs once a route is applied: apply one node, then measure them.
      const works = await loadNodes(api, proxyJob, ids[0]);
      const measured = await measureNodes(api, ids, { alive: () => alive.current });
      // Left while the nodes were tested: nothing more is applied.
      if (!alive.current) throw new DOMException("The page was left", "AbortError");
      ctx.relayResults = measured.results;
      if (!measured.best) throw new Error(noWorkingNode(measured.results.length, ids.length));
      if (measured.best !== ids[0] || !works) await proxyJob("select", { node_id: measured.best });
    },
    ferry: async (ctx) => {
      // The Ferry sign-in only: an account made before keeps its own password.
      const before = await api("/proxy");
      let answer;
      try {
        answer = await api("/ferry/login", { server: form.server.trim(), username: form.username.trim(), password: form.password });
      } catch (e) {
        setLoginFailed(e.status === 422);
        if (e.deviceLimit) setDevices(e.deviceLimit);
        if (e.message?.trim() === RELAY_IS_FERRY) {
          // The relay link must change: its page, and its steps run again.
          ctx.relayRejected = true;
          for (const key of ["relay", "connect", "chain"]) ctx.done.delete(key);
          ctx.relayUrl = "";
        }
        throw e;
      }
      setLoginFailed(false);
      ctx.exits = answer.exits || [];
      ctx.ferryJob = answer.job;
      ctx.ferryBefore = before;
    },
    exit: async (ctx) => {
      try {
        await waitJob(ctx.ferryJob);
      } catch (e) {
        // The failed job cannot be waited for again: retry signs in anew.
        ctx.done.delete("ferry");
        throw e;
      }
      // A new source, or the one imported before and now updated in place.
      const after = await api("/proxy");
      ctx.ferrySource = newSource(ctx.ferryBefore, after) || after.sources.find((s) => s.name === FERRY_SOURCE && s.remote) || null;
      if (!ctx.ferrySource?.nodes.length) throw new Error(tr("Ferry 账号没有可用出口"));
    },
    account: async () => {
      if (account?.exists) return;
      // The password Ferry has just accepted.
      const created = await act("create", { username: form.username.trim(), password: form.password, confirm_password: form.password });
      await rememberLogin(remember, form.password);
      // The recovery key is shown once, now (the welcome); the steps go on once it is saved.
      if (created?.recovery_key) await waitRecovery?.();
    },
    chain: async (ctx) => {
      // Each relay → exit pair is applied and tried through to the exit
      // (ferry-chain.mjs): a relay in the exit's region is kept at once, else
      // the nearest regions' fastest whole chain.
      const exits = orderedExits(ctx.ferrySource.nodes, ctx.exits);
      if (!exits.length) throw new Error(tr("Ferry 账号没有可用出口"));
      ctx.relayResults = await measureNearExits(api, { exits, candidates: ctx.relaySource.nodes, results: ctx.relayResults });
      const pairs = chainCandidates({ exits, candidates: ctx.relaySource.nodes, results: ctx.relayResults });
      if (!pairs.length) throw new Error(tr("前置订阅没有可用节点"));
      const chosen = await applyWorkingChain({
        pairs,
        apply: ({ relay, exit }) => proxyJob("route", { node_ids: [relay.node.id, exit.id] }),
        probe: ({ exit }) => api("/proxy/delay", { node_id: exit.id }),
        inEffect: async (pair) => routeIs(await api("/proxy"), pair),
      });
      if (!chosen) {
        // Keep the network working through the best relay alone. Its own
        // failure would hide why: no pair reached a Ferry exit.
        await proxyJob("select", { node_id: pairs[0].relay.node.id }).catch(() => {});
        throw new Error(tr("前置节点都连不上 Ferry 出口（试了 {0} 个组合）", pairs.length));
      }
      const { relay, exit, region } = chosen;
      chooseFerryManual(false);
      setSummary({ relay: relay.node.name, delay: relay.delay, sameRegion: relay.sameRegion, relayRegion: relay.region, exit: exit.name, region });
    },
  };

  // runSteps runs the given steps not done yet, in order; false when one failed
  // (its message is shown on the page).
  const runSteps = async (keys) => {
    if (running) return false;
    const ctx = run.current;
    ctx.relayRejected = false;
    setError("");
    try {
      for (const [key] of stepList) {
        if (!keys.includes(key) || ctx.done.has(key)) continue;
        setRunning(key);
        mark(key, "running");
        try { await steps[key](ctx); }
        catch (e) { mark(key, "failed"); throw e; }
        ctx.done.add(key);
        mark(key, "done");
      }
      return true;
    } catch (e) {
      setError(e.message);
      return false;
    } finally {
      setRunning("");
    }
  };
  const allSteps = stepList.map(([key]) => key);
  const toChain = async () => {
    setPage("run");
    await runSteps(allSteps);
  };
  const submitRelay = async () => {
    if (running || !relayValid || !serverValid) return;
    const ctx = run.current;
    // A changed link imports it again, then measures and chains anew.
    if (ctx.done.has("relay") && form.relay.trim() && form.relay.trim() !== ctx.relayUrl) {
      for (const key of ["relay", "connect", "chain"]) { ctx.done.delete(key); mark(key, undefined); }
    }
    if (!(await runSteps(RELAY_STEPS))) return;
    // Signed in already (a 修改 after the chain failed): on to the chain.
    if (ctx.done.has("ferry")) await toChain();
    else setPage("login");
  };
  const submitLogin = async () => {
    if (running || !loginValid || !serverValid) return;
    if (!(await runSteps(LOGIN_STEPS))) {
      if (run.current.relayRejected) setPage("relay");
      return;
    }
    await toChain();
  };

  // Signs a computer out from the dialog with this sign-in's user name and
  // password, then signs in again: on through the steps.
  const revokeDevice = async (id) => {
    await api("/ferry/devices/revoke", { server: form.server.trim(), username: form.username.trim(), password: form.password, device_id: id });
    setDevices(null);
    await submitLogin();
  };

  const busy = Boolean(running);
  // The first run's pages are cards of one size; inline, they fill the card
  // of the proxy settings.
  const frame = ({ label, title, head, help, back, gear, body, status, actions, onSubmit, children }) => inline ? (
    <section className="ferry-import ferry-setup" aria-label={tr(label)}>
      <div className="ferry-import-heading">
        <h4>{tr(title)}</h4>
        <div className="ferry-import-tools">
          {help && <FerryHelp topic={help} className="icon-button" />}
          {gear}
          {back && <button type="button" className="icon-button" aria-label={tr(back.close ? "关闭" : "返回")} title={tr(back.close ? "关闭" : "返回")} disabled={busy} onClick={back.onClick}>{back.close ? <X size={16} /> : <ChevronLeft size={16} />}</button>}
        </div>
      </div>
      <form className="ferry-inline-form" onSubmit={(event) => { event.preventDefault(); onSubmit?.(); }}>
        {body}{status}{actions}
      </form>
      {children}
    </section>
  ) : (
    <FerryCard
      label={tr(label)}
      back={back && <SetupBack onClick={back.onClick} disabled={busy} />}
      help={help}
      tools={gear}
      head={head || <><FerryMark size={56} className="ferry-card-mark" /><h1>{tr(title)}</h1></>}
      body={body}
      status={status}
      actions={actions}
      onSubmit={onSubmit}
    >{children}</FerryCard>
  );
  const stepLine = (key) => {
    const label = STEPS.find(([k]) => k === key)?.[1];
    const state = states[key];
    return (
      <li key={key} data-state={state || "waiting"}>
        <StatusIcon state={STATE_ICON[state] || "idle"} size={16} />
        <span>{tr(label)}</span>
        {key === "relay" && state === "done" && run.current.relaySource && <span className="ferry-muted"> · {tr("{0} 个节点", run.current.relaySource.nodes.length)}</span>}
      </li>
    );
  };
  // A page's progress is its button alone (「正在登录 Ferry…」, 「正在导入出口…」):
  // no list of steps above it (user, 2026-11-30: 「收到这个按钮里，不然页面
  // 太杂了」). After a failure, the failed step and why.
  const progress = (keys) => {
    if (!error || busy) return null;
    const failed = keys.find((key) => states[key] === "failed");
    return (
      <>
        {failed && <ul className="ferry-progress">{stepLine(failed)}</ul>}
        <p className="account-error ferry-error" role="alert">{localizeBackendMessage(error, tr)}</p>
      </>
    );
  };
  const submit = (idle) => (
    <button className="primary account-submit" disabled={busy || !serverValid} aria-busy={busy || undefined}>
      {busy && <StatusIcon state="busy" size={16} className="ferry-button-spin" />}
      {tr(busy ? RUNNING[running] : idle)}
    </button>
  );

  if (summary) {
    return frame({
      label: inline ? "从 Ferry 导入" : "从 Ferry 配置",
      title: "代理链已就绪",
      help: "summary",
      body: (
        <dl className="ferry-summary">
          <dt>{tr("前置")}</dt>
          <dd>{summary.relay}<span className="ferry-muted"> · {tr("{0} ms", summary.delay)}</span>{!summary.sameRegion && <span className="ferry-tag">{summary.relayRegion ? tr("无同地区前置 · 就近：{0}", regionLabel(summary.relayRegion)) : tr("无同地区前置")}</span>}</dd>
          <dt>{tr("出口")}</dt>
          <dd>{summary.exit}{summary.region && <span className="ferry-muted"> · {regionLabel(summary.region)}</span>}</dd>
        </dl>
      ),
      actions: <button type="button" className="primary account-submit" onClick={() => onDone()}>{tr(inline ? "完成" : "继续")}</button>,
    });
  }

  // The address can change until Ferry has answered.
  const serverEditable = !busy && !run.current.done.has("ferry");
  if (showServer && serverEditable) return frame({
    label: "Ferry 地址",
    title: "Ferry 地址",
    back: serverValid ? { onClick: () => setShowServer(false) } : inline ? { close: true, onClick: onBack } : null,
    onSubmit: () => { if (serverValid) setShowServer(false); },
    body: (
      <label className="account-field">{tr("Ferry 地址")}
        <input autoFocus type="url" inputMode="url" autoComplete="url" spellCheck={false} placeholder="https://" aria-invalid={!serverValid} {...field("server")} />
      </label>
    ),
    actions: <>
      <button className="primary account-submit" disabled={!serverValid}>{tr("完成")}</button>
      {form.server !== FERRY_SERVER && <button type="button" className="text-button ferry-link" onClick={() => setForm({ ...form, server: FERRY_SERVER })}>{tr("恢复默认地址")}</button>}
    </>,
  });

  // Back: the relay page leaves (the first screen, or closes the card); the
  // sign-in page returns to the relay page unless the relay is kept from
  // before. Once the first run made the account there is no first screen to
  // return to: the relay page (修改 after the chain failed) goes back to the
  // steps.
  const relayKept = Boolean(keptRelay);
  let back = null;
  if (page === "relay") back = accountMade ? { onClick: () => { setError(""); setPage("run"); } } : relayKept ? { onClick: () => setPage("login") } : onBack && { close: inline, onClick: onBack };
  else if (page === "login") back = relayKept ? { close: true, onClick: onBack } : { onClick: () => { setError(""); setPage("relay"); } };
  else if (inline && !busy) back = { close: true, onClick: onBack };
  if (!inline && accountMade && page !== "relay") back = null;
  const gear = serverEditable && (
    <button type="button" className={inline ? "icon-button" : "setup-gear"} aria-label={tr("Ferry 地址")} title={tr("Ferry 地址")} onClick={() => setShowServer(true)}>
      <Settings size={inline ? 16 : 17} />
    </button>
  );
  const relayHost = () => { try { return new URL(form.relay.trim()).hostname; } catch { return ""; } };
  const label = inline ? "从 Ferry 导入" : "从 Ferry 配置";

  if (page === "relay") return frame({
    label, title: label, back, gear, help: "relay",
    onSubmit: submitRelay,
    body: <>
      <label className="account-field">{tr("前置订阅")}
        <input autoFocus type="url" inputMode="url" spellCheck={false} readOnly={busy} aria-invalid={relayIsFerry || Boolean(error && !busy)} placeholder={keptRelay?.host || "https://"} {...field("relay")} />
      </label>
      {relayIsFerry && <p className="account-error" role="alert">{tr(RELAY_IS_FERRY)}</p>}
    </>,
    status: progress(RELAY_STEPS),
    actions: submit("下一步"),
  });

  if (page === "login") {
    const relayReady = run.current.done.has("connect") && run.current.relaySource;
    return frame({
      label, title: label, back, gear, help: "login",
      onSubmit: submitLogin,
      body: <>
        {relayReady ? (
          <p className="ferry-relay-line">
            <StatusIcon state="done" size={16} />
            <span>{tr("已连接前置")}</span>
            <span className="ferry-muted">· {relayHost() || run.current.relaySource.host} · {tr("{0} 个节点", run.current.relaySource.nodes.length)}</span>
          </p>
        ) : relayKept && (
          <p className="ferry-relay-line">
            <StatusIcon state="done" size={16} />
            <span>{tr("已导入前置订阅")}</span>
            <span className="ferry-muted">· {keptRelay.host || keptRelay.name} · {tr("{0} 个节点", keptRelay.nodes?.length || 0)}</span>
            <button type="button" className="text-button" disabled={busy} onClick={() => setPage("relay")}>{tr("更换")}</button>
          </p>
        )}
        <label className="account-field">{tr("用户名")}
          <input autoFocus={!form.username} autoComplete="username" maxLength={40} required readOnly={busy} {...field("username")} />
        </label>
        <label className="account-field">{tr("密码")}
          <input type="password" autoFocus={Boolean(form.username)} autoComplete="current-password" required readOnly={busy} aria-invalid={loginFailed && !busy} {...field("password")} />
        </label>
        {firstRunAccount && <p className="field-help ferry-password-note">{tr("Ferry 密码也将作为这台电脑上 Cage 的默认登录密码")}</p>}
        {firstRunAccount && (
          <label className="account-device-option check-line">
            <input type="checkbox" checked={remember} disabled={busy} onChange={(e) => setRemember(e.target.checked)} />
            <span><strong>{tr("记住我")}</strong></span>
          </label>
        )}
      </>,
      status: progress(LOGIN_STEPS.filter((key) => key !== "relay" && key !== "connect" || states[key] === "running" || states[key] === "failed")),
      actions: submit("登录"),
      children: devices && !busy && (
        <FerryDevices limit={devices.limit} devices={devices.devices} thisName={thisName} onRevoke={revokeDevice} onClose={() => setDevices(null)} />
      ),
    });
  }

  // The steps, the chain last.
  return frame({
    label, title: label, back, gear, help: "run",
    onSubmit: () => runSteps(allSteps),
    body: <>
      <ul className="ferry-progress ferry-steps" aria-label={tr("配置步骤")}>{stepList.map(([key]) => stepLine(key))}</ul>
      {error && !busy && <p className="account-error ferry-error" role="alert">{localizeBackendMessage(error, tr)}</p>}
    </>,
    actions: <>
      {submit("重试")}
      {!busy && error && (
        <div className="ferry-links">
          <button type="button" className="text-button ferry-link" onClick={() => { setError(""); setPage("relay"); }}>{tr("修改")}</button>
          {!inline && accountMade && <button type="button" className="text-button ferry-link" onClick={() => { chooseFerryManual(true); onManual(); }}>{tr("手动配置")}</button>}
        </div>
      )}
    </>,
  });
}
