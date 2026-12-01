import { useLayoutEffect } from "react";

// Places a position:fixed popup under its anchor button, right edges aligned,
// or above the button when there is no room below. The popup is placed again
// whenever its size changes (a list opening inside it, a second step).
// It writes left/top/visibility on the element directly, before paint, so the
// popup can take focus in the same commit; give it visibility:hidden in CSS.
export function useAnchoredPlacement(ref, anchor) {
  useLayoutEffect(() => {
    const element = ref.current;
    if (!element || !anchor?.isConnected) return undefined;
    const place = () => {
      if (!anchor.isConnected) return;
      const box = anchor.getBoundingClientRect();
      const { width, height } = element.getBoundingClientRect();
      const left = Math.max(8, Math.min(box.right - width, window.innerWidth - width - 8));
      const below = box.bottom + 6;
      const top = below + height <= window.innerHeight - 8 ? below : Math.max(8, box.top - height - 6);
      element.style.left = `${Math.round(left)}px`;
      element.style.top = `${Math.round(top)}px`;
      element.style.visibility = "visible";
    };
    place();
    const observer = new ResizeObserver(place);
    observer.observe(element);
    // The button can still be moving when the menu opens (a keyboard shortcut
    // right after the sidebar starts collapsing), so follow it briefly.
    const until = performance.now() + 400;
    let frame = 0;
    const follow = () => {
      place();
      if (performance.now() < until) frame = requestAnimationFrame(follow);
    };
    frame = requestAnimationFrame(follow);
    return () => {
      observer.disconnect();
      cancelAnimationFrame(frame);
    };
  }, [ref, anchor]);
}

// What is about to open over the menus: "settings" or a "dialog". Menus are
// above both, so they close first; a popup that asks for confirmation itself
// stays under its dialog. The event comes from the dialog, so that a popup can
// tell its own.
export function closeMenus(opening, dialog = document) {
  dialog.dispatchEvent(new CustomEvent("cage-close-menus", { detail: opening, bubbles: true }));
}

// Ctrl+W closes one layer. An open menu is above the page it was opened on, so
// it hears the command first and keeps it. Returns what stops listening.
export function onCloseCommand(close) {
  const command = (event) => {
    event.stopImmediatePropagation();
    close();
  };
  document.addEventListener("cage-close-modal", command, true);
  return () => document.removeEventListener("cage-close-modal", command, true);
}

// Returns what stops listening.
export function onCloseMenus(close) {
  document.addEventListener("cage-close-menus", close);
  return () => document.removeEventListener("cage-close-menus", close);
}
