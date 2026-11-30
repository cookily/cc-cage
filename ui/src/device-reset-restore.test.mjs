import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { batchRestoreNotice } from "./device-reset-restore.mjs";
import { setMessages } from "./message-catalog.mjs";

test("a restore that swapped says where the newer data went", () => {
  assert.equal(batchRestoreNotice({ status: "ok", outcomes: [] }), "已恢复这批重置前的数据。");
  assert.equal(batchRestoreNotice({ status: "ok", replaced_batch_id: "a".repeat(32), outcomes: [{ id: "claude_code", path: "~/.claude", status: "restored", replaced: true }] }),
    "已恢复；原位置的数据另存为一批恢复前资料。");
});

test("a partial restore names each place it left and why", () => {
  const res = {
    status: "partial",
    outcomes: [
      { id: "claude_code", path: "~/.claude", status: "skipped", reason: "busy" },
      { id: "system_traces", path: "~/.bash_history", status: "restored" },
      { id: "browser_profile", path: "/home/robin19/profile", status: "error", reason: "Permission denied" },
    ],
  };
  assert.equal(batchRestoreNotice(res), "未恢复：~/.claude（共用历史仍在使用）、/home/robin19/profile（Permission denied）。恢复副本已保留。");
  assert.equal(batchRestoreNotice({ status: "partial", outcomes: [] }), "部分资料未恢复，恢复副本已保留。");
});

test("the restore notices have English", (t) => {
  t.after(() => setMessages({}));
  setMessages(JSON.parse(readFileSync(new URL("./locales/en.json", import.meta.url), "utf8")));
  assert.equal(batchRestoreNotice({ status: "partial", outcomes: [{ path: "~/.claude", status: "skipped", reason: "busy" }, { path: "~/.claude.json", status: "skipped", reason: "unsafe" }] }),
    "Not restored: ~/.claude (shared history still in use), ~/.claude.json (unsafe path). The restore copy was kept.");
  assert.equal(batchRestoreNotice({ status: "ok", replaced_batch_id: "b".repeat(32) }),
    "Restored. The data that was in those places is kept as a batch of pre-restore data.");
});
