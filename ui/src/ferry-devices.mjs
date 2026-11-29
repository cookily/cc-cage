// The computers signed in to a Ferry account limited to a number of them
// (409 device_limit, internal/workbench/ferry_revoke.go), as the dialog of a
// refused sign-in lists them: online first, then the most recently seen.

const pad = (n) => String(n).padStart(2, "0");

// seenAt is when a computer last reported: the time today, the date and the
// time this year, else the full date.
export function seenAt(seconds, now = new Date()) {
  const d = new Date(seconds * 1000);
  const time = `${pad(d.getHours())}:${pad(d.getMinutes())}`;
  if (d.toDateString() === now.toDateString()) return time;
  const date = `${d.getMonth() + 1}-${pad(d.getDate())}`;
  return d.getFullYear() === now.getFullYear() ? `${date} ${time}` : `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
}

// deviceState is a computer's state for the list: [text, ...values].
export function deviceState(device, now = new Date()) {
  if (device.online) return ["在线"];
  if (device.last_seen > 0) return ["最后在线 · {0}", seenAt(device.last_seen, now)];
  return ["从未在线"];
}

// sortDevices: online first, then by when last seen, newest first.
export function sortDevices(devices) {
  return [...(devices || [])].sort((a, b) => Number(Boolean(b.online)) - Number(Boolean(a.online)) || (b.last_seen || 0) - (a.last_seen || 0));
}
