// What a notice (notice.jsx) shows. Pure so it can be tested without React.

const states = { error: "fail", success: "done", busy: "busy", info: "info" };

// noticeState is the notice's icon: "fail", "busy", "done" or "info". Without
// a tone the text decides; most come from the backend or the desktop apps.
export function noticeState(text, tone = "") {
  if (states[tone]) return states[tone];
  if (/^正在/.test(text)) return "busy";
  if (/失败|未能|无法|不能|未完成|未收到|未就绪|尚未|没有可|不支持|不存在|超时|错误|请.*重试|fail|couldn't|can't|unable|error|try again/i.test(text)) return "fail";
  if (/已(复制|粘贴|传递|保存|刷新|恢复|交给)|(copied|pasted|saved|restored|refreshed)\b/i.test(text)) return "done";
  return "info";
}

// noticeParts splits a notice at its first line break: what happened, and
// under it the rest. Most have only the first part.
export function noticeParts(text) {
  const [title, ...rest] = String(text).split("\n");
  return { title, body: rest.join(" ").trim() };
}

// How long a notice stays, in ms: a failure takes longer to read and may need
// something done, a success only confirms what was just done.
export const noticeTime = (state) => ({ fail: 10_000, done: 2500 })[state] ?? 4500;
