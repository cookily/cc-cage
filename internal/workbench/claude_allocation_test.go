package workbench

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func allocationServer(t *testing.T, accounts ...claudeAccount) *Server {
	t.Helper()
	s := testServer(t)
	if err := s.saveClaudeAccounts(claudeAccountList{Accounts: accounts}); err != nil {
		t.Fatal(err)
	}
	return s
}

// The customer's only account was outside allocation, and `cage claude`
// said only 「暂无可分配的 Claude 账号」 (2026-11-30).
func TestOnlyUsableAccountIsUsedOutsideAllocation(t *testing.T) {
	only := claudeAccount{ID: strings.Repeat("a", 24), Source: "managed", Status: "ready", Email: "a@example.org", Label: "a@example.org"}
	s := allocationServer(t, only, claudeAccount{ID: strings.Repeat("b", 24), Source: "managed", Status: "signed_out", Email: "b@example.org", Label: "工作号"})
	if got, err := s.selectClaudeAccount("", false, ""); err != nil || got.ID != only.ID {
		t.Fatalf("only usable account: %+v %v", got, err)
	}
	// Exhausted, it still blocks, and the reason names the reset time.
	reset := time.Now().Add(2 * time.Hour).Unix()
	only.Quota = &claudeQuota{ObservedAt: time.Now().Unix(), FiveHour: &claudeWindow{UsedPercentage: 100, ResetsAt: reset}}
	s = allocationServer(t, only)
	_, err := s.selectClaudeAccount("", false, "")
	if !errors.Is(err, errNoClaudeAllocation) || !strings.Contains(err.Error(), "#01 额度用完，"+time.Unix(reset, 0).Format("01-02 15:04")+" 重置") {
		t.Fatalf("exhausted: %v", err)
	}
}

func TestNoAllocationNamesEachAccountWithoutEmail(t *testing.T) {
	s := allocationServer(t,
		claudeAccount{ID: strings.Repeat("a", 24), Source: "managed", Status: "signed_out", Email: "a@example.org", Label: "a@example.org"},
		claudeAccount{ID: strings.Repeat("b", 24), Source: "managed", Status: "changed", Email: "b@example.org", Label: "工作号"},
		claudeAccount{ID: strings.Repeat("c", 24), Source: "managed", Status: "ready", Email: "c@example.org"},
		claudeAccount{ID: strings.Repeat("d", 24), Source: "managed", Status: "ready", Email: "d@example.org"},
	)
	_, err := s.selectClaudeAccount("", false, "")
	if !errors.Is(err, errNoClaudeAllocation) {
		t.Fatalf("not an allocation error: %v", err)
	}
	text := err.Error()
	for _, want := range []string{
		"分配 Claude 账号失败，原因是 #01 需要登录；#02 工作号 登录身份已改变；#03 未参与分配；另有 1 个账号不可用。",
		"解决建议：在账号面板为 #01 授权 Code。",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %q", want, text)
		}
	}
	if strings.Contains(text, "@") {
		t.Fatalf("an email reached the message: %q", text)
	}
}
