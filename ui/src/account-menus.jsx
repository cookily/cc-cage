import React, { useLayoutEffect, useRef } from "react";
import { ArrowUp } from "lucide-react";
import { useTranslation } from "./interface-language.mjs";
import { MenuGroup, PopupMenu, RadioItem, SwitchItem } from "./popup-menu";
import { SWITCH_POLICIES } from "./session-account";
import { ferryNode, viaChoices, viaUsable } from "./account-exit.mjs";

// 账号列表 toolbar menus: 均衡分配 and 添加账号. One is open at a time.
export function SchedulingMenu({ anchor, onClose, scheduling, accounts, busy, onChange }) {
  const tr = useTranslation();
  const choice = (key, value, label) => <RadioItem key={value} checked={scheduling[key] === value} waiting={busy}
    onSelect={() => onChange({ ...scheduling, [key]: value })}>{tr(label)}</RadioItem>;
  return <PopupMenu anchor={anchor} onClose={onClose} label={tr("新会话分配")} className="claude-scheduling-menu">
    <MenuGroup label={tr("新会话分配")}>
      {choice("mode", "balanced", "均衡分配")}
      {choice("mode", "sequential", "按列表顺序优先")}
    </MenuGroup>
    <div className="popup-menu-separator" role="separator" />
    <MenuGroup label={tr("新会话切换授权")}>
      {SWITCH_POLICIES.map(([value, label]) => choice("switch_policy", value, label))}
    </MenuGroup>
    {scheduling.mode === "sequential" && accounts.length > 1 && <>
      <div className="popup-menu-separator" role="separator" />
      <div className="popup-menu-scroll"><MenuGroup label={tr("账号优先顺序")}>
        {accounts.map((account, index) => <div className="claude-menu-order" key={account.id}>
          <span className="claude-menu-order-index">{index + 1}</span>
          <span className="claude-menu-order-name" title={account.caption}>{account.caption}</span>
          <button type="button" role="menuitem" className="claude-menu-order-up" aria-disabled={busy || index === 0 || undefined}
            aria-label={tr("提高 {0} 的优先级", account.caption)} title={tr("上移")}
            onClick={() => {
              if (busy || index === 0) return;
              const order = accounts.map((a) => a.id);
              [order[index - 1], order[index]] = [order[index], order[index - 1]];
              onChange(scheduling, order);
            }}><ArrowUp size={13} aria-hidden="true" /></button>
        </div>)}
      </MenuGroup></div>
    </>}
  </PopupMenu>;
}

// via is null while 「需要前置」 is off, "" while it is on with no node chosen.
export function AddAccountMenu({ anchor, onClose, proxySources, ferryVia, node, onNode, via, onVia, disabled, onStart }) {
  const tr = useTranslation();
  const available = !node || proxySources.some((source) => source.nodes.some((n) => n.id === node && !n.blocked_reason));
  const ferry = ferryNode(proxySources, node);
  const switchable = Boolean(node) && !ferry;
  const choices = switchable && via !== null ? viaChoices(proxySources, node) : [];
  const ready = available && (!switchable || via === null || viaUsable(proxySources, node, via));
  // The exits list gets shorter when the 前置 list opens: keep the exit in view.
  const exits = useRef(null);
  const viaShown = via !== null;
  useLayoutEffect(() => {
    exits.current?.querySelector('[aria-checked="true"]')?.scrollIntoView?.({ block: "nearest" });
  }, [viaShown]);
  return <PopupMenu anchor={anchor} onClose={onClose} label={tr("添加账号")} className="claude-add-menu">
    <div ref={exits} className="popup-menu-scroll claude-add-exits">
      <MenuGroup label={tr("账号出口")}>
        <RadioItem checked={!node} onSelect={() => onNode("")}>{tr("跟随环境出口")}</RadioItem>
      </MenuGroup>
      {proxySources.map((source) => <MenuGroup key={source.id} label={source.name} title={source.name}>
        {source.nodes.map((n) => <RadioItem key={n.id} checked={node === n.id} disabled={Boolean(n.blocked_reason)}
          title={n.name} hint={source.ferry && ferryVia ? tr("经 {0}", ferryVia) : ""} onSelect={() => onNode(n.id)}>
          {n.blocked_reason ? tr("{0}（需迁移）", n.name) : n.name}
        </RadioItem>)}
      </MenuGroup>)}
    </div>
    {switchable && <>
      <div className="popup-menu-separator" role="separator" />
      <SwitchItem label={tr("需要前置")} checked={via !== null} disabled={disabled} onChange={(on) => onVia(on ? "" : null)} />
      {via !== null && <div className="popup-menu-scroll claude-add-vias" role="group" aria-label={tr("前置")}>
        {choices.map((source) => <MenuGroup key={source.id} label={source.name} title={source.name}>
          {source.nodes.map((n) => <RadioItem key={n.id} checked={via === n.id} title={n.name} onSelect={() => onVia(n.id)}>{n.name}</RadioItem>)}
        </MenuGroup>)}
      </div>}
    </>}
    <div className="popup-menu-footer">
      <button type="button" role="menuitem" className="primary" disabled={disabled || !ready} onClick={onStart}>{tr("开始授权")}</button>
    </div>
  </PopupMenu>;
}
