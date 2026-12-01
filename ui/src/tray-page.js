import { useEffect } from "react";
import { native, nativeAvailable } from "./api";
import { useTranslation } from "./interface-language.mjs";
import { isWindows } from "./platform.mjs";
import { createTray } from "./tray-state.mjs";

const tray = createTray((state) => {
  if (isWindows && nativeAvailable()) native("trayState", state).catch(() => {});
});
window.addEventListener("cage-tray-state", () => tray.repeat());

// The page holds the Windows tray while state is set (tray-state.mjs); null
// while another page is up. status and network are catalog keys.
export function useTrayState(state) {
  const tr = useTranslation();
  const text = state ? JSON.stringify({ ...state, status: tr(state.status || ""), network: tr(state.network || "") }) : "";
  useEffect(() => (text ? tray.hold(JSON.parse(text)) : undefined), [text]);
}

// For a page that is not a function component.
export function TrayPage({ state }) {
  useTrayState(state);
  return null;
}
