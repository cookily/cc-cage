import React from "react";
import { ArrowUp } from "lucide-react";
import { useTranslation } from "./interface-language.mjs";
import { MenuGroup, PopupMenu, RadioItem } from "./popup-menu";
import { SWITCH_POLICIES } from "./session-account";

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

export function AddAccountMenu({ anchor, onClose, proxySources, node, onNode, disabled, onStart }) {
  const tr = useTranslation();
  const available = !node || proxySources.some((source) => source.nodes.some((n) => n.id === node && !n.blocked_reason));
  return <PopupMenu anchor={anchor} onClose={onClose} label={tr("添加账号")} className="claude-add-menu">
    <div className="popup-menu-scroll">
      <MenuGroup label={tr("账号出口")}>
        <RadioItem checked={!node} onSelect={() => onNode("")}>{tr("跟随环境出口")}</RadioItem>
      </MenuGroup>
      {proxySources.map((source) => <MenuGroup key={source.id} label={source.name} title={source.name}>
        {source.nodes.map((n) => <RadioItem key={n.id} checked={node === n.id} disabled={Boolean(n.blocked_reason)}
          title={n.name} onSelect={() => onNode(n.id)}>
          {n.blocked_reason ? tr("{0}（需迁移）", n.name) : n.name}
        </RadioItem>)}
      </MenuGroup>)}
    </div>
    <div className="popup-menu-footer">
      <button type="button" role="menuitem" className="primary" disabled={disabled || !available} onClick={onStart}>{tr("开始授权")}</button>
    </div>
  </PopupMenu>;
}
