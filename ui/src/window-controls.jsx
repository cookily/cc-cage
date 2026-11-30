import React, { useEffect, useState } from "react";
import { useTranslation } from "./interface-language.mjs";
import "./window-controls.css";

// The Windows App can draw the window without its system title bar
// (<html data-window-frame="custom">). The app's own top row is then the
// title bar: it drags the window, and these buttons sit at its right end.
const TOP_ROWS = ".management-header, .home-floating-chrome, .content-heading, .browser-tab-bar, .navigation-row";

export function customWindowFrame() {
  return typeof document !== "undefined" && document.documentElement.dataset.windowFrame === "custom";
}

function windowCommand(operation) {
  const native = window.webkit?.messageHandlers?.cage;
  if (!native) return;
  Promise.resolve(native.postMessage({ action: "windowControl", operation })).catch(() => {});
}

// Whichever top row reaches the window's right edge leaves room for the
// buttons. Which one that is depends on the page and on splits, so it is
// measured after layout changes instead of listed per page.
// Returns whether that row has buttons of its own next to ours.
function useReserveTopRow(enabled) {
  const [crowded, setCrowded] = useState(false);
  useEffect(() => {
    if (!enabled) return undefined;
    let frame = 0;
    const update = () => {
      frame = 0;
      const right = window.innerWidth - 4;
      let buttons = false;
      for (const row of document.querySelectorAll(TOP_ROWS)) {
        const box = row.getBoundingClientRect();
        const reserve = box.height > 0 && box.top < 4 && box.right > right;
        row.classList.toggle("window-controls-reserve", reserve);
        if (reserve && row.querySelector("button")) buttons = true;
      }
      setCrowded(buttons);
    };
    const schedule = () => { if (!frame) frame = requestAnimationFrame(update); };
    const resize = new ResizeObserver(schedule);
    resize.observe(document.body);
    // Terminal output changes the DOM constantly and never moves a top row.
    const mutation = new MutationObserver((records) => {
      if (records.some((record) => !record.target.closest?.(".xterm"))) schedule();
    });
    mutation.observe(document.body, { childList: true, subtree: true });
    window.addEventListener("resize", schedule);
    schedule();
    return () => {
      cancelAnimationFrame(frame);
      resize.disconnect();
      mutation.disconnect();
      window.removeEventListener("resize", schedule);
    };
  }, [enabled]);
  return crowded;
}

export function WindowControls() {
  const tr = useTranslation();
  const enabled = customWindowFrame();
  const [maximized, setMaximized] = useState(false);
  const crowded = useReserveTopRow(enabled);
  useEffect(() => {
    if (!enabled) return undefined;
    const change = (event) => setMaximized(Boolean(event.detail?.maximized));
    window.addEventListener("cage-window-state", change);
    return () => window.removeEventListener("cage-window-state", change);
  }, [enabled]);
  if (!enabled) return null;
  // A page's own ✕ can sit just left of ours; a thin line keeps them apart.
  return <div className={`window-controls${crowded ? " window-controls--separated" : ""}`} role="group" aria-label={tr("窗口")}>
    <button type="button" aria-label={tr("最小化")} title={tr("最小化")} onClick={() => windowCommand("minimize")}>
      <svg viewBox="0 0 10 10" aria-hidden="true"><path d="M0 5.5h10" /></svg>
    </button>
    <button type="button" aria-label={maximized ? tr("还原") : tr("最大化")} title={maximized ? tr("还原") : tr("最大化")}
      onClick={() => windowCommand(maximized ? "restore" : "maximize")}>
      {maximized
        ? <svg viewBox="0 0 10 10" aria-hidden="true"><path d="M2.5 2.5V.5h7v7h-2M.5 2.5h7v7h-7z" /></svg>
        : <svg viewBox="0 0 10 10" aria-hidden="true"><path d="M.5.5h9v9h-9z" /></svg>}
    </button>
    <button type="button" className="window-close" aria-label={tr("关闭")} title={tr("关闭")} onClick={() => windowCommand("close")}>
      <svg viewBox="0 0 10 10" aria-hidden="true"><path d="M.5.5l9 9M9.5.5l-9 9" /></svg>
    </button>
  </div>;
}
