import React, { useLayoutEffect, useRef } from "react";
import { createPortal } from "react-dom";
import { Check } from "lucide-react";
import { useAnchoredPlacement } from "./menu-placement.mjs";
import "./popup-menu.css";

// A menu under the button that opened it, drawn like the project menu: right
// edge on the button's right edge, above it when there is no room below.
// Closes on a click elsewhere, Escape, Tab, scrolling the page or resizing.
export function PopupMenu({ anchor, label, onClose, className = "", children }) {
  const node = useRef(null);
  const closeRef = useRef(onClose);
  closeRef.current = onClose;
  // Placed again when its content changes size (a list appearing inside).
  useAnchoredPlacement(node, anchor);

  useLayoutEffect(() => {
    const element = node.current;
    if (!element || !anchor?.isConnected) {
      closeRef.current();
      return undefined;
    }
    const dismiss = (restoreFocus) => {
      if (restoreFocus && anchor.isConnected) anchor.focus();
      closeRef.current();
    };
    const outside = (event) => {
      if (!element.contains(event.target) && !anchor.contains(event.target)) dismiss(false);
    };
    const keydown = (event) => {
      if (event.defaultPrevented) return;
      if (event.key === "Escape") {
        event.preventDefault();
        event.stopPropagation();
        dismiss(true);
      } else if (event.key === "Tab" && element.contains(document.activeElement)) {
        // Focus goes back to the button first, so Tab continues from there.
        dismiss(true);
      } else if (element.contains(document.activeElement)) {
        moveFocus(element, event);
      }
    };
    const scroll = (event) => {
      if (!element.contains(event.target)) dismiss(false);
    };
    const close = () => dismiss(false);
    document.addEventListener("click", outside, true);
    document.addEventListener("keydown", keydown);
    document.addEventListener("scroll", scroll, true);
    document.addEventListener("cage-close-modal", close);
    window.addEventListener("resize", close);
    return () => {
      document.removeEventListener("click", outside, true);
      document.removeEventListener("keydown", keydown);
      document.removeEventListener("scroll", scroll, true);
      document.removeEventListener("cage-close-modal", close);
      window.removeEventListener("resize", close);
    };
  }, [anchor]);

  // Runs after the placement above, so the menu is visible and can take focus.
  useLayoutEffect(() => {
    focusChecked(node.current);
  }, [anchor]);

  return createPortal(
    <div ref={node} role="menu" aria-label={label} className={`popup-menu ${className}`}>
      {children}
    </div>,
    document.body,
  );
}

// Arrow keys, Home and End move between the enabled buttons of a popup.
export function moveFocus(element, event) {
  if (!["ArrowDown", "ArrowUp", "Home", "End"].includes(event.key)) return;
  event.preventDefault();
  const items = [...element.querySelectorAll("button:not(:disabled)")];
  if (!items.length) return;
  const index = items.indexOf(document.activeElement);
  const next = event.key === "Home" ? 0
    : event.key === "End" ? items.length - 1
    : (index + (event.key === "ArrowDown" ? 1 : -1) + items.length) % items.length;
  items[next]?.focus();
}

// Opening a popup focuses its checked item, or else its first button.
export function focusChecked(element) {
  const target = element?.querySelector('[aria-checked="true"]:not(:disabled)') || element?.querySelector("button:not(:disabled)");
  target?.focus({ preventScroll: true });
  target?.scrollIntoView?.({ block: "nearest" });
}

// One choice of a group; role "radio" outside a menu, "menuitemradio" in one.
export function RadioItem({ checked, disabled, title, value, role = "menuitemradio", onSelect, children }) {
  return <button type="button" role={role} aria-checked={checked} className="popup-menu-item"
    data-value={value} disabled={disabled} title={title} onClick={() => { if (!checked) onSelect(); }}>
    <span>{children}</span>
    {checked && <Check size={14} aria-hidden="true" />}
  </button>;
}

export function MenuGroup({ label, role = "group", title, children }) {
  return <div role={role} aria-label={label} className="popup-menu-group">
    <div className="popup-menu-label" aria-hidden="true" title={title}>{label}</div>
    {children}
  </div>;
}
