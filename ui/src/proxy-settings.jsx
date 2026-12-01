import { InlineSelect } from "./inline-select";
import React, { useEffect, useRef, useState } from "react";
import {
  ChevronDown,
  Download,
  Plus,
  Search,
  RefreshCw,
  Check,
  Activity,
  Server,
  Trash2,
  Pencil,
  LoaderCircle,
  Square,
  CircleHelp,
  ArrowRight,
  X,
  Route,
} from "lucide-react";
import { SquareCheck } from "lucide-react";
import { api } from "./api";
import { ActionButton, useAction, usePhase } from "./action-button";
import { SafetyMessage } from "./safety-message";
import { isLocalListener } from "./proxy-server.mjs";
import { groupNodesByRegion, regionLabel } from "./proxy-region.mjs";
import { measureNodes, noWorkingNode } from "./node-delays.mjs";
import { exitRegion, nearestFirst, pickRelay } from "./relay-pick.mjs";
import { ProxyYAMLInput } from "./proxy-yaml-input";
import { LocalConfigImport } from "./local-config-import";
import { FerryImport } from "./ferry-import.jsx";
import { ferryStoppedPartWay } from "./ferry-chain.mjs";
import { getClientContext } from "./client-context.mjs";
import { useWindowVisibility } from "./window-visibility";
import "./proxy.css";
import "./proxy-layout.css";
import { activeInterfaceLanguage, translate, useTranslation } from "./interface-language.mjs";
import { localizeBackendMessage } from "./backend-message.mjs";
import { usePrivacyMask } from "./privacy-mask.mjs";
import { isSourceFormDirty } from "./proxy-source-form.mjs";
import { FailureCard } from "./failure-card";
import { failureOf } from "./failure-text.mjs";
import { confirmRouteRemoved, enableClientHelloSplit, openSettingsSection, repairAfterRouteDropped, restartEnvironment, restoreFerry } from "./failure-flows.mjs";
import { StatusIcon } from "./status-icon";
import { ProxyRouteEditor } from "./proxy-route-editor";
import { groupRange, groupValid, hopsFromProxy, isGroup, routeBody, routeKey, toggleNode } from "./relay-group.mjs";
import { RouteText } from "./route-text";
import { choose, toChain, toSingle } from "./proxy-route.mjs";

const bytes = (v) => {
  const n = Math.max(0, Number(v) || 0);
  if (n < 1024) return `${n.toFixed(0)} B`;
  if (n < 1024 ** 2) return `${(n / 1024).toFixed(1)} KiB`;
  if (n < 1024 ** 3) return `${(n / 1024 ** 2).toFixed(1)} MiB`;
  return `${(n / 1024 ** 3).toFixed(2)} GiB`;
};
function usageLabel(raw) {
  const values = Object.fromEntries(
    (raw || "").split(";").map((v) => v.trim().split("=")),
  );
  const used = Number(values.upload || 0) + Number(values.download || 0);
  return [
    values.total ? `${bytes(used)} / ${bytes(values.total)}` : "",
    Number(values.expire) > 0
      ? translate("到期 {0}", new Date(Number(values.expire) * 1000).toLocaleDateString(activeInterfaceLanguage()))
      : "",
  ]
    .filter(Boolean)
    .join(" · ");
}
const emptyForm = {
  name: "",
  url: "",
  content: "",
  interval_hours: 24,
  // Subscriptions download over this computer's network unless 「经所选节点
  // 下载订阅」 is on (网络与代理 → 高级). Only the 「通过主机网络更新」 failure
  // tool sets this, to force this computer's network.
  host_download: false,
};
const emptyManual = {
  name: "",
  type: "socks5",
  server: "",
  port: "1080",
  username: "",
  password: "",
  sshAuth: "password",
  privateKey: "",
  passphrase: "",
  hostKey: "",
};
// In settings (onPending), the page commits through the settings submit bar
// and draws the current exit with renderExit(nodeName) above the tabs; in
// first run it keeps its own 应用代理 row.
export function ProxySettings({ status, onApplied, onConfirm, onDirty, onTool, onPending, renderExit, autoTimezone = false, initializing = false }) {
  const tr = useTranslation();
  const windowVisible = useWindowVisibility();
  const masked = usePrivacyMask();
  const [proxy, setProxy] = useState(null),
    [tab, setTab] = useState("nodes"),
    [search, setSearch] = useState(""),
    [source, setSource] = useState(""),
    [region, setRegion] = useState(""),
    [regionsExpanded, setRegionsExpanded] = useState(false),
    [regionsOverflow, setRegionsOverflow] = useState(false),
    [collapsedRegions, setCollapsedRegions] = useState({}),
    [form, setForm] = useState(null),
    [mode, setMode] = useState("url"),
    [error, setError] = useState(""),
    [failure, setFailure] = useState(null),
    [pending, setPending] = useState(""),
    [notice, setNotice] = useState(""),
    [delays, setDelays] = useState({}),
    [fastest, setFastest] = useState(""),
    [nodeEdit, setNodeEdit] = useState({ id: "", server: "", port: "" }),
    [connections, setConnections] = useState({ connections: [] }),
    [logs, setLogs] = useState([]),
    [port, setPort] = useState("17896"),
    [rates, setRates] = useState({ up: 0, down: 0 });
  const [manual, setManual] = useState(emptyManual);
  const [routeDraft, setRouteDraft] = useState(null);
  // The hop of a chain being chosen (proxy-route.mjs), -1 for none.
  const [activeHop, setActiveHop] = useState(-1);
  const editRoute = ({ route: next, active }) => { setRouteDraft(next); setActiveHop(active); };
  const tabChosen = useRef(false);
  const [relayPort, setRelayPort] = useState("");
  const [helpOpen, setHelpOpen] = useState(false);
  const [readingFile, setReadingFile] = useState(false);
  const routePhase = usePhase(), importPhase = usePhase();
  const alive = useRef(true),
    regionBarRef = useRef(null),
    mutating = useRef(false),
    delayReasons = useRef({}),
    // The fallback target that answered when the usual one timed out (#1125).
    delayTargets = useRef({}),
    loading = useRef(false),
    latest = useRef(null),
    appliedFailure = useRef(null),
    failedRefreshJob = useRef(""),
    measuring = useRef(false),
    portDirty = useRef(false);
  const reload = async () => {
    const failure = appliedFailure.current;
    const value = await api("/proxy");
    if (alive.current) {
      setProxy(value);
      if (!portDirty.current) setPort(String(value.port));
      if (failure && appliedFailure.current === failure && value.network_open) {
        setError((current) => current === failure.message ? "" : current);
        appliedFailure.current = null;
      }
    }
    return value;
  };
  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);
  useEffect(() => {
    if (!windowVisible) return;
    const tick = async () => {
      if (loading.current) return;
      loading.current = true;
      try {
        await reload();
      } catch (e) {
        if (alive.current) setError(e.message);
      } finally {
        loading.current = false;
      }
    };
    tick();
    const timer = setInterval(tick, 4000);
    return () => {
      clearInterval(timer);
    };
  }, [windowVisible]);
  useEffect(() => {
    if (!windowVisible || (tab !== "connections" && tab !== "diagnostics")) return;
    let cancelled = false;
    const tick = async () => {
      try {
        if (tab === "diagnostics") {
          const result = await api("/proxy/logs");
          if (!cancelled) setLogs(result.lines);
        } else {
          const result = await api("/proxy/connections"),
            now = Date.now();
          if (cancelled) return;
          if (latest.current) {
            const seconds = (now - latest.current.time) / 1000;
            if (seconds > 0)
              setRates({
                up: Math.max(
                  0,
                  (result.uploadTotal - latest.current.uploadTotal) / seconds,
                ),
                down: Math.max(
                  0,
                  (result.downloadTotal - latest.current.downloadTotal) /
                    seconds,
                ),
              });
          }
          latest.current = { ...result, time: now };
          setConnections(result);
        }
      } catch (e) {
        if (!cancelled) setError(e.message);
      }
    };
    tick();
    const timer = setInterval(tick, 3000);
    return () => {
      cancelled = true;
      clearInterval(timer);
      latest.current = null;
    };
  }, [tab, windowVisible]);
  const busy = Boolean(pending) || Boolean(status.job?.running);
  const mutate = async (action, input = {}) => {
    if (mutating.current) return false;
    mutating.current = true;
    appliedFailure.current = null;
    failedRefreshJob.current = "";
    setError("");
    setFailure(null);
    setNotice("");
    setPending(action);
    try {
      const job = await api(`/proxy/${action}`, input);
      let current;
      do {
        await new Promise((resolve) => setTimeout(resolve, 500));
        current = (await api("/status")).job;
        if (current.id !== job.id)
          throw new Error(tr("操作已被其他任务替代，请查看当前状态"));
      } while (current.running);
      portDirty.current = false;
      const updated = await reload();
      await onApplied();
      if (current.error) {
        if (current.settings_saved) {
          appliedFailure.current = { message: current.error };
        }
        failedRefreshJob.current = current.recovery === "proxy-route-removed" ? current.id : "";
        throw Object.assign(new Error(current.error), { failure: current.failure });
      }
      if (alive.current) {
        setForm(null);
        setManual(emptyManual);
        if (action === "route" || action === "select") setRouteDraft(null);
        const importedSource =
          action === "import"
            ? updated.sources.at(-1)
            : action === "refresh"
              ? updated.sources.find((source) => source.id === input.id)
              : null;
        // Imports report their counts; other actions show their result in
        // the summary and lists, so no "done" line lingers below (S4). A
        // confirmed update says the network is off only once it is.
        setNotice(
          importedSource && !input.confirm_refresh
            ? tr("已导入 {0} 个节点，跳过 {1} 个", importedSource.nodes.length, importedSource.skipped?.length || 0)
            : action === "refresh" && input.confirm_refresh && !updated.selected && !updated.network_open
              ? tr("订阅已更新，网络已断开")
              : "",
        );
        setDelays({});
        if (action === "import") { setTab("nodes"); setSearch(""); setSource(""); setRegion(""); }
        if (action === "import-local") { setTab("nodes"); setSearch(""); setSource(""); setRegion(""); setNotice(tr("配置已导入")); }
      }
      return true;
    } catch (e) {
      if (alive.current) { setError(e.message); setFailure(failureOf(e)); }
      return false;
    } finally {
      mutating.current = false;
      if (alive.current) setPending("");
    }
  };
  // An update without a node of the applied route (#1136) keeps the old
  // configuration unless the user accepts disconnecting: the second update
  // clears the whole route. A Ferry chain is then paired again from the
  // updated nodes; otherwise the network stays closed until a node is
  // applied. Cancel keeps the failure on the page.
  const refreshSource = async (input) => {
    if (await mutate("refresh", input)) return true;
    const jobID = failedRefreshJob.current;
    if (!jobID || !alive.current) return false;
    const { ferry, ok } = await confirmRouteRemoved(api, (options) =>
      onConfirm({ ...options, title: tr(options.title), body: tr(options.body), confirm: tr(options.confirm) }));
    if (!ok) return false;
    if (!(await mutate("refresh", { id: input.id, confirm_refresh: jobID }))) return false;
    try {
      if (ferry) {
        setPending("ferry-repair");
        // In the first-run wizard only the chain: the step does not start
        // the install (initializing).
        await repairAfterRouteDropped(api, true, {}, { recheck: !initializing });
        setNotice("");
        await reload();
        return true;
      }
    } catch (error) {
      if (alive.current) setError(localizeBackendMessage(error.message, tr));
    } finally {
      if (alive.current) setPending("");
    }
    if (alive.current) {
      setTab("nodes");
      setSearch("");
      setSource(input.id);
      setRegion("");
    }
    return true;
  };
  const applyRoute = async (nodeIDs) => {
    if (
      (!proxy.active && !needsMigration || Number(port) !== proxy.port) &&
      status.vm_running &&
      !(await onConfirm({
        title: "启用内置代理并重启环境？",
        body: "首次启用或修改代理端口需要重启，当前终端会结束。后续只切换节点会保留终端进程，但网络连接会重新建立。",
        confirm: "启用并重启",
      }))
    )
      return;
    routePhase.start();
    const ok = await mutate("route", { ...routeBody(nodeIDs), port: Number(port) });
    routePhase.finish(ok);
    if (ok) setActiveHop(-1);
    if (ok && followsZone() && status.vm_running) {
      try { await restartEnvironment(api); } catch (e) { if (alive.current) setError(e.message); return false; }
    }
    return ok;
  };
  const measure = async (ids) => {
    if (measuring.current) return;
    measuring.current = true;
    setPending("delay");
    setError("");
    try {
      // A small worker pool bounds probes without changing the selected group.
      let index = 0;
      const timings = {};
      if (ids.length > 1) setFastest("");
      await Promise.all(
        Array.from({ length: Math.min(4, ids.length) }, async () => {
          while (index < ids.length && alive.current) {
            const id = ids[index++];
            try {
              const result = await api("/proxy/delay", { node_id: id });
              delete delayReasons.current[id];
              delayTargets.current[id] = result.target;
              if (result.delay > 0) timings[id] = result.delay;
              if (alive.current)
                setDelays((old) => ({ ...old, [id]: `${result.delay} ms` }));
            } catch (e) {
              // The server separates unloaded nodes, timeouts and upstream
              // failures; keep its reason instead of a fixed guess.
              delayReasons.current[id] = e.message;
              if (alive.current)
                setDelays((old) => ({ ...old, [id]: "不可用 / 未载入" }));
            }
          }
        }),
      );
      // Offer the fastest node as a draft only; applying it stays explicit and
      // runs the usual exit and network checks.
      if (ids.length > 1 && alive.current) {
        const best = Object.entries(timings).sort((a, b) => a[1] - b[1])[0];
        setFastest(best ? best[0] : "");
      }
    } finally {
      measuring.current = false;
      if (alive.current) setPending("");
    }
  };
  const speedTest = useAction(measure);
  // The relay in front of the exit: the fastest working node of the other
  // sources in the exit's region (else anywhere), as a draft to apply.
  const repickRelay = async () => {
    if (measuring.current) return;
    const exitId = route.at(-1);
    const exitNode = allNodes.find((n) => n.id === exitId);
    if (!exitNode) return;
    const candidates = allNodes.filter((n) => !n.blocked_reason && n.id !== exitId && n.sourceID !== exitNode.sourceID);
    if (!candidates.length) { setError(tr("前置订阅没有可用节点")); return; }
    measuring.current = true;
    setPending("delay");
    setError("");
    setNotice("");
    try {
      const region = exitRegion({ name: exitNode.name });
      const ids = nearestFirst([region], candidates).map((n) => n.id).slice(0, 300);
      const { results } = await measureNodes(api, ids, {
        alive: () => alive.current,
        onResult: (result) => {
          if (result.delay > 0) {
            delete delayReasons.current[result.node_id];
            delayTargets.current[result.node_id] = result.target;
          } else delayReasons.current[result.node_id] = result.error;
          if (alive.current) setDelays((old) => ({ ...old, [result.node_id]: result.delay > 0 ? `${result.delay} ms` : "不可用 / 未载入" }));
        },
      });
      const pick = pickRelay({ region, candidates, results });
      if (!pick) { setError(noWorkingNode(results.length, ids.length)); return; }
      if (alive.current) {
        setRouteDraft([pick.node.id, exitId]);
        if (!pick.sameRegion) setNotice(pick.region ? tr("无同地区前置 · 就近：{0}", regionLabel(pick.region)) : tr("无同地区前置"));
      }
    } catch (e) {
      if (alive.current) setError(e.message);
    } finally {
      measuring.current = false;
      if (alive.current) setPending("");
    }
  };
  // hostDownload: the 「通过主机网络更新」 tool's retry over this computer's
  // network. It is passed in, not set on the form first: the form state would
  // change only after this call, and would then carry it to the next import.
  const submit = async ({ hostDownload = false, viaNode = false } = {}) => {
    let value = {
      id: form.id || "",
      // Pasted node data has no file name to borrow; an empty name used to
      // leave "导入并验证" disabled with no visible reason (#410).
      name: form.name.trim() || (mode === "file" && !form.id ? tr("本地导入") : form.name),
      url: form.url,
      content: form.content,
      interval_hours: form.interval_hours,
      host_download: hostDownload === true || form.host_download,
      via_node: viaNode === true,
    };
    if (mode === "manual" && !form.id) {
      if (!manualValid) return;
      const node = {
        name: manual.name.trim(),
        type: manual.type,
        server: manual.server.trim(),
        port: Number(manual.port),
        username: manual.username.trim(),
      };
      if (manual.type === "ssh" && manual.sshAuth === "private-key") {
        node["private-key"] = manual.privateKey;
        if (manual.passphrase) node["private-key-passphrase"] = manual.passphrase;
      } else {
        node.password = manual.password;
      }
      if (manual.type === "ssh" && manual.hostKey.trim())
        node["host-key"] = manual.hostKey.split(/\r?\n/).map((key) => key.trim()).filter(Boolean);
      value = {
        ...form,
        name: form.name || node.name,
        url: "",
        content: JSON.stringify({ proxies: [node] }),
        interval_hours: 0,
      };
    }
    importPhase.start();
    if (form.id && !form.remote && form.content.trim()) {
      // A local source is updated in place from new YAML; node IDs, the
      // selection and exit rules follow unchanged node names (#507).
      const id = form.id, content = form.content;
      importPhase.finish(await mutate("edit", value) && await refreshSource({ id, content }));
      return;
    }
    importPhase.finish(await mutate(form.id ? "edit" : "import", value));
  };
  const editNodeAddress = () => {
    const port = Number(nodeEdit.port);
    if (!nodeEdit.id || !nodeEdit.server.trim() || !Number.isInteger(port) || port < 1 || port > 65535) return;
    mutate("edit-node", { id: form.id, node_id: nodeEdit.id, server: nodeEdit.server.trim(), server_port: port });
  };
  const savedRoute = hopsFromProxy(proxy) || (proxy?.route?.length
    ? proxy.route
    : proxy?.selected
      ? [proxy.selected]
      : [""]);
  const route = routeDraft ?? savedRoute;
  const routeChanged = routeKey(route) !== routeKey(savedRoute);
  const manualSSH = manual.type === "ssh";
  const localListener = isLocalListener(manual.server);
  const manualValid = Boolean(
    manual.name.trim() && manual.server.trim() && !localListener &&
    Number.isInteger(Number(manual.port)) && Number(manual.port) > 0 && Number(manual.port) <= 65535 &&
    (!manualSSH || manual.username.trim() &&
      (manual.sshAuth === "password" ? manual.password : manual.privateKey.includes("PRIVATE KEY"))),
  );
  // Only a form with changes of its own holds setup back (upstream #915).
  const sourceDirty = initializing && isSourceFormDirty(form, mode, manual, proxy?.sources || [], nodeEdit);
  useEffect(() => {
    onDirty?.(routeChanged || sourceDirty);
    return () => onDirty?.(false);
  }, [onDirty, routeChanged, sourceDirty]);
  useEffect(() => {
    const el = regionBarRef.current;
    if (!el) { setRegionsOverflow(false); return; }
    const measureOverflow = () => setRegionsOverflow(el.scrollHeight > 68);
    measureOverflow();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measureOverflow);
    observer.observe(el);
    return () => observer.disconnect();
  }, [tab, proxy, search, source]);
  // A new exit in another country with 跟随出口时区: the zone follows after a
  // restart, so the button reads 应用并重启 and the bar says so.
  const followsZone = () => {
    if (!autoTimezone || !proxy) return false;
    const nodes = proxy.sources.flatMap((s) => s.nodes);
    const before = nodes.find((n) => n.id === savedRoute.at(-1)), after = nodes.find((n) => n.id === route.at(-1));
    return Boolean(after && exitRegion(after) && exitRegion(after) !== exitRegion(before));
  };
  // The settings submit bar commits the node or chain (settings.jsx).
  const applyRef = useRef(null);
  applyRef.current = () => applyRoute(route);
  useEffect(() => {
    if (!onPending) return;
    if (!proxy || !routeChanged) { onPending(null); return; }
    const nodes = proxy.sources.flatMap((s) => s.nodes);
    const name = (id) => isGroup(id) ? tr("自动（{0}）", groupRange(id, proxy.sources, tr)) : nodes.find((n) => n.id === id)?.name || tr("待选择");
    const follows = followsZone();
    const summary = (route.length > 1 ? tr("链式代理 {0}", route.map(name).join(" → ")) : tr("出口 {0}", name(route[0])))
      + (follows ? " · " + tr("时区跟随新出口") : "");
    const listed = proxy.sources.flatMap((s) => s.nodes.map((n) => ({ ...n, sourceID: s.id })));
    const ready = route.every((id, index) => isGroup(id) ? index < route.length - 1 && groupValid(id, route, listed) : nodes.some((n) => n.id === id && !n.blocked_reason)) && new Set(route).size === route.length;
    const enabling = status.vm_running && (!proxy.active || Number(port) !== proxy.port);
    onPending({ summary, ready, restart: Boolean(status.vm_running && follows) || enabling, apply: () => applyRef.current(), undo: () => editRoute({ route: savedRoute, active: -1 }) });
  }, [onPending, proxy, routeChanged, routeKey(route), autoTimezone, status.vm_running, port]);
  useEffect(() => () => onPending?.(null), [onPending]);
  // The tab to open: 节点 with nodes, else 外部导入 (local) or 订阅. In the
  // first-run wizard after a 从 Ferry 配置 that stopped part way (its relay
  // subscription imported, the route not at a Ferry exit), 外部导入: the Ferry
  // card carries it on (user's call, 2026-11-30).
  const [ferryResume, setFerryResume] = useState(false);
  const tabClicked = useRef(false);
  useEffect(() => {
    if (!proxy || tabChosen.current) return;
    tabChosen.current = true;
    if (!proxy.sources.some((s) => s.nodes.length)) setTab(getClientContext().mode === "local" ? "import" : "sources");
    if (!initializing) return;
    api("/ferry").then((known) => {
      if (!alive.current || tabClicked.current || !ferryStoppedPartWay(proxy, known?.source)) return;
      setTab("import");
      setFerryResume(true);
    }, () => {});
  }, [proxy]);
  if (!proxy)
    return <div className="proxy-loading" role={error ? "alert" : "status"}>{error || tr("正在读取代理配置…")}</div>;
  const allNodes = proxy.sources.flatMap((s) =>
    s.nodes.map((n) => ({ ...n, source: s.name, sourceID: s.id })),
  );
  const selected = allNodes.find((n) => n.id === proxy.selected);
  const usableNodes = allNodes.filter((node) => !node.blocked_reason);
  // A local relay (#595) is only the first hop of a chain, never the exit.
  const relayHop = (id, index, length) =>
    !allNodes.find((n) => n.id === id)?.relay || (index === 0 && length > 1);
  const needsMigration = allNodes.some((node) => node.blocked_reason && savedRoute.includes(node.id));
  // The current exit card's name: the exit, or the whole chain.
  const exitLabel = savedRoute.length > 1 ? savedRoute.map((id) => isGroup(id) ? tr("自动（{0}）", groupRange(id, proxy.sources, tr)) : allNodes.find((n) => n.id === id)?.name || "").filter(Boolean).join(" → ") : selected?.name || "";
  const active = proxy.active && !needsMigration;
  const routeValid =
    route.every((id, index) => isGroup(id) ? index < route.length - 1 && groupValid(id, route, allNodes) : usableNodes.some((n) => n.id === id) && relayHop(id, index, route.length)) &&
    new Set(route).size === route.length;
  const routeName = (id) => allNodes.find((n) => n.id === id)?.name || tr("待选择");
  // The group being filled from the list (自选节点), when its row is chosen.
  const poolHop = activeHop >= 0 && isGroup(route[activeHop]) && route[activeHop].mode === "nodes" ? route[activeHop] : null;
  // Each saved group's node in use, while the chain is as saved.
  const groupCurrent = routeChanged ? [] : (proxy.route_hops || []).map((hop) => hop?.active_node_id ? routeName(hop.active_node_id) : "");
  const updateHop = (index, id) =>
    setRouteDraft(route.map((current, i) => (i === index ? id : current)));
  const baseNodes = allNodes.filter(
    (n) =>
      (!source || n.sourceID === source) &&
      `${n.name} ${n.source} ${n.type}`
        .toLowerCase()
        .includes(search.toLowerCase()),
  );
  const regionGroups = groupNodesByRegion(baseNodes);
  const activeRegion = region && regionGroups.some((g) => g.code === region) ? region : "";
  const nodes = activeRegion
    ? regionGroups.find((g) => g.code === activeRegion)?.nodes || []
    : baseNodes;
  const showRegionBar = regionGroups.length > 1;
  const showGroupedList = !activeRegion && regionGroups.length > 1;
  const measurable = nodes.filter((node) => !node.blocked_reason);
  // A node row: the list is where a node is chosen (single) or put into the
  // hop being chosen (chain). The circle and the tag show its state: 当前出口
  // / 当前前置 when applied, 待应用 when chosen.
  const pickNode = (id) => {
    if (poolHop) return setRouteDraft(route.map((hop, index) => (index === activeHop ? toggleNode(hop, id) : hop)));
    if (route.length === 1 && id === savedRoute.at(-1) && savedRoute.length === 1) return editRoute({ route: savedRoute, active: -1 });
    editRoute(choose(route, activeHop, id));
  };
  const nodeState = (n) => {
    if (n.blocked_reason) return { icon: "idle" };
    const at = route.indexOf(n.id), applied = active && savedRoute.indexOf(n.id);
    if (routeChanged && at >= 0) {
      const role = route.length > 1 ? (at === route.length - 1 ? tr("出口") : tr("前置")) : "";
      return { icon: "selected", tag: role ? tr("{0} · 待应用", role) : tr("待应用"), kind: "pending" };
    }
    if (active && applied >= 0) return { icon: "done", tag: applied === savedRoute.length - 1 ? tr("当前出口") : tr("当前前置"), kind: "current" };
    return { icon: "idle" };
  };
  const exitSlot = route.length === 1 || activeHop === route.length - 1 || (activeHop < 0 && !route.at(-1));
  const renderNodeRow = (n) => {
    const state = nodeState(n);
    const inPool = poolHop ? poolHop.relay.node_ids.includes(n.id) : false;
    const fixedHop = Boolean(poolHop) && route.includes(n.id);
    return (
      <div
        className={`proxy-node ${state.icon === "selected" ? "selected" : ""}`}
        key={n.id}
      >
        <button
          className="proxy-node-choice"
          disabled={busy || Boolean(n.blocked_reason) || (poolHop ? fixedHop || n.relay : n.relay && exitSlot) || !proxy.core_available}
          title={
            n.blocked_reason
              ? localizeBackendMessage(n.blocked_reason, tr)
              : n.relay && exitSlot ? tr("本机中转只能作前置") : undefined
          }
          onClick={() => pickNode(n.id)}
          aria-pressed={poolHop ? inPool : state.icon === "selected" || state.icon === "done"}
          aria-label={poolHop ? tr("中转组节点 {0}", n.name) : tr("选择节点 {0}", (n.name))}
        >
          {poolHop ? (inPool ? <SquareCheck size={18} className="proxy-node-pool" aria-hidden="true" /> : <Square size={18} className="proxy-node-pool is-off" aria-hidden="true" />)
            : <StatusIcon state={state.icon} size={18} className="proxy-node-state" />}
          <span>
            <strong>{n.blocked_reason ? tr("{0}（需迁移）", n.name) : n.name}</strong>
            <small>
              {n.source} · {n.type.toUpperCase()}
            </small>
          </span>
        </button>
        {state.tag ? <span className={`proxy-node-role ${state.kind}`}>{state.tag}</span>
          : n.relay && <span className="proxy-node-role">{tr("本机中转")}</span>}
        <span className="proxy-delay" title={n.blocked_reason ? undefined : (delayReasons.current[n.id] ? localizeBackendMessage(delayReasons.current[n.id], tr) : delayTargets.current[n.id] || undefined)}>
          {!n.blocked_reason && (delays[n.id] ? tr(delays[n.id]) : tr("未测速"))}
        </span>
        <button
          aria-label={tr("测速 {0}", (n.name))}
          title={tr("检测此节点到 www.gstatic.com 的 HTTP 往返延迟，通常不含建连开销，不代表网页首开耗时")}
          disabled={busy || !proxy.running || Boolean(n.blocked_reason)}
          onClick={() => measure([n.id])}
        >
          <Activity size={14} />
        </button>
      </div>
    );
  };
  // The failure card's tools in place: each redoes the action on this page
  // and carries it through (the job checks the network after a node).
  // Each is done once, here: the page's onTool (the wizard's, the
  // workbench's) would do it a second time, and the wizard would go on to
  // install from the 网络代理 step (cage-4d, 2026-11-30).
  const proxyTool = async (name) => {
    if (name === "reapply") {
      if (!(await mutate("route", { ...routeBody(savedRoute), port: proxy.port }))) throw new Error("reapply");
      return;
    }
    if ((name === "refresh" || name === "refresh-host" || name === "refresh-node") && failure?.target) {
      if (!(await refreshSource({ id: failure.target, host_download: name === "refresh-host", via_node: name === "refresh-node" }))) throw new Error("refresh");
      return;
    }
    // An import that failed has no source yet: the form is imported again.
    if (name === "refresh" && !failure?.target && form) return submit({});
    if (name === "refresh-host" && !failure?.target && form) return submit({ hostDownload: true });
    if (name === "refresh-node" && !failure?.target && form) return submit({ viaNode: true });
    if (name === "split-retry") { await enableClientHelloSplit(api); return reload(); }
    if (name === "ferry-restore") { await restoreFerry(api); return reload(); }
    if (name === "settings:dns") return openSettingsSection("dns");
    if (onTool) return onTool(name);
    throw new Error(name);
  };
  const failureBlock = (className) => error && (failure
    ? <FailureCard compact failure={failure} hide={["settings:network"]} onTool={proxyTool} />
    : <div role="alert" className={className}><SafetyMessage message={error} /></div>);
  const openImport = (importMode) => {
    setTab("sources");
    setForm({ ...emptyForm });
    setMode(importMode);
    setManual(emptyManual);
  };
  return (
    <div className="proxy-manager">
      {renderExit && !needsMigration && renderExit(exitLabel)}
      {helpOpen && (
        <section
          id="proxy-help"
          className="proxy-help"
          aria-labelledby="proxy-help-title"
        >
          <h4 id="proxy-help-title">{tr("代理使用说明")}</h4>
          <p className="proxy-help-intro">
            {tr("自带代理核心，无需另外安装 Clash。请先准备你已有的代理订阅或节点信息，Cage lite 不提供代理节点。")}
          </p>
          <ol className="proxy-help-steps">
            <li>
              <strong>{tr("导入你的代理")}</strong>
              <p>{tr("打开「订阅」→「添加订阅」，填写订阅名称，再选择一种方式：")}</p>
              <ul>
                <li>
                  <strong>{tr("订阅链接：")}</strong>{tr("从代理服务商处复制 Clash/Mihomo 格式的 HTTPS 订阅地址，粘贴后点击「导入并验证」。订阅默认经电脑本机网络直接下载。")}
                </li>
                <li>
                  <strong>{tr("节点配置")}</strong> · {tr("粘贴 v2rayN 导出的节点分享链接（每行一个），或导入 Clash/Mihomo YAML。")}
                </li>
                <li>
                  <strong>{tr("手动节点：")}</strong>{tr("支持 HTTP CONNECT、SOCKS5 和 SSH。填写节点名称、服务器地址、端口及认证信息；SSH 可选择密码或私钥认证，再点击「导入并验证」。")}
                </li>
              </ul>
            </li>
            <li>
              <strong>{tr("选择节点并启用")}</strong>
              <p>
                {tr("导入完成后切到「节点」，选择最终出口，再点击「应用代理」。住宅代理无法从国内连接时，选择「链式代理」，在它前面添加可连接的中转节点；节点可以来自不同订阅。首次启用时若环境正在运行，需要重启；后续切换只重建网络连接。")}
              </p>
            </li>
            <li>
              <strong>{tr("确认可以联网")}</strong>
              <p>
                {initializing ? tr("点击“开始安装”，等待环境安装和网络检查完成。以初始化界面的检查结果为准；") : tr("回到工作台启动环境，等待网络检查通过。以工作台的联网状态为准；")}{tr("「测速」只检测节点延迟。Cage lite 内的浏览器、终端和开发工具会共用所选节点，无需分别配置代理。")}
              </p>
            </li>
          </ol>
          <div className="proxy-help-notes">
            <strong>{tr("导入失败或无法联网？")}</strong>
            <p>
              {tr("确认复制的是订阅地址，而非服务商登录页或管理页。可导入 Clash/Mihomo YAML、分享链接列表或其 Base64 编码；暂不支持只引用远程节点列表的配置。无法识别的节点会列在跳过原因中。")}
            </p>
            <p>
              {tr("订阅下载失败时，可检查主机是否能访问订阅地址，或改用本地 YAML。节点不可用时，换一个节点并查看「诊断」；更换节点后仍需通过出口 IP 和地区检查。")}
            </p>
          </div>
        </section>
      )}
      {(!renderExit || needsMigration) && <div className="proxy-summary">
        <Server size={22} />
        <div>
          <strong>
            {needsMigration ? tr("代理链需要迁移") : selected ? (savedRoute.length > 1 ? tr("最终出口 · {0}", selected.name) : tr("出口 · {0}", selected.name)) : tr("尚未配置代理节点")}
          </strong>
          {needsMigration ? (
            <span className="proxy-current-route"><RouteText text={savedRoute.map(routeName).join(" → ")} /></span>
          ) : savedRoute.length > 1 && (
            <span className="proxy-current-route">
              <RouteText text={tr("当前链路：{0}", savedRoute.map(routeName).join(" → "))} />
            </span>
          )}
          <span>
            {needsMigration
              ? tr("旧配置使用本机代理端口。请导入原代理链中的节点，再按原顺序应用。")
              : active
              ? proxy.running
                ? tr("核心运行中")
                : tr("核心未就绪")
              : tr("尚未应用")}{" "}
            {!needsMigration && "· " + tr("端口 {0}", proxy.port)}
          </span>
        </div>
        {needsMigration ? (
          (tab !== "sources" || !form) && <button type="button" disabled={busy} onClick={() => openImport("file")}>{tr("导入节点")}</button>
        ) : proxy.state_label && <span className={`proxy-badge ${proxy.network_open ? "online" : ""}`}>
          {tr(proxy.state_label)}
        </span>}
      </div>}
      {!renderExit && active && status.location && !masked && (
        <p className="field-help">
          {tr("最近检查出口：{0}", `${status.location.ip} · ${status.location.country} ${status.location.city}`.trim())}
        </p>
      )}
      {!proxy.core_available && (
        <div role="alert" className="error-message">
          {tr("安装包缺少随附代理核心，请重新构建或安装完整 Cage lite 应用。")}
        </div>
      )}
      <div className="proxy-tab-row">
        <div role="tablist" aria-label={tr("代理管理")} className="proxy-tabs">
          {[
            ["import", "外部导入"],
            ["sources", "订阅"],
            ["nodes", "节点"],
            ["connections", "连接"],
            ["diagnostics", "诊断"],
          ].map(([id, label]) => (
            <button
              key={id}
              role="tab"
              aria-selected={tab === id}
              onClick={() => { tabChosen.current = true; tabClicked.current = true; setTab(id); }}
            >
              {tr(label)}
            </button>
          ))}
        </div>
        <button
          type="button"
          className="icon-button proxy-help-toggle"
          aria-label={tr("代理使用说明")}
          title={helpOpen ? tr("收起代理使用说明") : tr("查看代理使用说明")}
          aria-expanded={helpOpen}
          aria-controls="proxy-help"
          onClick={() => setHelpOpen((open) => !open)}
        >
          <CircleHelp size={17} aria-hidden="true" />
        </button>
      </div>
      {tab === "import" && (
        <div className="proxy-import-tab">
          {getClientContext().mode === "local" && <LocalConfigImport busy={busy} onImport={id => mutate("import-local", { id })} />}
          <FerryImport proxy={proxy} busy={busy} resume={ferryResume} revokedAt={status.ferry_revoked} onChanged={async () => { await reload(); await onApplied?.(); setTab("nodes"); }} />
        </div>
      )}
      {tab === "nodes" && (
        <>
          {allNodes.length > 0 && (
            <section
              className="proxy-route"
              aria-label={tr("连接方式")}
            >
              <div className="proxy-route-heading">
                <div
                  className="proxy-route-mode"
                  role="group"
                  aria-label={tr("连接方式")}
                >
                  <button
                    type="button"
                    aria-pressed={route.length === 1}
                    disabled={busy}
                    onClick={() => editRoute(toSingle(route.filter((hop) => !isGroup(hop))))}
                  >
                    {tr("单节点")}
                  </button>
                  <button
                    type="button"
                    aria-pressed={route.length > 1}
                    disabled={busy}
                    onClick={() => editRoute(toChain(route))}
                  >
                    {tr("链式代理")}
                  </button>
                </div>
                {route.length === 2 && Boolean(route[1]) && !isGroup(route[0]) && (
                  <button
                    type="button"
                    className="proxy-route-add"
                    disabled={busy || !proxy.running}
                    title={tr("测速后选出口所在地区最快的节点作前置")}
                    onClick={repickRelay}
                  >
                    <RefreshCw size={14} />
                    {tr("重新选择前置")}
                  </button>
                )}
              </div>
              {route.length > 1 && (
                <ProxyRouteEditor
                  route={route}
                  active={activeHop}
                  nameOf={routeName}
                  disabled={busy}
                  addable={route.length < usableNodes.length}
                  sources={proxy.sources}
                  current={groupCurrent}
                  onChange={editRoute}
                />
              )}
              {!onPending && <div className="proxy-route-actions">
                <span aria-live="polite">
                  {routeChanged
                    ? tr("有未应用的代理修改")
                    : active
                      ? tr("当前配置已应用")
                      : tr("尚未应用")}
                </span>
                <div>
                  {routeDraft !== null && (
                    <button
                      type="button"
                      disabled={busy}
                      onClick={() => editRoute({ route: savedRoute, active: -1 })}
                    >
                      {tr("撤销修改")}
                    </button>
                  )}
                  <ActionButton
                    className={routeChanged || !active || routePhase.phase !== "idle" ? "primary" : ""}
                    phase={routePhase.phase}
                    busyLabel={tr("应用中")}
                    disabled={busy || !proxy.core_available || !routeValid}
                    onClick={() => applyRoute(route)}
                  >
                    {routeChanged || !active ? tr("应用代理") : tr("重新应用")}
                  </ActionButton>
                </div>
              </div>}
              {proxy.route_error && !needsMigration && (
                <p role="alert" className="proxy-source-error">
                  <SafetyMessage message={proxy.route_error} />
                </p>
              )}
              {failureBlock("error-message")}
            </section>
          )}
          {allNodes.length > 0 && (
            <div className="proxy-node-heading">
              <h4>{tr("节点")}</h4>
              <button
                type="button"
                disabled={busy}
                onClick={() => openImport("url")}
              >
                <Plus size={14} />
                {tr("添加订阅")}
              </button>
            </div>
          )}
          <div className="proxy-toolbar">
            <div className="proxy-search">
              <Search size={15} aria-hidden="true" />
              <input
                className="proxy-search-input"
                aria-label={tr("搜索节点")}
                value={search}
                onChange={(e) => setSearch(e.target.value)}
                placeholder={tr("搜索节点、订阅或协议")}
              />
            </div>
            {/* Floats over the list: opening it does not push the page down. */}
            <InlineSelect
              aria-label={tr("订阅")}
              value={source}
              onValueChange={(next) => setSource(next)}
            >
              <option value="">{tr("全部订阅")}</option>
              {proxy.sources.map((s) => (
                <option key={s.id} value={s.id}>
                  {s.name}
                </option>
              ))}
            </InlineSelect>
            <ActionButton
              phase={speedTest.phase}
              busyLabel={tr("测速中")}
              disabled={busy || !proxy.running || !measurable.length}
              title={tr("检测 HTTP 往返延迟，通常不含建连开销，不代表网页首开耗时")}
              onClick={() => speedTest.run(measurable.map((n) => n.id))}
            >
              {tr("测速")}
            </ActionButton>
            {fastest && fastest !== route.at(-1) && allNodes.some((n) => n.id === fastest) && (
              <button
                disabled={busy}
                title={tr("把测速最快的节点设为待应用的出口；点击「应用代理」后才会切换并重新检查网络")}
                onClick={() => setRouteDraft([fastest])}
              >
                {tr("选用最快：{0}", routeName(fastest))}
              </button>
            )}
          </div>
          {showRegionBar && (
            <div className="proxy-region-panel">
              <div
                ref={regionBarRef}
                className={`proxy-region-bar ${regionsExpanded ? "expanded" : "clamped"}`}
                role="group"
                aria-label={tr("节点")}
              >
                <button
                  type="button"
                  className="proxy-region-chip"
                  aria-pressed={!activeRegion}
                  onClick={() => setRegion("")}
                >
                  <span>{tr("全部")}</span>
                  <small>{baseNodes.length}</small>
                </button>
                {regionGroups.map((group) => (
                  <button
                    type="button"
                    key={group.code}
                    className="proxy-region-chip"
                    aria-pressed={activeRegion === group.code}
                    onClick={() => setRegion((current) => current === group.code ? "" : group.code)}
                  >
                    {group.flag && <span className="proxy-region-flag" aria-hidden="true">{group.flag}</span>}
                    <span>{group.label}</span>
                    <small>{group.nodes.length}</small>
                  </button>
                ))}
              </div>
              {regionsOverflow && (
                <button
                  type="button"
                  className="text-button proxy-region-toggle"
                  aria-expanded={regionsExpanded}
                  onClick={() => setRegionsExpanded((expanded) => !expanded)}
                >
                  <span>{regionsExpanded ? tr("收起显示") : tr("展开显示")}</span>
                  <ChevronDown size={14} className={regionsExpanded ? "rotated" : ""} />
                </button>
              )}
            </div>
          )}
          {!allNodes.length ? (
            <div className="proxy-empty">
              <Download size={26} />
              <strong>{tr("添加第一份订阅")}</strong>
              <button
                onClick={() => openImport("file")}
              >
                <Plus size={15} />
                {tr("导入节点")}
              </button>
            </div>
          ) : (
            <div className="proxy-node-list">
              {showGroupedList ? (
                regionGroups.map((group) => {
                  const collapsed = Boolean(collapsedRegions[group.code]);
                  return (
                    <div className="proxy-region-group" key={group.code}>
                      <button
                        type="button"
                        className="proxy-region-group-header"
                        aria-expanded={!collapsed}
                        onClick={() =>
                          setCollapsedRegions((prev) => ({
                            ...prev,
                            [group.code]: !prev[group.code],
                          }))
                        }
                      >
                        {group.flag && <span className="proxy-region-flag" aria-hidden="true">{group.flag}</span>}
                        <strong>{group.label}</strong>
                        <span className="proxy-region-count">{group.nodes.length}</span>
                        <ChevronDown size={14} className={`proxy-region-chevron ${collapsed ? "collapsed" : ""}`} />
                      </button>
                      {!collapsed && group.nodes.map(renderNodeRow)}
                    </div>
                  );
                })
              ) : (
                nodes.map(renderNodeRow)
              )}
              {!nodes.length && (
                <p className="field-help">{tr("没有符合搜索条件的节点。")}</p>
              )}
            </div>
          )}
        </>
      )}
      {tab === "sources" && (
        <>
          <div className="proxy-toolbar">
            <span>
              {tr("{0} 个订阅 · {1} 个节点", proxy.sources.length, allNodes.length)}
            </span>
            <button
              disabled={busy}
              onClick={() => {
                setForm({ ...emptyForm });
                setMode("url");
              }}
            >
              <Plus size={14} />
              {tr("添加订阅")}
            </button>
          </div>
          {proxy.sources.map((s) => (
            <div className="proxy-source" key={s.id}>
              <div>
                <strong>{s.name}</strong>
                <small>
                  {s.remote ? s.host : tr("本地导入")} · {tr("{0} 个节点", s.nodes.length)} ·{" "}
                  {s.interval_hours && s.remote
                    ? tr("每 {0} 小时更新", (s.interval_hours))
                    : tr("手动更新")}
                </small>
                <small>
                  {Number.isFinite(new Date(s.updated_at).getTime()) && tr("更新于 {0}", new Date(s.updated_at).toLocaleString(activeInterfaceLanguage()))}
                  {usageLabel(s.usage) && ` · ${usageLabel(s.usage)}`}
                </small>
                {s.error && (failureOf(s.error)
                  ? <FailureCard compact failure={failureOf(s.error)} />
                  : <span className="proxy-source-error">{localizeBackendMessage(s.error, tr)}</span>)}
                {s.skipped?.length > 0 && (
                  <details className="proxy-source-skipped">
                    <summary>
                      {tr("已导入 {0} 个节点，跳过 {1} 个 · 查看原因", s.nodes.length, s.skipped.length)}
                    </summary>
                    <ul>
                      {s.skipped.map((issue) => (
                        <li key={issue.index}>
                          {tr("第 {0} 个节点", issue.index)}
                          {issue.name && `「${issue.name}」`}
                          {issue.type && `（${issue.type}）`}：{localizeBackendMessage(issue.reason, tr)}
                        </li>
                      ))}
                    </ul>
                  </details>
                )}
              </div>
              <div className="proxy-source-actions">
                {s.remote && (
                  <button
                    disabled={busy}
                    aria-label={tr("更新 {0}", (s.name))}
                    onClick={() =>
                      refreshSource({ id: s.id })
                    }
                  >
                    <RefreshCw size={14} />
                  </button>
                )}
                <button
                  disabled={busy}
                  aria-label={tr("编辑 {0}", (s.name))}
                  onClick={() => {
                    setForm({
                      ...emptyForm,
                      id: s.id,
                      name: s.name,
                      interval_hours: s.interval_hours,
                      remote: s.remote,
                    });
                    const first = !s.remote && s.nodes[0];
                    setNodeEdit(first ? { id: first.id, server: String(first.server ?? ""), port: String(first.port ?? "") } : { id: "", server: "", port: "" });
                    setMode("url");
                  }}
                >
                  <Pencil size={14} />
                </button>
                <button
                  disabled={busy}
                  aria-label={tr("删除 {0}", (s.name))}
                  onClick={async () => {
                    if (
                      await onConfirm({
                        title: tr("删除订阅“{0}”？", s.name),
                        body: s.nodes.some((n) => n.id === proxy.selected)
                          ? tr("当前出口在此订阅中，删除后保持离线，直到选择其他节点。")
                          : tr("此订阅的节点会一起移除。"),
                        confirm: "删除订阅",
                      })
                    )
                      mutate("delete", { id: s.id });
                  }}
                >
                  <Trash2 size={14} />
                </button>
              </div>
            </div>
          ))}
          <section className="proxy-relays" aria-labelledby="proxy-relays-title">
            <h4 id="proxy-relays-title">{tr("本机中转")}</h4>
            {(proxy.local_relays || []).map((value) => (
              <div className="proxy-relay" key={value}>
                <code>127.0.0.1:{value}</code>
                <button
                  className="icon-button"
                  type="button"
                  disabled={busy}
                  aria-label={tr("撤销 {0}", `127.0.0.1:${value}`)}
                  title={tr("撤销 {0}", `127.0.0.1:${value}`)}
                  onClick={() => mutate("local-relay", { port: value, allow: false })}
                >
                  <X size={14} />
                </button>
              </div>
            ))}
            <form
              className="proxy-relay-add"
              onSubmit={async (e) => {
                e.preventDefault();
                const value = Number(relayPort);
                if (
                  await onConfirm({
                    title: tr("允许 127.0.0.1:{0} 作为中转？", value),
                    body: tr("此端口上的程序可以看到和阻断经它转发的连接。"),
                    confirm: "允许",
                  }) &&
                  await mutate("local-relay", { port: value, allow: true })
                )
                  setRelayPort("");
              }}
            >
              <span>127.0.0.1:</span>
              <input
                inputMode="numeric"
                aria-label={tr("本机端口")}
                placeholder="7890"
                value={relayPort}
                onChange={(e) => setRelayPort(e.target.value.replace(/\D/g, "").slice(0, 5))}
              />
              <button
                type="submit"
                disabled={busy || !(Number(relayPort) >= 1 && Number(relayPort) <= 65535) || Number(relayPort) === proxy.port || (proxy.local_relays || []).includes(Number(relayPort))}
              >
                {tr("允许")}
              </button>
            </form>
          </section>
          {form && (
            <div className="proxy-import">
              <h4>{form.id ? tr("编辑订阅") : tr("添加订阅")}</h4>
              {!form.id && (
                <div className="proxy-tabs">
                  {[
                    ["url", "订阅链接"],
                    ["file", "节点配置"],
                    ["manual", "手动节点"],
                  ].map(([id, label]) => (
                    <button
                      key={id}
                      className={mode === id ? "selected" : ""}
                      onClick={() => {
                        setMode(id);
                        setForm((old) => ({ ...old, content: "", url: "" }));
                      }}
                    >
                      {tr(label)}
                    </button>
                  ))}
                </div>
              )}
              <label>
                {tr("订阅名称")}
                <input
                  autoFocus
                  value={form.name}
                  maxLength={100}
                  onChange={(e) => setForm({ ...form, name: e.target.value })}
                  placeholder={tr("例如：日常代理")}
                />
              </label>
              {mode === "url" && (!form.id || form.remote) && (
                <>
                  <label>
                    {form.id ? tr("新订阅链接（留空保留）") : tr("订阅链接")}
                    <input
                      value={form.url}
                      type="url"
                      autoComplete="off"
                      onChange={(e) =>
                        setForm({ ...form, url: e.target.value })
                      }
                      placeholder="https://…"
                    />
                  </label>
                  <label>
                    {tr("自动更新间隔")}
                    <InlineSelect
                      inline
                      aria-label={tr("自动更新间隔")}
                      value={form.interval_hours}
                      onValueChange={(next) =>
                        setForm({
                          ...form,
                          interval_hours: Number(next),
                        })
                      }
                    >
                      {[
                        [0, "仅手动更新"],
                        [1, "每小时"],
                        [6, "每 6 小时"],
                        [24, "每天"],
                        [168, "每周"],
                      ].map(([v, label]) => (
                        <option value={v} key={v}>
                          {tr(label)}
                        </option>
                      ))}
                    </InlineSelect>
                  </label>
                </>
              )}
              {form.id && !form.remote && (() => {
                const source = proxy.sources.find((src) => src.id === form.id);
                const nodesOfSource = source?.nodes ?? [];
                return (
                  <>
                    <div className="proxy-node-edit">
                      <strong>{tr("修改节点地址")}</strong>
                      <div className="field-row">
                        <label>
                          {tr("节点")}
                          <InlineSelect
                            aria-label={tr("节点")}
                            value={nodeEdit.id}
                            disabled={busy}
                            onValueChange={(value) => {
                              const n = nodesOfSource.find((x) => x.id === value);
                              setNodeEdit({ id: value, server: String(n?.server ?? ""), port: String(n?.port ?? "") });
                            }}
                          >
                            {nodesOfSource.map((n) => (
                              <option key={n.id} value={n.id}>{n.name}</option>
                            ))}
                          </InlineSelect>
                        </label>
                        <label>
                          {tr("服务器")}
                          <input value={nodeEdit.server} disabled={busy} onChange={(e) => setNodeEdit({ ...nodeEdit, server: e.target.value })} />
                        </label>
                        <label>
                          {tr("端口")}
                          <input inputMode="numeric" value={nodeEdit.port} disabled={busy} onChange={(e) => setNodeEdit({ ...nodeEdit, port: e.target.value })} />
                        </label>
                      </div>
                      <button type="button" disabled={busy || !nodeEdit.id || !nodeEdit.server.trim() || !nodeEdit.port} onClick={editNodeAddress}>
                        {tr("保存地址")}
                      </button>
                    </div>
                    <ProxyYAMLInput
                      content={form.content}
                      disabled={busy}
                      onReadingChange={setReadingFile}
                      onContentChange={(content) => setForm((old) => ({ ...old, content }))}
                      onFileRead={(_, content) => setForm((old) => ({ ...old, content }))}
                    />
                  </>
                );
              })()}
              {mode === "file" && !form.id && (
                <ProxyYAMLInput
                  content={form.content}
                  disabled={busy}
                  onReadingChange={setReadingFile}
                  onContentChange={(content) =>
                    setForm((old) => ({ ...old, content }))
                  }
                  onFileRead={(value, content) =>
                    setForm((old) => ({
                      ...old,
                      content,
                      name:
                        old.name ||
                        value.name.replace(/\.[^.]+$/, "").slice(0, 100),
                      interval_hours: 0,
                    }))
                  }
                />
              )}
              {mode === "manual" && !form.id && (
                <>
                  <div className="field-row">
                    <label>
                      {tr("节点名称")}
                      <input
                        value={manual.name}
                        onChange={(e) =>
                          setManual({ ...manual, name: e.target.value })
                        }
                      />
                    </label>
                    <label>
                      {tr("协议")}
                      <InlineSelect
                        inline
                        aria-label={tr("协议")}
                        value={manual.type}
                        onValueChange={(next) =>
                          setManual({
                            ...manual,
                            type: next,
                            port: manual.port === (manualSSH ? "22" : "1080")
                              ? next === "ssh" ? "22" : "1080"
                              : manual.port,
                          })
                        }
                      >
                        <option value="socks5">SOCKS5</option>
                        <option value="http">HTTP CONNECT</option>
                        <option value="ssh">SSH</option>
                      </InlineSelect>
                    </label>
                  </div>
                  <div className="field-row">
                    <label>
                      {tr("服务器")}
                      <input
                        value={manual.server}
                        onChange={(e) =>
                          setManual({ ...manual, server: e.target.value })
                        }
                        placeholder={tr("域名或 IP")}
                      />
                    </label>
                    <label>
                      {tr("端口")}
                      <input
                        type="number"
                        min="1"
                        max="65535"
                        value={manual.port}
                        onChange={(e) =>
                          setManual({ ...manual, port: e.target.value })
                        }
                      />
                    </label>
                  </div>
                  {localListener && <p role="alert" className="proxy-source-error">{tr("这里需要节点服务器地址。本机代理端口无法用作节点。")}</p>}
                  {manualSSH && (
                    <label>
                      {tr("认证方式")}
                      <InlineSelect
                        inline
                        aria-label={tr("认证方式")}
                        value={manual.sshAuth}
                        onValueChange={(next) => setManual({
                          ...manual, sshAuth: next,
                          ...(next !== manual.sshAuth ? { password: "", privateKey: "", passphrase: "" } : {}),
                        })}
                      >
                        <option value="password">{tr("密码")}</option>
                        <option value="private-key">{tr("私钥")}</option>
                      </InlineSelect>
                    </label>
                  )}
                  <div className="field-row">
                    <label>
                      {manualSSH ? tr("用户名（必填）") : tr("用户名")}
                      <input
                        value={manual.username}
                        autoComplete="off"
                        onChange={(e) =>
                          setManual({ ...manual, username: e.target.value })
                        }
                      />
                    </label>
                    {(!manualSSH || manual.sshAuth === "password") && <label>
                      {manualSSH ? tr("密码（必填）") : tr("密码")}
                      <input
                        type="password"
                        value={manual.password}
                        autoComplete="new-password"
                        onChange={(e) =>
                          setManual({ ...manual, password: e.target.value })
                        }
                      />
                    </label>}
                  </div>
                  {manualSSH && <>
                    {manual.sshAuth === "private-key" && <>
                      <label>
                        {tr("私钥内容（必填）")}
                        <textarea
                          aria-label={tr("私钥内容（必填）")}
                          value={manual.privateKey}
                          rows={7}
                          spellCheck={false}
                          autoComplete="off"
                          autoCapitalize="none"
                          onChange={(e) => setManual({ ...manual, privateKey: e.target.value })}
                          placeholder="-----BEGIN OPENSSH PRIVATE KEY-----"
                        />
                      </label>
                      <label>
                        {tr("私钥口令（可选）")}
                        <input
                          type="password"
                          value={manual.passphrase}
                          autoComplete="new-password"
                          onChange={(e) => setManual({ ...manual, passphrase: e.target.value })}
                        />
                      </label>
                    </>}
                    <label>
                      {tr("服务器公钥（可选，建议填写）")}
                      <textarea
                        aria-label={tr("服务器公钥（可选，建议填写）")}
                        value={manual.hostKey}
                        rows={2}
                        spellCheck={false}
                        autoCapitalize="none"
                        onChange={(e) => setManual({ ...manual, hostKey: e.target.value })}
                        placeholder="ssh-ed25519 AAAA…"
                      />
                    </label>
                  </>}
                </>
              )}
              <div className="proxy-form-actions">
                <button disabled={busy} onClick={() => { setForm(null); setManual(emptyManual); }}>
                  {tr("取消")}
                </button>
                <ActionButton
                  className="primary"
                  phase={importPhase.phase}
                  busyLabel={form.id ? tr("保存中") : tr("导入中")}
                  disabled={
                    busy ||
                    readingFile ||
                    (!form.id &&
                      (mode === "url"
                        ? !form.url || !form.name
                        : mode === "file"
                          ? !form.content.trim()
                          : !manualValid))
                  }
                  onClick={() => submit()}
                >
                  {form.id ? tr("保存订阅") : tr("导入并验证")}
                </ActionButton>
              </div>
            </div>
          )}
        </>
      )}
      {tab === "connections" && (
        <>
          <div className="proxy-metrics">
            <span>
              {tr("上传") + " "}<strong>{bytes(rates.up)}/s</strong>
              <small>{tr("累计") + " "}{bytes(connections.uploadTotal)}</small>
            </span>
            <span>
              {tr("下载") + " "}<strong>{bytes(rates.down)}/s</strong>
              <small>{tr("累计") + " "}{bytes(connections.downloadTotal)}</small>
            </span>
          </div>
          <div className="proxy-node-list">
            {connections.connections.map((c) => (
              <div className="proxy-connection" key={c.id}>
                <span>
                  {c.host}:{c.port}
                  <small>{c.network}</small>
                </span>
                <small>
                  ↑ {bytes(c.upload)} · ↓ {bytes(c.download)}
                </small>
              </div>
            ))}
            {!connections.connections.length && (
              <p className="proxy-empty">{tr("暂无活动连接")}</p>
            )}
          </div>
        </>
      )}
      {tab === "diagnostics" && (
        <>
          <p className="field-help">
            {tr("随附核心 {0}", proxy.version || tr("未运行"))}
          </p>
          <div className="proxy-diagnostics" role="log">
            {logs.map((line, i) => (
              <div key={i}>{line}</div>
            ))}
          </div>
          <label>
            {tr("独立代理端口")}
            <input
              type="number"
              min="1024"
              max="65535"
              value={port}
              onChange={(e) => {
                portDirty.current = true;
                setPort(e.target.value);
              }}
            />
          </label>
          <div className="proxy-toolbar">
            <button
              disabled={busy || !selected || needsMigration}
              onClick={async () => {
                if (
                  Number(port) !== proxy.port &&
                  status.vm_running &&
                  !(await onConfirm({
                    title: "更换代理端口并重启环境？",
                    body: "端口变化需要重启环境，当前终端会结束。",
                    confirm: "更换并重启",
                  }))
                )
                  return;
                mutate("restart", { port: Number(port) });
              }}
            >
              <RefreshCw size={14} />
              {tr("应用端口并重启核心")}
            </button>
            <button
              disabled={busy || !proxy.running}
              onClick={() => mutate("stop")}
            >
              <Square size={14} />
              {tr("停止核心")}
            </button>
          </div>
        </>
      )}
      {pending && (
        <p className="proxy-progress" role="status">
          <LoaderCircle size={14} className="spin" />
          {pending === "delay"
            ? tr("正在测速…")
            : status.job?.message
              ? localizeBackendMessage(status.job.message, tr)
              : tr("正在处理…")}
        </p>
      )}
      {!(tab === "nodes" && allNodes.length > 0) && failureBlock("error-message")}
      {notice && (
        <p role="status" className="proxy-notice">
          <Check size={14} />
          {localizeBackendMessage(notice, tr)}
        </p>
      )}
    </div>
  );
}
