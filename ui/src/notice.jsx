import React, { useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { X } from "lucide-react";
import { localizeBackendMessage } from "./backend-message.mjs";
import { useTranslation } from "./interface-language.mjs";
import { noticeParts, noticeState, noticeTime } from "./notice-state.mjs";
import { SafetyChecklistButton } from "./safety-message";
import { StatusIcon } from "./status-icon.jsx";
import "./notice.css";

// Notice is the block above the status bar that says what just happened. It
// goes away by itself, but not while the pointer or the focus is on it. count
// grows with each notice, so the same one again stays its full time. Mount it
// only while there is a text. StatusActivity reads it out.
export function Notice({ text, tone, count, onClose }) {
  const tr = useTranslation();
  const [held, setHeld] = useState(false);
  const close = useRef(onClose);
  close.current = onClose;
  const state = noticeState(text, tone);
  useEffect(() => {
    if (held) return undefined;
    const timer = setTimeout(() => close.current(), noticeTime(state));
    return () => clearTimeout(timer);
  }, [text, count, held, state]);
  const { title, body } = noticeParts(text);
  return createPortal(
    <div className="notice" data-state={state}
      onPointerEnter={() => setHeld(true)} onPointerLeave={() => setHeld(false)}
      onFocus={() => setHeld(true)} onBlur={() => setHeld(false)}>
      <StatusIcon state={state} />
      <div className="notice-text">
        <p className={body ? "notice-title" : undefined}>{localizeBackendMessage(title, tr)}</p>
        {body && <p>{localizeBackendMessage(body, tr)}</p>}
        <SafetyChecklistButton message={text} />
      </div>
      <button type="button" className="icon-button" aria-label={tr("关闭")} onClick={() => close.current()}><X size={15} /></button>
    </div>,
    document.body,
  );
}
