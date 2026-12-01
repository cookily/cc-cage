import React, { useEffect, useLayoutEffect, useRef } from "react";
import { X } from "lucide-react";
import { useTranslation } from "./interface-language.mjs";
import { closeMenus } from "./menu-placement.mjs";

// Whether a dialog is open: another one must not replace or cover it.
export const modalOpen = () => Boolean(document.querySelector('[aria-modal="true"]'));

// The dialogs whose turn for the focus came, not one that is just opening,
// and the one on top: the last of them in the document. The question before
// quitting is always that one.
const shown = new Set();
const topModal = () => [...document.querySelectorAll('[aria-modal="true"]')].filter((node) => shown.has(node)).at(-1);

function focusModal(node) {
  const target =
    (node.contains(document.activeElement) ? document.activeElement : null) ||
    node.querySelector("[autofocus]:not([disabled])") ||
    node.querySelector(
      ':scope > :not(.modal-head) :is(input,textarea,select,button,[tabindex]):not([disabled]):not([tabindex="-1"])',
    ) ||
    node.querySelector("input:not([disabled]),button:not([disabled]),select:not([disabled])");
  target?.focus();
}

// icon, when given, goes before the title (a status icon).
export function Modal({ title, icon, children, onClose, wide = false, footer, anchor }) {
  const tr = useTranslation();
  const panel = useRef(),
    closeRef = useRef(onClose);
  closeRef.current = onClose;
  useLayoutEffect(() => {
    if (!anchor) return;
    const node = panel.current;
    anchor.setAttribute("aria-expanded", "true");
    const position = () => {
      if (!anchor.isConnected) {
        closeRef.current?.();
        return;
      }
      const rect = anchor.getBoundingClientRect();
      const box = node.getBoundingClientRect();
      const left = Math.max(8, Math.min(rect.right - box.width, window.innerWidth - box.width - 8));
      const below = rect.bottom + 6;
      const top = below + box.height <= window.innerHeight - 8
        ? below : Math.max(8, rect.top - box.height - 6);
      node.style.left = `${left}px`;
      node.style.top = `${top}px`;
    };
    position();
    const observer = new ResizeObserver(position);
    observer.observe(node);
    window.addEventListener("resize", position);
    document.addEventListener("scroll", position, true);
    return () => {
      anchor.focus();
      anchor.removeAttribute("aria-expanded");
      observer.disconnect();
      window.removeEventListener("resize", position);
      document.removeEventListener("scroll", position, true);
    };
  }, [anchor]);
  useEffect(() => {
    const current = panel.current;
    // Before reading the focus: an open menu gives it back to its button.
    closeMenus("dialog", current);
    const previous = anchor || document.activeElement;
    shown.add(current);
    // One that opens under another leaves the focus there: Enter must not
    // answer a dialog nobody sees.
    if (topModal() === current) focusModal(current);
    const key = (e) => {
      if (
        [...document.querySelectorAll('[role="dialog"]')].at(-1) !==
        panel.current
      )
        return;
      if (e.key === "Escape") {
        if (e.target.closest('[role="combobox"][aria-expanded="true"]')) return;
        e.preventDefault();
        // Closing this one can make the next dialog the last one before its
        // listener runs: one Escape closes one dialog.
        e.stopImmediatePropagation();
        closeRef.current?.();
        return;
      }
      if (e.key === "Tab") {
        const nodes = [
          ...panel.current.querySelectorAll(
            'input:not([disabled]),button:not([disabled]),select:not([disabled]),textarea:not([disabled]),a[href],[tabindex]:not([tabindex="-1"])',
          ),
        ].filter((n) => n.offsetParent !== null);
        if (!nodes.length) return;
        const index = nodes.indexOf(document.activeElement);
        if (e.shiftKey && index <= 0) {
          e.preventDefault();
          nodes.at(-1).focus();
        } else if (!e.shiftKey && (index === nodes.length - 1 || index < 0)) {
          e.preventDefault();
          nodes[0].focus();
        }
      }
    };
    const closeEvent = () => {
      if (
        [...document.querySelectorAll('[role="dialog"]')].at(-1) ===
        panel.current
      )
        closeRef.current?.();
    };
    document.addEventListener("cage-close-modal", closeEvent);
    document.addEventListener("keydown", key, true);
    return () => {
      document.removeEventListener("keydown", key, true);
      document.removeEventListener("cage-close-modal", closeEvent);
      shown.delete(current);
      const next = topModal();
      // One that closes under another leaves the focus there too.
      if (next?.contains(document.activeElement)) return;
      previous?.focus?.();
      // One that opened under this one has its turn now.
      if (next && !next.contains(document.activeElement)) focusModal(next);
    };
  }, []);
  return (
    <div
      className={`modal-scrim${anchor ? " anchored-modal-scrim" : ""}`}
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose?.();
      }}
    >
      <section
        ref={panel}
        className={`modal ${wide ? "wide" : ""}`}
        role="dialog"
        aria-modal="true"
        aria-label={tr(title)}
      >
        <header className="modal-head">
          <h2>{icon}{tr(title)}</h2>
          {onClose && (
            <button
              className="icon-button close-modal"
              aria-label={tr("关闭面板")}
              onClick={onClose}
            >
              <X size={17} />
            </button>
          )}
        </header>
        {children}
        {footer && <footer className="modal-footer">{footer}</footer>}
      </section>
    </div>
  );
}
