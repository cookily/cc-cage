package workbench

import (
	"context"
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

// A verified shell login not added to scheduling is a choice the user may
// mean: the one account outside rotation is not picked silently (user,
// 2026-11-30); both are named instead.
func TestShellLoginNotAddedStillCountsAsAChoice(t *testing.T) {
	shell := claudeGuestSnapshot{LoggedIn: true, Email: "d@example.org", Organization: "home"}
	s := allocationServer(t,
		claudeAccount{ID: strings.Repeat("d", 24), Source: "default", Status: "ready", Email: shell.Email, Organization: "home"},
		claudeAccount{ID: strings.Repeat("f", 24), Source: "managed", Status: "ready", Email: "f@example.org"},
	)
	s.ready = true
	s.claudeAccounts.probe = func(_ context.Context, guest string) (claudeGuestSnapshot, error) {
		return shell, nil
	}
	_, err := s.selectClaudeAccount("", false, "")
	if !errors.Is(err, errNoClaudeAllocation) || !strings.Contains(err.Error(), "#01 未加入调度") || !strings.Contains(err.Error(), "#02 未参与分配") {
		t.Fatalf("both candidates must be named: %v", err)
	}
}

// A shell login already added to scheduling that can't be verified at this
// launch is named as unverified, not as one never added.
func TestJoinedShellLoginUnverifiedAtLaunch(t *testing.T) {
	s := allocationServer(t,
		claudeAccount{ID: strings.Repeat("d", 24), Source: "default", Status: "ready", Email: "d@example.org", Enabled: true},
		claudeAccount{ID: strings.Repeat("f", 24), Source: "managed", Status: "signed_out", Email: "f@example.org"},
	)
	s.ready = true
	s.claudeAccounts.probe = func(context.Context, string) (claudeGuestSnapshot, error) {
		return claudeGuestSnapshot{}, errors.New("probe timed out")
	}
	_, err := s.selectClaudeAccount("", false, "")
	if !errors.Is(err, errNoClaudeAllocation) || !strings.Contains(err.Error(), "#01 的普通终端登录未核验") || strings.Contains(err.Error(), "未加入调度") {
		t.Fatalf("a joined shell login is unverified, not unjoined: %v", err)
	}
}

// A joined shell login that can't be verified at this launch still blocks
// the silent pick of an account the user left out of rotation (cage-4d).
func TestJoinedUnverifiedShellLoginKeepsTheChoice(t *testing.T) {
	s := allocationServer(t,
		claudeAccount{ID: strings.Repeat("d", 24), Source: "default", Status: "ready", Email: "d@example.org", Enabled: true},
		claudeAccount{ID: strings.Repeat("f", 24), Source: "managed", Status: "ready", Email: "f@example.org"},
	)
	s.ready = true
	s.claudeAccounts.probe = func(context.Context, string) (claudeGuestSnapshot, error) {
		return claudeGuestSnapshot{}, errors.New("probe timed out")
	}
	_, err := s.selectClaudeAccount("", false, "")
	if !errors.Is(err, errNoClaudeAllocation) || !strings.Contains(err.Error(), "#01 的普通终端登录未核验") || !strings.Contains(err.Error(), "#02 未参与分配") {
		t.Fatalf("the account out of rotation must not be picked silently: %v", err)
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
