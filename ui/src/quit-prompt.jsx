import React, { useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { Modal } from "./modal";
import { useTranslation } from "./interface-language.mjs";
import { setQuitPrompt } from "./quit-lock.mjs";

// Whether it asks now: quitting again must not put its own question on top.
export const quitPromptOpen = () => Boolean(document.querySelector("[data-quit-prompt]"));

// Asks what quit-lock.mjs wants to know. It is on every page, the one for
// signing in and the first-run setup included.
export function QuitPrompt() {
  const tr = useTranslation();
  const [question, setQuestion] = useState(null);
  const current = useRef(null);
  useEffect(() => setQuitPrompt((asked, signal) => new Promise((resolve) => {
    // Only when the environment changed during an earlier one.
    current.current?.answer("stay");
    const next = {
      ...asked,
      answer: (value) => {
        if (current.current === next) {
          current.current = null;
          setQuestion(null);
        }
        resolve(value);
      },
    };
    signal?.addEventListener("abort", () => next.answer(), { once: true });
    current.current = next;
    setQuestion(next);
  })), []);
  if (!question) return null;
  const { kind, seconds, error, answer } = question;
  const stay = () => answer("stay");
  return createPortal(
    // As a browser dialog, it takes Ctrl+W and no other shortcut.
    <div className="quit-layer" data-quit-prompt data-browser-dialog>
      {kind === "slow" ? (
        <Modal
          key="slow"
          title="退出 Cage lite"
          onClose={stay}
          footer={
            <>
              <button onClick={stay}>{tr("取消")}</button>
              <button onClick={() => answer("skip")}>{tr("不锁定，直接退出")}</button>
              <button className="primary" onClick={() => answer("wait")}>{tr("继续等")}</button>
            </>
          }
        >
          <div className="modal-body" role="alert">
            <p>{tr("锁定 Cage lite 超时，原因是后台没有响应（已等 {0} 秒）。", seconds)}</p>
            <p>{tr("不锁定就退出时，只要后台还在运行，再次打开不用解锁。")}</p>
          </div>
        </Modal>
      ) : (
        <Modal
          key="failed"
          title="未能完成退出"
          onClose={stay}
          footer={
            <>
              <button onClick={stay}>{tr("留在 Cage lite")}</button>
              <button className="primary" onClick={() => answer("retry")}>{tr("重试")}</button>
            </>
          }
        >
          <div className="modal-body" role="alert">
            <p>{error?.status
              ? tr("退出失败，原因是锁定 Cage lite 失败（HTTP {0}）。解决建议：重试；仍失败时导出诊断包。", error.status)
              : error?.message || String(error)}</p>
          </div>
        </Modal>
      )}
    </div>,
    document.body,
  );
}
