import React, { useEffect, useRef, useState } from "react";
import { ExternalLink } from "lucide-react";
import { api, native, nativeAvailable } from "./api";
import "./about-settings.css";
import { activeInterfaceLanguage, useTranslation } from "./interface-language.mjs";
import { localizeBackendMessage } from "./backend-message.mjs";
import { FailureCard } from "./failure-card";
import { updateFailure } from "./update-failure.mjs";
import { StatusIcon } from "./status-icon";
import { ActionButton } from "./action-button";
import { CageLogo } from "./cage-logo.jsx";
import { ProductName } from "./product-name.jsx";

const repository = "https://github.com/gege-tlph/Claude-Cage";
const links = [
  ["releases", "发行说明", `${repository}/releases`],
  ["license", "许可证", `${repository}/blob/main/LICENSE`],
  ["third-party", "第三方许可", `${repository}/blob/main/THIRD_PARTY_LICENSES`],
];
const activePhases = new Set(["checking", "downloading", "downloaded", "verifying", "installing"]);

// The App's own updater, the one behind the sidebar's update button, read as
// one release result: About shows the same state and does not ask GitHub
// again on its own.
function updaterResult(state) {
  if (state.phase === "failed" || state.phase === "waiting")
    return { status: "failed", error: state.message || "更新未完成", retryAt: state.phase === "failed" ? state.retryAt : "" };
  if (state.phase === "current") return { status: "current", version: state.currentVersion };
  if (state.latestVersion && ["available", "ready", "manual", ...activePhases].includes(state.phase))
    return { status: "available", version: state.latestVersion };
  return null;
}

const clockTime = (value) => new Date(value).toLocaleTimeString(activeInterfaceLanguage(), { hour: "2-digit", minute: "2-digit" });

// The update state as one row: a status circle, its name, and the one action
// that comes next (user, 2026-12-01: design A). With a failure card below, the
// card says why and the row only names the state.
function updateRow(item, own, checking, failure, tr) {
  const phase = own?.state.phase;
  const next = own?.state.latestVersion || item?.version || "";
  if (checking) return { icon: "busy", title: tr("正在检查更新") };
  if (phase === "downloading") {
    const percent = own.state.totalBytes > 0 ? Math.max(0, Math.min(100, Math.floor((own.state.receivedBytes || 0) / own.state.totalBytes * 100))) : null;
    return { icon: "busy", title: tr("正在下载 {0}", next), detail: percent === null ? "" : percent + "%", percent };
  }
  if (phase === "downloaded" || phase === "verifying") return { icon: "busy", title: tr("正在验证 {0}", next) };
  if (phase === "installing") return { icon: "busy", title: tr("正在安装 {0}", next) };
  if (phase === "ready") return { icon: "selected", title: tr("{0} 已下载", next), action: "install" };
  // Where the system installs updates the phase is always "manual", with a
  // version only when there is a newer one.
  if (phase === "manual" && next) return { icon: "info", title: tr("有新版本 {0}", next), action: "releases" };
  if (!item) return { icon: "idle", title: tr("尚未检查"), action: "check" };
  if (item.error) {
    const retry = Date.parse(item.retryAt || "");
    return { icon: "fail", title: failure ? tr("更新失败") : localizeBackendMessage(item.error, tr), action: "check", detail: retry ? tr("{0} 后可重试", clockTime(retry)) : "" };
  }
  if (item.status === "available")
    return { icon: "info", title: tr("有新版本 {0}", item.version), tag: item.prerelease ? tr("预发行版") : "", action: own ? "download" : "check" };
  if (item.status === "current") return { icon: "done", title: tr("已是最新版本"), action: "check" };
  if (item.status === "ahead") return { icon: "info", title: tr("高于最新发行版"), action: "check" };
  if (item.status === "unknown") return { icon: "warn", title: tr("无法比较版本"), action: "check" };
  return { icon: "idle", title: tr("暂无公开发行版"), action: "check" };
}

// updates: the App's updater when this page runs in the App; a browser or
// remote client checks through the controller instead.
export function AboutSettings({ updates }) {
  const tr = useTranslation();
  const own = updates?.available ? updates : null;
  const [build, setBuild] = useState(null);
  const [result, setResult] = useState(null);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [clock, setClock] = useState(Date.now);
  const [checkedAt, setCheckedAt] = useState("");
  const item = own ? updaterResult(own.state) : result?.release;
  const checking = own ? own.state.phase === "checking" : busy;
  const retryAt = Date.parse(item?.retryAt || "") || 0;
  const coolingDown = own ? own.coolingDown : retryAt > clock;
  useEffect(() => {
    if (own || !coolingDown) return;
    const timer = setTimeout(() => setClock(Date.now()), Math.min(60000, retryAt - Date.now()));
    return () => clearTimeout(timer);
  }, [clock, coolingDown, retryAt, own]);
  const request = useRef(null);
  useEffect(() => {
    const controller = new AbortController();
    api("/client/about", undefined, undefined, {}, { signal: controller.signal })
      .then(setBuild).catch(error => { if (!controller.signal.aborted) setError(error.message); })
      .finally(() => { if (!controller.signal.aborted) setLoading(false); });
    return () => { controller.abort(); request.current?.abort(); };
  }, []);
  const check = async () => {
    setError("");
    if (own) {
      if (activePhases.has(own.state.phase) || own.coolingDown) return;
      await own.run("check");
      setCheckedAt(new Date().toISOString());
      return;
    }
    if (request.current || retryAt > Date.now()) return;
    const controller = new AbortController();
    request.current = controller;
    setBusy(true); setResult(null);
    try {
      const next = await api("/client/about", {}, undefined, {}, { signal: controller.signal });
      setBuild(next.build); setResult(next); setCheckedAt(next.checkedAt || ""); setClock(Date.now());
    } catch (error) { if (!controller.signal.aborted) setError(error.message); }
    finally {
      request.current = null;
      if (!controller.signal.aborted) setBusy(false);
    }
  };
  // In the App the links open in the system browser; elsewhere they are plain links.
  const reference = (kind) => async (event) => {
    if (!nativeAvailable()) return;
    event.preventDefault();
    try { await native("appReference", { kind }); } catch (failure) { setError(failure.message); }
  };

  const failure = item?.error && own && updateFailure(item.error, own.state.phase);
  const row = updateRow(item, own, checking, failure, tr);
  const version = loading ? tr("正在读取…") : build?.version || tr("未知");
  const channel = build?.version?.includes("-") ? tr("预发行版") : tr("正式版");
  const commit = build?.commit ? <code title={build.commit}>{build.commit.slice(0, 12)}</code> : <span>{loading ? tr("正在读取…") : tr("未记录")}</span>;
  const action = row.action === "download" ? <button className="primary" onClick={() => void own.run("install")}>{tr("下载更新")}</button>
    : row.action === "install" ? <button className="primary" onClick={() => void own.run("install")}>{tr("安装并重启")}</button>
      : row.action === "releases" ? <button onClick={reference("releases")}>{tr("查看新版本")}</button>
        : row.action === "check" ? <ActionButton phase={checking ? "busy" : "idle"} busyLabel={tr("正在检查")} disabled={coolingDown} onClick={check}>
          {coolingDown ? tr("等待重试") : tr("检查更新")}</ActionButton>
          : null;
  const detail = row.detail || (item && checkedAt && row.percent == null && row.icon !== "busy" ? tr("检查于 {0}", clockTime(checkedAt)) : "");
  // The sidebar's temporary notice would say the same again over this page
  // (about-settings.css); one about another failure stays.
  const saysFailure = Boolean(own && item?.error) && (!own.startupFailure || own.startupFailure === item.error);
  return <section className="about-settings" aria-label={tr("关于 Cage lite")} data-says-failure={saysFailure || undefined}>
    <div className="section-title"><h3>{tr("关于")}</h3></div>
    <div className="settings-card">
      <div className="about-identity">
        <CageLogo className="about-logo" />
        <div className="about-identity-copy">
          <strong><ProductName /></strong>
          <span>{build?.version ? `${version} · ${channel}` : version}</span>
          <span className="about-commit">{commit}{build?.modified && <span className="about-tag">{tr("含未提交修改")}</span>}</span>
        </div>
      </div>
      <div className="settings-row about-update-row" aria-live="polite" aria-busy={row.icon === "busy"}>
        <StatusIcon state={row.icon} size={18} />
        <div className="settings-row-copy">
          <strong>{row.title}{row.tag && <span className="about-tag">{row.tag}</span>}</strong>
          {row.percent != null && <span className="about-progress" role="progressbar" aria-label={tr("更新下载进度")} aria-valuenow={row.percent} aria-valuemin={0} aria-valuemax={100}>
            <span style={{ width: row.percent + "%" }} /></span>}
          {detail && <small>{detail}</small>}
        </div>
        {action && <div className="settings-row-control">{action}</div>}
      </div>
    </div>
    <nav className="about-links" aria-label={tr("链接")}>
      {links.map(([kind, label, href]) => <a key={kind} href={href} target="_blank" rel="noopener noreferrer" onClick={reference(kind)}>
        {tr(label)}<ExternalLink size={13} aria-hidden="true" /></a>)}
    </nav>
    {failure && <FailureCard compact failure={failure} onTool={async (name) => {
      if (name === "retry-update") return own.run("install");
      if (name === "releases") return native("appReference", { kind: "releases" });
    }} />}
    {error && <p className="error-message" role="alert">{localizeBackendMessage(error, tr)}</p>}
  </section>;
}
