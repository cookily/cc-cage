import React, { useEffect, useRef, useState } from "react";
import { LoaderCircle } from "lucide-react";
import { Modal } from "./modal";
import { StatusIcon } from "./status-icon";
import { api } from "./api";
import { useAccount } from "./account";
import { FerryMark, FerrySetup, RELAY_SOURCE } from "./ferry-setup.jsx";
import { exitRegion } from "./relay-pick.mjs";
import { restoreFerryChain } from "./ferry-chain.mjs";
import { useTranslation } from "./interface-language.mjs";
import { localizeBackendMessage } from "./backend-message.mjs";
import { hopsFromProxy, isGroup } from "./relay-group.mjs";

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
// The subscription's Subscription-Userinfo expire is past: Ferry still serves
// the subscription of an expired or disabled user (disabled: expire=1), but
// its nodes refuse them.
const usageExpired = (usage) => {
  const at = Number(/(?:^|;\s*)expire=(\d+)/.exec(usage || "")?.[1] || 0);
  return at > 0 && at * 1000 <= Date.now();
};

async function proxyJob(action, input, tr) {
  const job = await api(`/proxy/${action}`, input);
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
}

// 「从 Ferry 导入」 in the proxy settings: the Ferry steps for an account that
// exists, to finish a first run that stopped part way, or to take an exit
// Ferry changed. The relay subscription imported before is used again.
// The card also says whether the route ends at a Ferry exit: when it does not
// (the user changed it), 恢复 builds the Ferry chain again from the nodes
// already imported; when the relay is not in the exit's region, 重新选择前置.
// An auto 前置 (#1063) before the exit picks its own node: no region to match.
// resume: opened by the first-run wizard after a 从 Ferry 配置 that stopped
// part way: without Ferry's exits the sign-in opens at once (the relay kept);
// with them the card shows, its 恢复 building the chain without a password.
export function FerryImport({ proxy, busy, onChanged, resume = false, revokedAt = 0 }) {
  const tr = useTranslation();
  const { account } = useAccount();
  const [open, setOpen] = useState(false);
  const [known, setKnown] = useState(null);
  const [working, setWorking] = useState(false);
  const [error, setError] = useState("");
  const [restored, setRestored] = useState(0);
  // Read again when the exit in use changes (a restore, another node): its
  // last probe (exit_ok) is about the exit in use only.
  useEffect(() => {
    let live = true;
    api("/ferry").then((value) => { if (live) setKnown(value); }, () => { if (live) setKnown({}); });
    return () => { live = false; };
    // A cleanup after this computer was signed out moves the route and
    // removes the Ferry source: read again then too.
  }, [open, restored, proxy?.selected, proxy?.sources?.length, revokedAt]);
  const sources = proxy?.sources || [];
  const resumed = useRef(false);
  const relaySource = sources.find((source) => source.name === RELAY_SOURCE && source.remote) || null;
  const ferrySource = sources.find((source) => source.id && source.id === known?.source) || sources.find((source) => source.name === "Ferry" && source.remote) || null;
  const exits = known?.exits || [];
  // proxy.route names an auto 前置 by its core group: read the saved hops.
  const route = hopsFromProxy(proxy) || proxy?.route || [];
  const autoRelay = route.length > 1 && isGroup(route[route.length - 2]);
  const exitNode = ferrySource?.nodes.find((node) => node.id === proxy?.selected) || null;
  const regionOf = (node) => exitRegion(exits.find((exit) => exit.name === node.name) || { name: node.name });
  const relayNode = route.length > 1 && !autoRelay ? relaySource?.nodes.find((node) => node.id === route[route.length - 2]) : null;
  const sameRegion = !exitNode || !regionOf(exitNode) || autoRelay || (relayNode && exitRegion({ name: relayNode.name }) === regionOf(exitNode));
  // Ferry ended this computer's session, or reported the account disabled
  // or expired (ferry_session.go); the subscription's expiry says so too.
  const sessionEnded = Boolean(known?.session_ended);
  const expired = Boolean(ferrySource && usageExpired(ferrySource.usage)) || Boolean(known?.account_off);
  // Signed out of an account limited to some computers (ferry_revoke.go):
  // the Ferry exits stopped, the route moved to the relay alone (fallback)
  // and the Ferry source went; 登录 Ferry starts again from the relay.
  const revoked = Boolean(known?.revoked);
  // Signed out and still on the shared exits when the account got a limit:
  // Ferry no longer serves them; signing in gives this computer its own.
  const subscriptionOff = Boolean(known?.subscription_off);
  const limited = Number(known?.max_devices) > 0;
  // The Ferry exit the exit watcher could not reach (known.exit_ok false):
  // restore tries the other pairs, Shadowsocks among them.
  const exitDown = Boolean(exitNode && known?.exit_ok === false);
  const canRestore = Boolean(relaySource && ferrySource && !expired && !revoked && !subscriptionOff && (!exitNode || !sameRegion || exitDown));
  useEffect(() => {
    if (!resume || !known || resumed.current) return;
    resumed.current = true;
    if (!ferrySource) setOpen(true);
  }, [resume, known, ferrySource]);
  const [confirmLogout, setConfirmLogout] = useState(false);

  const restore = async () => {
    if (working) return;
    setWorking(true);
    setError("");
    try {
      // The relay and exit pairs already imported, the exit in use first,
      // each tried through to the exit (ferry-chain.mjs): no password.
      await restoreFerryChain(api, (action, input) => proxyJob(action, input, tr));
      setRestored((n) => n + 1);
      await onChanged?.();
    } catch (e) {
      setError(e.message);
    } finally {
      setWorking(false);
    }
  };

  if (open && known) {
    return (
      <FerrySetup
        inline
        account={account}
        known={known}
        relaySource={relaySource}
        onBack={() => setOpen(false)}
        onDone={() => { setOpen(false); onChanged?.(); }}
      />
    );
  }
  const state = [known?.user, revoked ? tr("这台电脑已被注销") : subscriptionOff ? tr("需要重新登录 Ferry") : sessionEnded ? tr("Ferry 登录已失效") : expired ? tr("Ferry 账号已到期或停用") : exitNode ? `${tr("Ferry 出口")} · ${exitNode.name}` : ferrySource ? tr("未使用 Ferry 出口") : ""].filter(Boolean).join(" · ");
  const fallback = revoked && !known?.cleanup && known?.fallback ? known.fallback : "";
  // No relay to fall back to: the route is still at the stopped exits.
  const changeProxy = revoked && Boolean(known?.cleanup_wait);
  const logout = async () => {
    if (working) return;
    setConfirmLogout(false);
    setWorking(true);
    setError("");
    try {
      setKnown(await api("/ferry/logout", {}));
    } catch (e) {
      setError(e.message);
    } finally {
      setWorking(false);
    }
  };
  return (
    <section className="ferry-import" aria-label={tr("从 Ferry 导入")}>
      <div className="ferry-import-heading">
        <h4><FerryMark size={20} />{tr("从 Ferry 导入")}</h4>
        <div className="ferry-import-tools">
          {canRestore && (
            <button type="button" disabled={busy || working} onClick={restore}>
              {working && <LoaderCircle size={14} className="spin" />}{tr(exitNode && !exitDown ? "重新选择前置" : "恢复")}
            </button>
          )}
          {/* One button that also says whether this computer is signed in. */}
          {known?.signed_in
            ? <button type="button" disabled={busy || working} onClick={() => (limited ? setConfirmLogout(true) : logout())}>{tr("退出 Ferry")}</button>
            : <button type="button" disabled={busy || working || !known} onClick={() => setOpen(true)}>{tr("登录 Ferry")}</button>}
        </div>
      </div>
      {state && (
        <p className="ferry-import-state">
          {(revoked || subscriptionOff) && <StatusIcon state="warn" size={14} className="ferry-import-icon" />}
          {state}
          {exitNode && !expired && !revoked && !sameRegion && <span className="ferry-tag">{tr("无同地区前置")}</span>}
          {fallback && <span className="ferry-muted"> · {tr("已改用前置 · {0}", fallback)}</span>}
          {changeProxy && <span className="ferry-tag">{tr("需要更换代理")}</span>}
        </p>
      )}
      {known?.server && known?.device && (
        <p className="ferry-import-state ferry-muted">{tr("本机 ID")} · <code>{known.device}</code></p>
      )}
      {error && <p className="account-error ferry-import-error" role="alert">{localizeBackendMessage(error, tr)}</p>}
      {confirmLogout && (
        // A limited account: signing out stops this computer's Ferry exits.
        <Modal
          title={tr("退出 Ferry")}
          icon={<StatusIcon state="warn" size={20} />}
          onClose={() => setConfirmLogout(false)}
          footer={<>
            <button type="button" className="ferry-confirm-cancel" autoFocus onClick={() => setConfirmLogout(false)}>{tr("取消")}</button>
            <button type="button" className="ferry-confirm-ok" onClick={logout}>{tr("退出")}</button>
          </>}
        >
          <div className="ferry-confirm">
            <p className="ferry-confirm-line"><StatusIcon state="warn" size={16} />{tr("这台电脑的 Ferry 出口将停用")}</p>
            <p className="ferry-confirm-line"><StatusIcon state="info" size={16} />{tr("代理改用前置节点")}</p>
          </div>
        </Modal>
      )}
    </section>
  );
}
