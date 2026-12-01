import React, { useEffect, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { ChevronDown } from "lucide-react";
import { InlineSelect } from "./inline-select";
import { onCloseMenus } from "./menu-placement.mjs";
import "./session-account.css";
import { useTranslation } from "./interface-language.mjs";

const failures = {rate_limit:"请求受到限流，请核对额度后选择等待或接续",authentication_failed:"账号登录失效，请重新登录",account_on_hold:"账号受限，自动接续已停止",overloaded:"服务暂时过载，保留原账号",server_error:"服务暂时异常，保留原账号"};

// The three answers to 「额度用完时」, the same words as the account panel's
// default for new sessions (claude-accounts.jsx).
export const SWITCH_POLICIES = [["ask", "每次询问"], ["allow", "自动换账号继续"], ["wait", "等待原账号"]];

// Desktop and mobile use the same session operation and durable request ID.
// header: the Claude terminal's title bar shows the account (label, with
// hint as its title) as a button that opens these options floating over
// the terminal (2026-11-30: a row above the terminal pushed it down and
// unfolded in place). onConfirm, when given, asks before the conversation is
// handed to another account; without it a check box gives that consent.
export function SessionAccount({ id, request, onChanged, onConfirm, compact = false, defaultOpen = false, paused = false, header = false, label = "", hint = "" }) {
  const tr = useTranslation();
  const [open,setOpen]=useState(defaultOpen), [view,setView]=useState(null), [busy,setBusy]=useState(false), [error,setError]=useState("");
  const [target,setTarget]=useState(""), [confirmed,setConfirmed]=useState(false), [continueTask,setContinueTask]=useState(false);
  const pending=useRef(null), current=useRef({request,onChanged}); current.current={request,onChanged};
  const terminalID=useRef(null), anchor=useRef(null);
  // The title bar clips what overflows it: the options are placed on the
  // page itself, under the button.
  const [place,setPlace]=useState(null);
  const path="/sessions/"+id+"/account";
  useEffect(() => {
    let live=true,timer;
    const load=async()=>{
      try {
        const result=await current.current.request(path,{body:{action:"inspect"}});
        if(live) {
          setView(result); setTarget(previous=>result.candidates.some(a=>a.id===previous)?previous:(result.candidates[0]?.id || ""));
          const next=result.session.desktop_terminal_id;
          if(terminalID.current && next && next!==terminalID.current)current.current.onChanged?.(result.session);
          terminalID.current=next;
        }
      } catch(e) { if(live && open) setError(e.message); }
      if(live) timer=setTimeout(load,open?2000:10000);
    };
    void load(); return()=>{live=false;clearTimeout(timer);};
  },[id,path,open]);
  useLayoutEffect(() => {
    if(!header || !open)return;
    const update=()=>{
      const box=anchor.current?.getBoundingClientRect();
      if(box)setPlace({top:Math.round(box.bottom+8),left:Math.round(Math.max(8,Math.min(box.left,window.innerWidth-336)))});
    };
    update();
    window.addEventListener("resize",update); window.addEventListener("scroll",update,true);
    return()=>{ window.removeEventListener("resize",update); window.removeEventListener("scroll",update,true); };
  },[header,open]);
  // The floating options close on a click elsewhere, Escape or ⌘W.
  useEffect(() => {
    if(!header || !open)return;
    const outside=(event)=>{ if(anchor.current && !anchor.current.contains(event.target) && !event.target.closest?.('[role="dialog"]')) setOpen(false); };
    const keydown=(event)=>{ if(event.key==="Escape" && !event.defaultPrevented){ event.preventDefault(); setOpen(false); anchor.current?.querySelector("button")?.focus(); } };
    const closeCommand=()=>setOpen(false);
    document.addEventListener("click",outside,true); document.addEventListener("keydown",keydown); document.addEventListener("cage-close-modal",closeCommand);
    // Its own confirmation opens over it and needs it; settings would be under it.
    const stopListening=onCloseMenus(event=>{ if(event.detail==="settings")setOpen(false); });
    return()=>{ stopListening(); document.removeEventListener("click",outside,true); document.removeEventListener("keydown",keydown); document.removeEventListener("cage-close-modal",closeCommand); };
  },[header,open]);
  const change=async(body)=>{
    if(busy)return; setBusy(true);setError("");
    try {
      const result=await current.current.request(path,{body}); setView(result);current.current.onChanged?.(result.session);
      if(body.action==="switch") {pending.current=null;setConfirmed(false);}
    } catch(e){setError(e.message);} finally{setBusy(false);}
  };
  const plain = header && <span className="terminal-detail" title={hint || label}>{label}</span>;
  if(!view) {
    if(header)return plain;
    if(!defaultOpen)return null;
    return <section className="session-account" aria-label={tr("会话账号")}><div className="session-account-options">
      {error?<p role="alert">{tr(error)}</p>:<p>{tr("正在读取会话…")}</p>}
    </div></section>;
  }
  if(!view.supported) {
    if(header)return plain;
    if(!defaultOpen)return null;
    return <section className="session-account" aria-label={tr("会话账号")}><div className="session-account-options">
      <p>{tr("此会话不能进行账号接续")}</p>
    </div></section>;
  }
  const session=view.session, sw=session.account_switch;
  const sessionPaused = paused || session.paused;
  const occupied = sessionPaused || session.active;
  const switching=sw && sw.phase!=="completed";
  const targetLabel=view.candidates.find(a=>a.id===target)?.label || "";
  const state=session.account_failure?tr("需要处理"):switching?tr("正在交接"):view.unopened?tr("用其他账号继续"):"";
  const handOver=async()=>{
    if(onConfirm && !(await onConfirm({title:tr("把这段对话交给 {0} 继续？",targetLabel),body:tr("当前终端会结束，这段对话改用 {0} 继续。",targetLabel),confirm:tr("换账号继续")})))return;
    pending.current ||= {action:"switch",target,request_id:crypto.randomUUID(),source_id:view.source_id,confirm:true,continue:continueTask};
    void change(pending.current);
  };
  const options = <>
    <dl className="session-account-current">
      <dt>{view.unopened?tr("原账号"):tr("账号")}</dt><dd>{session.account_label || session.account_id}</dd>
    </dl>
    {session.account_failure && <p role="status">{failures[session.account_failure] || tr("本轮发生错误，原会话已保留")}</p>}
    {sessionPaused && <p role="status">{tr("Claude 已暂停")}</p>}
    {sw && <p role="status">{sw.phase==="completed"?tr("已接续至"):tr("接续目标：")}{sw.target_label}{sw.error && ` · ${sw.error}`}</p>}
    <label className="session-account-field">{tr("额度用完时")}<InlineSelect inline={header} aria-label={tr("额度用完时")} disabled={busy || switching} value={view.switch_policy} onValueChange={policy=>change({action:"policy",policy})}>
      {SWITCH_POLICIES.map(([value,name])=><option key={value} value={value}>{tr(name)}</option>)}
    </InlineSelect></label>
    {!switching && view.candidates.length>0 && <div className="session-account-switch">
      <label className="session-account-field">{tr("换成")}<InlineSelect inline={header} aria-label={tr("换成")} value={target} disabled={busy} onValueChange={value=>{setTarget(value);setConfirmed(false);pending.current=null;}}>
        {view.candidates.map(a=><option key={a.id} value={a.id}>{a.label}</option>)}
      </InlineSelect></label>
      {!onConfirm && <label className="check-line"><input type="checkbox" checked={confirmed} onChange={e=>setConfirmed(e.target.checked)} />{tr("允许将此会话历史交给所选账号")}</label>}
      <label className="check-line"><input type="checkbox" checked={continueTask} onChange={e=>{setContinueTask(e.target.checked);pending.current=null;}} />{tr("换好后继续未完成的任务")}</label>
      <button type="button" className="primary" disabled={busy || occupied || !target || !onConfirm && !confirmed} onClick={()=>void handOver()}>{busy?tr("正在交接…"):tr("换账号继续")}</button>
    </div>}
    {switching && sw.phase!=="starting" && <button disabled={busy || occupied} onClick={()=>change({action:"switch",request_id:sw.id,source_id:view.source_id,target,confirm:true})}>{tr("重试账号交接")}</button>}
    {switching && sw.phase==="preparing" && <button disabled={busy} onClick={()=>change({action:"cancel",request_id:sw.id})}>{tr("取消交接，保留原账号")}</button>}
    {switching && sw.phase==="starting" && <p>{tr("正在等待目标账号连接。请保留当前页面，或从会话列表重新打开。")}</p>}
    {error && <p role="alert">{tr(error)}</p>}
  </>;
  if(header) {
    return <span className="session-account-anchor" ref={anchor}>
      <button type="button" className={`terminal-detail session-account-trigger${state?" attention":""}`} title={hint || label}
        aria-expanded={open} aria-haspopup="dialog" onClick={()=>setOpen(v=>!v)}>
        <span>{label}</span>{state && <span className="session-account-state">· {state}</span>}<ChevronDown size={12} aria-hidden="true" />
      </button>
      {open && createPortal(<div className="session-account-options session-account-popover" role="dialog" aria-label={tr("会话账号")}
        style={place ? {top:place.top,left:place.left} : {visibility:"hidden"}}>{options}</div>, document.body)}
    </span>;
  }
  return <section className={`session-account ${compact?"session-account--compact":""}`} aria-label={tr("会话账号")}>
    {!defaultOpen && <button type="button" className="quiet-button" aria-expanded={open} onClick={()=>setOpen(v=>!v)}>
      {session.account_label || tr("Claude 账号")} · {state || tr("换账号")}
    </button>}
    {open && <div className="session-account-options">{options}</div>}
  </section>;
}
