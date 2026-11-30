import { translate } from "./message-catalog.mjs";

const restoreReasons = { busy: "共用历史仍在使用", unsafe: "路径不安全" };

// A batch restore swaps: what the original places hold now becomes a batch
// of its own. Places it could not restore are named with their reason.
export function batchRestoreNotice(res) {
  const missed = (res?.outcomes || []).filter((o) => o.status !== "restored" && o.path);
  if (res?.status === "partial" && missed.length) {
    const list = missed.map((o) => translate("{0}（{1}）", o.path, restoreReasons[o.reason] ? translate(restoreReasons[o.reason]) : o.reason || translate("未恢复"))).join(translate("、"));
    return translate("未恢复：{0}。恢复副本已保留。", list);
  }
  if (res?.status === "partial") return translate("部分资料未恢复，恢复副本已保留。");
  return res?.replaced_batch_id ? translate("已恢复；原位置的数据另存为一批恢复前资料。") : translate("已恢复这批重置前的数据。");
}
