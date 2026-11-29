import React, { useRef, useState } from "react";
import { Check, ChevronLeft, CircleAlert, LoaderCircle, Settings, X } from "lucide-react";
import { api } from "./api";
import { CageLogo } from "./cage-logo.jsx";
import { useTranslation } from "./interface-language.mjs";
import { localizeBackendMessage } from "./backend-message.mjs";
import { RELAY_SOURCE, applyWorkingChain, chainCandidates, orderedExits, routeIs } from "./ferry-chain.mjs";
import { ferryOwnLink } from "./ferry-link.mjs";
import { regionLabel } from "./proxy-region.mjs";
import { FERRY_SERVER } from "./ferry-preset.mjs";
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

const STEPS = [
  ["account", "创建账户"],
  ["relay", "导入前置订阅"],
  ["connect", "连接前置"],
  ["ferry", "登录 Ferry"],
  ["exit", "导入出口"],
  ["chain", "组成代理链"],
];
export { RELAY_SOURCE } from "./ferry-chain.mjs";
const FERRY_SOURCE = "Ferry";
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const httpsAddress = (value) => {
  try { const u = new URL(value.trim()); return u.protocol === "https:" && Boolean(u.hostname); } catch { return false; }
};
const newSource = (before, after) => after.sources.find((s) => !before.sources.some((b) => b.id === s.id)) || null;
// Ferry's own subscription refused as the relay (ferry-link.mjs).
const RELAY_IS_FERRY = "前置订阅不能用 Ferry 的订阅链接";

// Ferry first run, in pages: the employee's own subscription (the relay),
// then the Ferry user name and password, then the Cage lite account (its own
// password: Cage's and Ferry's are separate, 2026-11-30), then the steps. The
// account is created first (every later step needs it), the subscription is imported
// and its fastest node applied so the network works, then Ferry is reached
// through it: its exits are imported, and the relay becomes the fastest node
// in the exit's region. Finished steps are kept, so a retry continues where it
// stopped. The Ferry address is preset; the gear shows it.
//
// With an account already there (inline, the 「从 Ferry 导入」 card of the proxy
// settings), the same steps run without creating the account: a relay
// subscription imported before is used again unless replaced, and the Ferry
// source is updated in place.
export function FerrySetup({ account, act, rememberLogin, onBack, onManual, onDone, inline = false, known = {}, relaySource = null }) {
  const tr = useTranslation();
  const [page, setPage] = useState(inline && relaySource ? "login" : "relay");
  const [form, setForm] = useState({ server: known.server || FERRY_SERVER, username: inline ? known.user || account?.username || "" : "", password: "", relay: "", cageUsername: "", cagePassword: "", cageConfirm: "" });
  const [showServer, setShowServer] = useState(!httpsAddress(known.server || FERRY_SERVER));
  const [remember, setRemember] = useState(true);
  const [states, setStates] = useState({});
  const [running, setRunning] = useState(false);
  const [error, setError] = useState("");
  const [loginFailed, setLoginFailed] = useState(false);
  const [summary, setSummary] = useState(null);
  const run = useRef({ done: new Set() });
  const accountMade = run.current.done.has("account");
  // The first run creates the account: its page comes after the sign-in.
  const needsAccount = !inline && !accountMade && !account?.exists;
  const field = (key) => ({ value: form[key], onChange: (event) => setForm({ ...form, [key]: event.target.value }) });
  const serverValid = httpsAddress(form.server);
  // Inline, an empty field keeps the relay subscription imported before.
  const relayIsFerry = Boolean(form.relay.trim()) && ferryOwnLink(form.relay, form.server);
  const relayValid = httpsAddress(form.relay) && !relayIsFerry || inline && Boolean(relaySource) && !form.relay.trim();
  const stepList = inline ? STEPS.filter(([key]) => key !== "account") : STEPS;
  const loginValid = form.username.trim() && [...form.username.trim()].length <= 40 && [...form.password].length >= 8;
  const cageMismatch = Boolean(form.cageConfirm) && form.cageConfirm !== form.cagePassword;
  const cageValid = !needsAccount || form.cageUsername.trim() && [...form.cageUsername.trim()].length <= 40 && [...form.cagePassword].length >= 8 && form.cageConfirm === form.cagePassword;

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
    account: async (ctx) => {
      if (account?.exists) return;
      await act("create", { username: form.cageUsername.trim(), password: form.cagePassword, confirm_password: form.cageConfirm });
      await rememberLogin(remember, form.cagePassword);
    },
    relay: async (ctx) => {
      const url = form.relay.trim();
      // The relay imported before — by this run, or before the inline card —
      // gets the new link in place instead of a second copy.
      const kept = ctx.relaySource || (inline ? relaySource : null);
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
      // The core runs once a route is applied: apply one node, then measure them all.
      await proxyJob("select", { node_id: ids[0] });
      const measured = await api("/proxy/delay", { node_ids: ids });
      ctx.relayResults = measured.results || [];
      if (!measured.best) throw new Error(tr("前置订阅没有可用节点"));
      if (measured.best !== ids[0]) await proxyJob("select", { node_id: measured.best });
    },
    ferry: async (ctx) => {
      // The Ferry sign-in only: the Cage account keeps its own name and password.
      const username = form.username.trim();
      const before = await api("/proxy");
      let answer;
      try {
        answer = await api("/ferry/login", { server: form.server.trim(), username, password: form.password });
      } catch (e) {
        setLoginFailed(e.status === 422);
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
    chain: async (ctx) => {
      // Each relay → exit pair is applied and tried through to the exit; the
      // first that answers is kept (ferry-chain.mjs).
      const exits = orderedExits(ctx.ferrySource.nodes, ctx.exits);
      if (!exits.length) throw new Error(tr("Ferry 账号没有可用出口"));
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
      setSummary({ relay: relay.node.name, delay: relay.delay, sameRegion: relay.sameRegion, exit: exit.name, region });
    },
  };

  const start = async () => {
    if (running || !serverValid || !relayValid || !loginValid || !cageValid) return;
    setPage("run");
    setRunning(true);
    setError("");
    const ctx = run.current;
    ctx.relayRejected = false;
    // A changed relay link imports it again, then measures and chains anew.
    if (ctx.done.has("relay") && form.relay.trim() && form.relay.trim() !== ctx.relayUrl) {
      for (const key of ["relay", "connect", "chain"]) ctx.done.delete(key);
    }
    // A retry starts again from the first step not done.
    setStates(Object.fromEntries(stepList.filter(([key]) => ctx.done.has(key)).map(([key]) => [key, "done"])));
    try {
      for (const [key] of stepList) {
        if (ctx.done.has(key)) continue;
        mark(key, "running");
        try { await steps[key](ctx); }
        catch (e) { mark(key, "failed"); throw e; }
        ctx.done.add(key);
        mark(key, "done");
      }
    } catch (e) {
      setError(e.message);
    } finally {
      setRunning(false);
    }
  };

  // The first run shows each page as a card with the Ferry mark; inline, the
  // pages fill the card of the proxy settings.
  const frame = ({ label, title, back, gear, children }) => inline ? (
    <section className="ferry-import ferry-setup" aria-label={tr(label)}>
      <div className="ferry-import-heading">
        <h4>{tr(title)}</h4>
        <div className="ferry-import-tools">
          {gear}
          {back && <button type="button" className="icon-button" aria-label={tr(back.close ? "关闭" : "返回")} title={tr(back.close ? "关闭" : "返回")} disabled={running} onClick={back.onClick}>{back.close ? <X size={16} /> : <ChevronLeft size={16} />}</button>}
        </div>
      </div>
      {children}
    </section>
  ) : (
    <section className="account-entry ferry-setup" aria-label={tr(label)}>
      {back && <SetupBack onClick={back.onClick} disabled={running} />}
      {gear}
      <FerryMark size={58} className="ferry-card-mark" />
      <h1>{tr(title)}</h1>
      {children}
    </section>
  );

  if (summary) {
    return frame({
      label: inline ? "从 Ferry 导入" : "从 Ferry 配置",
      title: "代理链已就绪",
      children: <>
        <dl className="ferry-summary">
          <dt>{tr("前置")}</dt>
          <dd>{summary.relay}<span className="ferry-muted"> · {tr("{0} ms", summary.delay)}</span>{!summary.sameRegion && <span className="ferry-tag">{tr("无同地区前置")}</span>}</dd>
          <dt>{tr("出口")}</dt>
          <dd>{summary.exit}{summary.region && <span className="ferry-muted"> · {regionLabel(summary.region)}</span>}</dd>
        </dl>
        <button className="primary account-submit" onClick={() => onDone()}>{tr(inline ? "完成" : "继续")}</button>
      </>,
    });
  }

  // The address can change until Ferry has answered.
  const serverEditable = !running && !run.current.done.has("ferry");
  if (showServer && serverEditable) return frame({
    label: "Ferry 地址",
    title: "Ferry 地址",
    back: serverValid ? { onClick: () => setShowServer(false) } : inline ? { close: true, onClick: onBack } : null,
    children: (
      <form onSubmit={(event) => { event.preventDefault(); if (serverValid) setShowServer(false); }}>
        <fieldset>
          <label className="account-field">{tr("Ferry 地址")}
            <input autoFocus type="url" inputMode="url" autoComplete="url" spellCheck={false} placeholder="https://" aria-invalid={!serverValid} {...field("server")} />
          </label>
          <button className="primary account-submit" disabled={!serverValid}>{tr("完成")}</button>
          {form.server !== FERRY_SERVER && <button type="button" className="text-button ferry-link" onClick={() => setForm({ ...form, server: FERRY_SERVER })}>{tr("恢复默认地址")}</button>}
        </fieldset>
      </form>
    ),
  });

  // Back: the relay page leaves (the first screen, or closes the card); the
  // login page returns to the relay page unless the relay is kept from before.
  // Once the first run made the account there is no first screen to return
  // to: the relay link is changed from the login page, and its page goes back
  // there.
  const relayKept = inline && relaySource || !inline && accountMade;
  let back = null;
  if (page === "relay") back = relayKept ? { onClick: () => setPage("login") } : onBack && { close: inline, onClick: onBack };
  else if (page === "login") back = inline && relaySource ? { close: true, onClick: onBack } : { onClick: () => setPage("relay") };
  else if (page === "cage") back = { onClick: () => setPage("login") };
  else if (inline && !running) back = { close: true, onClick: onBack };
  if (!inline && accountMade && page !== "relay") back = null;
  // 修改 after a failure opens the page of what failed: the relay link for its
  // import or connection, else the sign-in.
  const failedStep = stepList.find(([key]) => states[key] === "failed")?.[0];
  const editPage = failedStep === "relay" || failedStep === "connect" || run.current.relayRejected ? "relay" : "login";
  const gear = serverEditable && (
    <button type="button" className={inline ? "icon-button" : "setup-gear"} aria-label={tr("Ferry 地址")} title={tr("Ferry 地址")} onClick={() => setShowServer(true)}>
      <Settings size={inline ? 16 : 17} />
    </button>
  );
  const credentials = <>
    <label className="account-field">{tr("Ferry 用户名")}
      <input autoFocus={!inline || !form.username} autoComplete="username" maxLength={40} required {...field("username")} />
    </label>
    <label className="account-field">{tr("Ferry 密码")}
      <input type="password" autoFocus={inline && Boolean(form.username)} autoComplete="current-password" required {...field("password")} />
    </label>
  </>;
  const relayHost = () => { try { return new URL(form.relay.trim()).hostname; } catch { return ""; } };
  return frame({
    label: inline ? "从 Ferry 导入" : "从 Ferry 配置",
    title: inline ? "从 Ferry 导入" : page === "cage" ? "创建账户" : "从 Ferry 配置",
    back,
    gear,
    children: <>
      {page === "relay" && (
        <form onSubmit={(event) => { event.preventDefault(); if (relayValid && serverValid) setPage("login"); }}>
          <fieldset>
            <label className="account-field">{tr("前置订阅")}
              <input autoFocus type="url" inputMode="url" spellCheck={false} aria-invalid={relayIsFerry} placeholder={inline && relaySource?.host ? relaySource.host : "https://"} {...field("relay")} />
            </label>
            {relayIsFerry && <p className="account-error" role="alert">{tr(RELAY_IS_FERRY)}</p>}
            <button className="primary account-submit" disabled={!relayValid || !serverValid}>{tr("下一步")}</button>
          </fieldset>
        </form>
      )}
      {page === "login" && (
        <form onSubmit={(event) => {
          event.preventDefault();
          if (!needsAccount) { start(); return; }
          if (!loginValid || !serverValid) return;
          // The account's name starts as the Ferry user name.
          if (!form.cageUsername.trim()) setForm({ ...form, cageUsername: form.username.trim() });
          setPage("cage");
        }}>
          <fieldset>
            {relayKept && (
              <p className="ferry-relay-line">
                <span className="ferry-muted">{tr("前置订阅")}</span>
                <span>{relayHost() || relaySource?.host || relaySource?.name}</span>
                <button type="button" className="text-button" onClick={() => setPage("relay")}>{tr("更换")}</button>
              </p>
            )}
            {credentials}
            <button className="primary account-submit" disabled={!loginValid || !serverValid}>{tr(needsAccount ? "下一步" : "开始")}</button>
          </fieldset>
        </form>
      )}
      {page === "cage" && (
        <form onSubmit={(event) => { event.preventDefault(); start(); }}>
          <fieldset>
            <label className="account-field">{tr("用户名")}
              <input autoFocus autoComplete="username" maxLength={40} required placeholder={tr("你希望怎样被称呼")} {...field("cageUsername")} />
            </label>
            <label className="account-field">{tr("设置密码")}
              <input type="password" autoComplete="new-password" required {...field("cagePassword")} />
            </label>
            <label className="account-field">{tr("确认密码")}
              <input type="password" autoComplete="new-password" required aria-invalid={cageMismatch} {...field("cageConfirm")} />
            </label>
            {cageMismatch && <p className="account-error" role="alert">{tr("两次密码不一致")}</p>}
            <label className="account-device-option check-line">
              <input type="checkbox" checked={remember} onChange={(e) => setRemember(e.target.checked)} />
              <span><strong>{tr("记住我")}</strong></span>
            </label>
            <button className="primary account-submit" disabled={!cageValid || !loginValid || !serverValid}>{tr("开始")}</button>
          </fieldset>
        </form>
      )}
      {page === "run" && (
        <form onSubmit={(event) => { event.preventDefault(); start(); }}>
          <fieldset disabled={running}>
            {loginFailed && !running && credentials}
            <ol className="ferry-steps" aria-label={tr("配置步骤")}>
              {stepList.map(([key, label]) => {
                const state = states[key] || "waiting";
                return (
                  <li key={key} data-state={state}>
                    <span className="ferry-step-mark">
                      {state === "done" ? <Check size={14} /> : state === "running" ? <LoaderCircle size={14} className="spin" /> : state === "failed" ? <CircleAlert size={14} /> : null}
                    </span>
                    <span>{tr(label)}</span>
                  </li>
                );
              })}
            </ol>
            {error && <p className="account-error" role="alert">{localizeBackendMessage(error, tr)}</p>}
            {!running && error && <button className="primary account-submit" disabled={!loginValid || !serverValid}>{tr("重试")}</button>}
            {running && <button className="primary account-submit" disabled>{tr("正在配置…")}</button>}
            {!running && error && <button type="button" className="text-button ferry-link" onClick={() => { setError(""); setPage(editPage); }}>{tr("修改")}</button>}
            {!running && error && !inline && accountMade && <button type="button" className="text-button ferry-link" onClick={onManual}>{tr("手动配置")}</button>}
          </fieldset>
        </form>
      )}
    </>,
  });
}
