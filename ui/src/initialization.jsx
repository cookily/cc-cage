import React, { useEffect, useRef, useState } from "react";
import { Check, ChevronLeft, LoaderCircle, ShieldCheck } from "lucide-react";
import { api, native, nativeAvailable } from "./api";
import { isRemoteClient } from "./client-context.mjs";
import { useAccount } from "./account";
import { GuestSystemPicker, validGuestChoice } from "./guest-system-picker";
import { InitializationStorage } from "./initialization-storage";
import { GuestProfileOptions, guestOptionsForSystem } from "./guest-profile";
import { ProxySettings } from "./proxy-settings";
import { InitializationDNS } from "./initialization-dns";
import { SetupProgress } from "./setup-progress";
import { DiagnosticSettings } from "./diagnostics.jsx";
import { InitializationDetails } from "./initialization-checks";
import { StatusActivity } from "./status-activity";
import { FailureCard } from "./failure-card";
import { TOOL_CANCELED, enableClientHelloSplit, enableInstallTLS12, reapplyNode, refreshSource, restoreFerry } from "./failure-flows.mjs";
import { Modal } from "./modal";
import { SafetyMessage } from "./safety-message";
import { needsEnvironmentRestart, needsProxySetup } from "./onboarding-state.mjs";
import { beginInstall, formatSpeed, mirrorNames } from "./debian-mirrors.mjs";
import { networkState } from "./safety-state.mjs";
import { useSSHNavigation } from "./remote-hosts";
import { StartupBrand } from "./startup-brand.jsx";
import { setupState } from "./tray-state.mjs";
import { useTrayState } from "./tray-page";
import "./initialization.css";
import { useTranslation } from "./interface-language.mjs";
import { localizeBackendMessage } from "./backend-message.mjs";

const steps = [["system", "系统与存储"], ["proxy", "网络代理"], ["install", "安装与检查"]];
// Jobs the network monitor may start by itself during first run: not the
// install's state (see installJob).
const BACKGROUND_JOBS = new Set(["proxy", "proxy-update", "proxy-network"]);

// statusBar is the status bar's content, under the page.
function InitializationFrame({ children, statusBar }) {
  const tr = useTranslation();
  const page = <main className="initialization">
    <StartupBrand label={tr("首次设置")} />
    {children}
  </main>;
  if (!statusBar) return page;
  return <div className="initialization-shell">
    {page}
    <footer className="status-bar initialization-status-bar">{statusBar}</footer>
  </div>;
}

const setupApi = (path, body, method, headers = {}, options) =>
  api(path, body, method, { "X-Cage-Initiator": "setup", ...headers }, options);

export function InitializationGate({ children }) {
  const tr = useTranslation();
  const [state, setState] = useState(null);
  const [error, setError] = useState("");
  const [attempt, retry] = useState(0);
  const remote = isRemoteClient();
  useTrayState(error && !remote ? { environment: "error", status: "连接失败" } : null);
  useEffect(() => {
    // On a high-density screen "balanced display" leaves the guest at 3/4 of
    // the screen's pixels and the remote display blurry; the host turns it
    // off once, before the environment's first start reads it.
    if (remote || !(window.devicePixelRatio > 1)) return;
    api("/display-density", { device_pixel_ratio: window.devicePixelRatio }).catch(() => {});
  }, [remote]);
  useEffect(() => {
    if (remote) return;
    let live = true;
    setError("");
    (async () => {
      const next = await setupApi("/environment/initialization");
      if (next.required && !next.tracked && !next.started) await setupApi("/environment/initialization", { action: "begin" });
      if (live) setState(next);
    })().catch(error => { if (live) setError(error.message); });
    return () => { live = false; };
  }, [remote, attempt]);
  if (remote) return children;
  if (error) return <InitializationFrame><section className="initialization-content"><h1>{tr("继续准备 Cage lite")}</h1><p role="alert"><SafetyMessage message={error} /></p><button className="primary" onClick={() => retry(value => value + 1)}>{tr("重新连接")}</button><DiagnosticSettings /></section></InitializationFrame>;
  if (!state) return <InitializationFrame><section className="initialization-content"><h1>{tr("正在读取环境状态")}</h1><p role="status"><LoaderCircle size={18} className="spin" />{tr("正在检查已有配置和安装进度…")}</p></section></InitializationFrame>;
  return state.required ? <Initialization initial={state} onComplete={() => setState({ required: false })} /> : children;
}

function Initialization({ initial, onComplete }) {
  const tr = useTranslation();
  const { account, refresh } = useAccount();
  const navigation = useSSHNavigation();
  const [step, setStep] = useState(initial.started || account?.guest_system ? "install" : "system");
  const [status, setStatus] = useState(null);
  const [proxy, setProxy] = useState(null);
  // Only after 从 Ferry 配置 (user, 2026-11-29): the chain the Ferry setup
  // applied ends at a Ferry exit; when it answers, 系统与存储 goes straight on
  // to the install, skipping 网络代理. 从 Cage 配置 always shows that step.
  // 上一步 from the install still opens it.
  const [proxyWorks, setProxyWorks] = useState(false);
  useEffect(() => {
    setProxyWorks(false);
    if (step !== "system" || needsProxySetup(null, status, proxy) || !proxy?.running) return;
    let live = true;
    (async () => {
      const known = await api("/ferry");
      const ferrySource = (proxy.sources || []).find((source) => source.id && source.id === known?.source);
      if (!ferrySource?.nodes?.some((node) => node.id === proxy.selected)) return;
      await api("/proxy/delay", { node_id: proxy.selected });
      if (live) setProxyWorks(true);
    })().catch(() => {});
    return () => { live = false; };
  }, [step, proxy?.selected, proxy?.running, proxy?.active]);
  const [choice, setChoice] = useState(undefined);
  const [guestProfile, setGuestProfile] = useState(null);
  const [storage, setStorage] = useState(null);
  const [pending, setPending] = useState(null);
  const [canReselect, setCanReselect] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [entering, setEntering] = useState(false);
  const [error, setError] = useState("");
  const [connectionError, setConnectionError] = useState("");
  const [mirrors, setMirrors] = useState(null);
  const [mirrorChoice, setMirrorChoice] = useState("");
  const [measuring, setMeasuring] = useState(false);
  const [details, setDetails] = useState(false);
  const [dialog, setDialog] = useState(null);
  const [proxyDirty, setProxyDirty] = useState(false);
  const alive = useRef(true);
  const pollNow = useRef(null);
  const actionPending = useRef(false);
  const restored = useRef(false);
  const job = status?.job || {};
  // The install step is about the install's own jobs. A proxy job the
  // network monitor starts by itself (a subscription's scheduled update, the
  // Ferry exit watcher's early update) can fail meanwhile — with the proxy
  // down it does — and must not hide the install's failure and its tools,
  // nor take 继续安装 away (cage-4d, 2026-11-30): it shows on a card of its
  // own (backgroundFailure).
  const lastInstallJob = useRef({});
  const backgroundJob = BACKGROUND_JOBS.has(job.kind);
  if (!backgroundJob) lastInstallJob.current = job;
  const installJob = backgroundJob ? lastInstallJob.current : job;
  const backgroundFailure = backgroundJob && job.error && !job.running ? job : null;
  const busy = submitting || Boolean(job.running);
  // The install itself running (the spinner and 停止安装): a background job
  // running says what it does instead, and stopping it is no install's stop.
  const installBusy = submitting || Boolean(installJob.running);
  const backgroundRunning = backgroundJob && Boolean(job.running) && !installBusy;
  const network = networkState(status);
  const needsRestart = needsEnvironmentRestart(status);
  const showReady = entering || Boolean(status?.ready && status.vm_running && !busy && !installJob.error && !needsRestart && network.mode === "open");
  useTrayState(setupState({ disconnected: Boolean(connectionError), busy }));
  const confirm = options => new Promise(resolve => setDialog({ ...options, resolve }));
  const settleDialog = value => { dialog?.resolve(value); setDialog(null); };

  useEffect(() => {
    alive.current = true;
    let timer, polling = false;
    async function poll() {
      if (polling || !alive.current) return;
      clearTimeout(timer);
      polling = true;
      try {
        const next = await setupApi("/status");
        if (!alive.current) return;
        setStatus(next);
        const results = await Promise.allSettled([
          setupApi("/proxy"),
          account?.guest_system ? Promise.resolve(null) : setupApi("/environment/guest-systems"),
        ]);
        if (!alive.current) return;
        // A successful status read does not mean the related configuration
        // reads recovered. Keep the notice mounted until the full poll succeeds.
        const failedRead = results.find(result => result.status === "rejected");
        setConnectionError(failedRead ? failedRead.reason.message : "");
        if (results[0].status === "fulfilled") setProxy(results[0].value);
        if (results[1].status === "fulfilled") {
          const install = results[1].value;
          setPending(install?.pending || null);
          setCanReselect(Boolean(install?.reselect));
          if (!restored.current) {
            restored.current = true;
            if (initial.started && !initial.prepared && !account?.guest_system && !install?.pending && !next.job?.running && !next.job?.setup_progress && !next.ready) setStep("system");
          }
        }
        if (next.job?.running && ["start", "guest-install", "safety"].includes(next.job.kind)) setStep("install");
      } catch (error) { if (alive.current) setConnectionError(error.message); }
      finally {
        polling = false;
        if (alive.current) timer = setTimeout(poll, 1200);
      }
    }
    pollNow.current = poll;
    poll();
    if (nativeAvailable()) native("workbenchReady").catch(() => {});
    window.cageWorkbenchAction = async action => { if (action === "quit") await native("quitNow"); };
    return () => { alive.current = false; clearTimeout(timer); pollNow.current = null; delete window.cageWorkbenchAction; };
  }, [account?.guest_system]);

  async function run(operation) {
    if (actionPending.current) return;
    actionPending.current = true;
    setSubmitting(true); setError("");
    try { await operation(); }
    catch (error) { if (alive.current) setError(error.message); }
    finally { actionPending.current = false; if (alive.current) { setSubmitting(false); pollNow.current?.(); } }
  }
  function startOptions() {
    if (account?.guest_system) return {};
    if (pending) return { guest_system: pending.system };
    const preferences = guestProfile ? { guest_profile: guestOptionsForSystem(guestProfile, choice?.guest_system) } : {};
    if (!choice) return installJob.setup_progress?.system ? { guest_system: installJob.setup_progress.system } : preferences;
    return { guest_system: choice.guest_system, ...preferences };
  }
  async function install(mirrorChoice) {
    if (needsProxySetup(null, status, proxy)) { setError("请先选择并应用代理节点。"); setStep("proxy"); return; }
    // Before the first install, measure the Debian sources through the proxy
    // once; the saved choice is reused by later updates and maintenance.
    const checkMirrors = !status?.vm_running && !installJob.setup_progress;
    await run(async () => {
      setMeasuring(checkMirrors && typeof mirrorChoice !== "string");
      let outcome;
      try { outcome = await beginInstall(setupApi, { mirrorChoice: typeof mirrorChoice === "string" ? mirrorChoice : "", checkMirrors, startOptions: startOptions() }); }
      finally { if (alive.current) setMeasuring(false); }
      if (!alive.current) return;
      if (outcome.mirrors) { setMirrors(outcome.mirrors); setMirrorChoice(outcome.mirrors.preference); setStep("install"); return; }
      setMirrors(null);
      const { accepted } = outcome;
      setStep("install");
      setStatus(current => ({ ...current, job: { ...accepted, running: true, kind: accepted.kind || "start", message: accepted.message || tr("正在准备环境…") } }));
    });
  }
  async function stop() {
    if (!await confirm({ title: "停止当前安装？", body: "安装进度、已下载文件和虚拟磁盘会保留。你可以在此界面继续安装。", confirm: "停止安装" })) return TOOL_CANCELED;
    await run(async () => { const accepted = await setupApi("/stop", {}); setStatus(current => ({ ...current, job: { ...accepted, running: true } })); });
  }
  async function waitForJob(accepted, kind) {
    if (!accepted.id) throw new Error(tr("操作未返回任务编号，请核对状态后重试。"));
    while (alive.current) {
      const next = await setupApi("/status");
      if (!alive.current) break;
      setStatus(next);
      const current = next.job;
      if (current?.id !== accepted.id || current.kind !== kind) throw new Error(tr("操作状态已变化，请核对状态后重试。"));
      if (current.error || current.canceled) throw new Error(current.error || tr("操作已取消，请核对状态后重试。"));
      if (!current.running) return next;
      await new Promise(resolve => setTimeout(resolve, 300));
    }
    throw new Error(tr("初始化页面已关闭，操作未继续。"));
  }
  // A changed exit or environment configuration only takes effect after a full
  // stop. Confirm first, then start only after the accepted stop has finished.
  async function restart() {
    const running = status.vm_running;
    if (!await confirm({ title: running ? tr("重启环境并检查？") : tr("启动环境并检查？"), body: tr("当前终端会话会结束。检查通过前外网保持关闭。"), confirm: running ? tr("重启并检查") : tr("启动并检查") })) return TOOL_CANCELED;
    await run(async () => {
      const current = await setupApi("/status");
      if (!alive.current) return;
      if (current.job?.running) throw new Error(tr("其他操作仍在进行，请等待完成后重试。"));
      if (current.vm_running) {
        const stopped = await waitForJob(await setupApi("/stop", {}), "stop");
        if (stopped.vm_running) throw new Error(tr("环境尚未停止，请核对状态后重试。"));
      }
      if (!alive.current) return;
      const accepted = await setupApi("/start", startOptions());
      if (!accepted.id) throw new Error(tr("启动请求未返回任务编号，请核对状态后重试。"));
      setStatus(current => ({ ...current, job: { ...accepted, running: true, kind: "start", message: accepted.message || tr("正在启动并检查环境…") } }));
    });
  }
  async function enter() {
    await run(async () => {
      setEntering(true);
      try {
        await setupApi("/environment/initialization", { action: "complete" });
        await refresh();
        if (alive.current) onComplete();
      } finally {
        if (alive.current) setEntering(false);
      }
    });
  }
  async function checkNetwork() {
    await run(async () => {
      const accepted = await setupApi("/safety/check", {});
      setStatus(current => ({ ...current, job: { ...accepted, running: true, kind: "safety", message: tr("正在检查代理出口和环境隔离…") } }));
    });
  }
  async function back() {
    if (step === "proxy" && proxyDirty && !await confirm({ title: "放弃尚未应用的代理修改？", body: "已经保存并应用的代理会保留，当前未应用的表单修改会丢弃。", confirm: "放弃修改" })) return;
    setProxyDirty(false);
    setStep(step === "install" ? "proxy" : pending && !canReselect || account?.guest_system ? "install" : "system");
  }
  async function nextFromSystem() {
    let skipProxy = false;
    await run(async () => {
      const directory = storage.directory.trim();
      if (directory !== storage.location.directory) {
        const accepted = await setupApi("/environment/storage", { directory, previous: storage.location.directory, migrate: false });
        let job;
        do {
          await new Promise(resolve => setTimeout(resolve, 300));
          if (!alive.current) return;
          const next = await setupApi("/status");
          setStatus(next); job = next.job;
          if (job.id !== accepted.id) throw new Error("存储操作状态已变化，请核对目录后重试。");
        } while (job.running);
        if (job.error) throw new Error(job.error);
        const location = await setupApi("/environment/storage");
        if (location.directory !== directory) throw new Error("存储目录尚未保存，请重新选择后重试。");
        setStorage({ location, directory: location.directory });
      }
      skipProxy = proxyWorks;
      if (!skipProxy) setStep("proxy");
    });
    if (skipProxy) await install();
  }

  const failed = Boolean(installJob.error || error);
  const stopped = !busy && !status?.ready && (installJob.kind === "stop" || installJob.canceled);
  const networkPending = Boolean(status?.ready && status.vm_running && network.mode !== "open");
  const progress = !status?.ready && installJob.setup_progress ? { ...installJob, setup_progress: installJob.setup_progress } : null;
  // The install card stays through the network check after the install and
  // ends with ✓完成 → 进入工作台 (setup-progress.jsx).
  const lastProgress = useRef(null);
  if (progress) lastProgress.current = progress;
  const checkingCard = !progress && installJob.running && !installJob.error && installJob.kind === "start" && lastProgress.current ? lastProgress.current : null;
  const finishedCard = !progress && showReady && lastProgress.current ? lastProgress.current : null;
  const index = steps.findIndex(([key]) => key === step);
  const title = steps[index][1];
  // Only the install's own jobs describe this step; another job's message
  // (such as a saved DNS setting's) is not install state (S1).
  const installMessage = ["start", "guest-install", "safety", "stop"].includes(installJob.kind) ? localizeBackendMessage(installJob.message, tr) : "";
  const resumable = Boolean(initial.started || pending || installJob.setup_progress);
  const checkPending = Boolean(status?.ready && network.mode !== "open" && !busy && !needsRestart);
  // The failure card's tools in first run. There is no settings page: the
  // network tools go back to the 网络代理 step, whose 「下一步：安装」 carries
  // on. Every other tool ends where the install ends (环境已就绪).
  // failure: the card's own (the install's, or a background job's): a
  // subscription tool updates the subscription it names.
  const initializationTool = async (name, failure = installJob.failure) => {
    if (name === "settings:network" || name === "settings:dns") return setStep("proxy");
    if (name === "stop") return stop();
    if (name === "restart" || needsRestart) return restart();
    if (name === "recheck") return checkNetwork();
    if (name === "reapply") await reapplyNode(setupApi);
    if (name === "split-retry") await enableClientHelloSplit(setupApi);
    if (name === "ferry-restore") await restoreFerry(setupApi);
    // A subscription's failure (an update the monitor started) is mended by
    // updating it again, as on the workbench; nothing to install for it.
    if (name === "refresh" || name === "refresh-host" || name === "refresh-node") {
      // A dropped chain (not paired again): 继续安装 would fail again until a
      // node is applied in the 网络代理 step.
      try {
        // A Ferry chain is paired again only: 继续安装 stays the user's.
        const job = await refreshSource(setupApi, failure?.target, name === "refresh-host", name === "refresh-node", (options) => confirm({ ...options, title: tr(options.title) }), { recheck: false });
        if (job?.routeDropped) setStep("proxy");
        return job;
      } catch (error) {
        if (error.routeDropped) setStep("proxy");
        throw error;
      }
    }
    if (name === "tls12-retry") return enableInstallTLS12(setupApi, install);
    return install();
  };
  const checks = status?.safety?.report?.checks || [];
  // First run has no settings page, so the log always offers the diagnostics
  // package; while the install card shows the progress, only the icon stays.
  const statusBar = <span className="status-spacer">
    <StatusActivity job={status?.job} hideMessage={Boolean(progress)} exportAlways />
  </span>;
  return <InitializationFrame statusBar={statusBar}>
    <section className="initialization-content">
      <ol className="initialization-steps" aria-label={tr("首次设置步骤")}>{steps.map(([key, label], position) => <li key={key} aria-current={step === key ? "step" : undefined}><span>{position < index ? <Check size={14} /> : position + 1}</span><span className="initialization-step-label" data-label={tr(label)}>{tr(label)}</span></li>)}</ol>
      <div className="initialization-title"><h1>{tr(title)}</h1></div>
      {connectionError && <div className="initialization-notice" role="alert"><SafetyMessage message={connectionError} /><button onClick={() => pollNow.current?.()}>{tr("重新连接")}</button></div>}
      {!status ? <p role="status"><LoaderCircle size={18} className="spin" />{tr("正在读取安装状态…")}</p> : <>
        <div className="initialization-stage" key={step}>
          {step === "system" && <>
            <GuestSystemPicker system={choice} onChange={setChoice} onReselect={() => { setPending(null); setCanReselect(false); }} preserveOnUnmount />
            {pending ? null : <>
              <InitializationStorage value={storage} onChange={setStorage} disabled={busy} />
              <GuestProfileOptions value={guestProfile} onChange={setGuestProfile} disabled={busy} system={choice?.guest_system} />
            </>}
          </>}
          {step === "proxy" && <><ProxySettings initializing status={status} onTool={initializationTool} onConfirm={confirm} onDirty={setProxyDirty} onApplied={async () => { setProxy(await api("/proxy")); pollNow.current?.(); }} /><InitializationDNS status={status} disabled={busy} open={Boolean(installJob.error)} /></>}
          {step === "install" && mirrors && <section className="initialization-notice" aria-label={tr("Debian 软件源")}><h2>{tr("Debian 软件源")}</h2>
            <table className="mirror-samples"><tbody>{mirrors.samples.map(sample => <tr key={sample.id}><td>{tr(sample.name)}</td><td><code>{sample.host}</code></td><td>{sample.error ? <span className="mirror-error">{tr(sample.error)}</span> : formatSpeed(sample.bytes_per_second)}</td></tr>)}</tbody></table>
            {mirrors.failure && <FailureCard compact failure={mirrors.failure} hide={["settings:project", "settings:resources"]} labels={{ "settings:network": "网络代理", "settings:dns": "网络代理" }}
              onTool={(name) => initializationTool(name, mirrors.failure)} />}
            <label className="mirror-option"><input type="radio" name="debian-mirror" value="auto" checked={mirrorChoice === "auto"} onChange={() => setMirrorChoice("auto")} />{tr("官方源优先")}{mirrors.recommended === "auto" && !mirrors.failure && <em>{tr("推荐")}</em>}</label>
            <label className="mirror-option"><input type="radio" name="debian-mirror" value={mirrors.domestic} checked={mirrorChoice === mirrors.domestic} onChange={() => setMirrorChoice(mirrors.domestic)} />{tr("{0}优先", tr(mirrorNames[mirrors.domestic] ?? mirrors.domestic))}{mirrors.recommended === mirrors.domestic && <em>{tr("推荐")}</em>}</label>
            <button className="primary" disabled={busy || !mirrorChoice || Boolean(connectionError)} onClick={() => install(mirrorChoice)}>{submitting && <LoaderCircle size={16} className="spin" />}{tr("开始安装")}</button></section>}
          {step === "install" && <>
            {finishedCard ? <SetupProgress job={finishedCard} finished entering={entering} onEnter={enter} disconnected={Boolean(connectionError)} />
            : checkingCard ? <SetupProgress job={checkingCard} checking onStop={stop} disconnected={Boolean(connectionError)} />
            : showReady ? <div className="initialization-ready"><ShieldCheck size={36} /><h2 role={entering ? "status" : undefined}>{tr(entering ? "正在进入工作台" : "环境已就绪")}</h2></div> : <>
            {needsRestart && <section className="initialization-notice" aria-label={tr("需要重启环境")}><h2>{tr("需要重启环境")}</h2><button className="primary" disabled={busy || Boolean(connectionError)} onClick={restart}>{status.vm_running ? tr("重启环境并检查") : tr("启动环境并检查")}</button></section>}
            {progress ? <SetupProgress job={progress} onStop={stop} onRetry={needsRestart ? restart : install} onTool={initializationTool} disconnected={Boolean(connectionError) || submitting} /> : checkPending
              // Installed and connected: the network check is this card's state (no second block).
              ? <div className="initialization-operation" role="status"><p>{status.safety?.error || installJob.error || status.network_error || tr("网络与隔离未检查")}</p><button className="primary" disabled={Boolean(connectionError)} onClick={checkNetwork}>{tr("网络与隔离检查")}</button></div>
              : mirrors ? null : <div className="initialization-operation" role="status"><p>{(installBusy || backgroundRunning) && <LoaderCircle size={18} className="spin" />}{measuring ? tr("正在测量软件源速度…") : backgroundRunning ? localizeBackendMessage(job.message, tr) || tr("正在更新订阅…") : stopped ? tr("安装已停止") : installMessage || (status.vm_running ? tr("环境已启动") : resumable ? tr("安装未完成") : tr("未开始"))}</p>{!busy && !installJob.error && !mirrors && !needsRestart && <button className="primary" disabled={Boolean(connectionError)} onClick={install}>{status.ready ? tr("重新启动并检查") : resumable ? tr("继续安装") : tr("开始安装")}</button>}{installBusy && !measuring && <button onClick={stop} disabled={submitting}>{tr("停止安装")}</button>}</div>}
            {installJob.error && !progress && !checkPending && installJob.failure && <FailureCard failure={installJob.failure} hide={["settings:project", "settings:resources"]} labels={{ "settings:network": "网络代理", "settings:dns": "网络代理" }}
              onTool={(name) => initializationTool(name, installJob.failure)} />}
            {installJob.error && !progress && !checkPending && !installJob.failure && <div className="initialization-notice" role="alert"><SafetyMessage message={installJob.error} />{!networkPending && !needsRestart && <button className="primary" disabled={busy || Boolean(connectionError)} onClick={install}>{tr("继续安装")}</button>}</div>}
            {backgroundFailure && (backgroundFailure.failure
              ? <FailureCard compact failure={{ ...backgroundFailure.failure, level: backgroundFailure.failure.level === "error" ? "warn" : backgroundFailure.failure.level }} hide={["settings:project", "settings:resources"]} labels={{ "settings:network": "网络代理", "settings:dns": "网络代理" }}
                onTool={(name) => initializationTool(name, backgroundFailure.failure)} />
              : <div className="initialization-notice" role="status"><SafetyMessage message={backgroundFailure.error} /></div>)}
            </>}
            <div className="initialization-recovery">{canReselect && <button disabled={busy} onClick={() => setStep("system")}>{tr("查看或撤销原安装选择")}</button>}<button onClick={() => setStep("proxy")} disabled={busy}>{tr("网络代理")}</button>{!progress && checks.length > 0 && <button onClick={() => setDetails(true)}>{tr("检查结果")}</button>}</div>
          </>}
        </div>
        {error && <p className="initialization-notice" role="alert"><SafetyMessage message={error} /></p>}
        <footer className="initialization-actions">
          {step === "system" ? <span /> : <button className="text-button" disabled={busy} onClick={back}><ChevronLeft size={16} />{tr("上一步")}</button>}
          {step === "system" && <button className="primary" disabled={busy || !storage?.directory.trim() || choice === undefined || !validGuestChoice(choice) || Boolean(connectionError)} onClick={nextFromSystem}>{submitting && <LoaderCircle size={16} className="spin" />}{tr(proxyWorks ? "下一步：安装" : "下一步：配置代理")}</button>}
          {step === "proxy" && <button className="primary" disabled={busy || proxyDirty || !account?.guest_system && !pending && !validGuestChoice(choice) || needsProxySetup(null, status, proxy) || Boolean(connectionError)} onClick={install}>{submitting ? <LoaderCircle size={16} className="spin" /> : null}{tr("下一步：安装")}</button>}
          {step === "install" && showReady && !finishedCard && <button className="primary" disabled={busy || Boolean(connectionError)} aria-busy={entering} onClick={enter}>{entering && <LoaderCircle size={16} className="spin" />}{tr(entering ? "正在进入…" : "进入工作台")}</button>}
        </footer>
      </>}
      {(status || connectionError) && navigation && !busy && <div className="initialization-support"><button className="text-button" onClick={() => navigation.open()}>{tr("只连接 SSH 主机")}</button></div>}
    </section>
    {details && <Modal title={tr("最近一次检查结果")} onClose={() => setDetails(false)}><InitializationDetails status={status} /></Modal>}
    {dialog && <Modal title={dialog.title} onClose={() => settleDialog(false)} footer={<><button onClick={() => settleDialog(false)}>{tr("取消")}</button><button className="primary" onClick={() => settleDialog(true)}>{tr(dialog.confirm)}</button></>}><div className="modal-body"><p>{tr(dialog.body)}</p></div></Modal>}
  </InitializationFrame>;
}
