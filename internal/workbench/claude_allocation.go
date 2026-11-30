package workbench

import (
	"fmt"
	"strings"
	"time"
)

// usableClaudeAccount reports whether an account can start Claude Code now:
// signed in as itself, linked to Code, not logging in, and for the shell's
// own login, verified for this launch.
func usableClaudeAccount(a claudeAccount, logins map[string]bool, defaultSubject string) bool {
	if a.Status != "ready" || a.CodeUnlinked || logins[a.ID] {
		return false
	}
	return a.Source != "default" || defaultSubject != "" && defaultSubject == claudeIdentityHash(a.Email, a.Organization)
}

// onlyUsableClaudeAccount returns the one account that can run when it is
// the only one, even if it doesn't take part in automatic allocation: there
// is no choice left to make (2026-11-30). An exhausted quota still blocks.
func onlyUsableClaudeAccount(list claudeAccountList, logins map[string]bool, defaultSubject string, now time.Time) string {
	only := -1
	for i, a := range list.Accounts {
		// A shell login is a choice the user may mean, joined to scheduling
		// or not: when it can't be used at this launch (not joined, or not
		// verified this time), the other account isn't picked silently
		// (user, 2026-11-30); the error names both.
		if a.Source == "default" && a.Status == "ready" && !a.CodeUnlinked {
			return ""
		}
		if !usableClaudeAccount(a, logins, defaultSubject) {
			continue
		}
		if only >= 0 {
			return ""
		}
		only = i
	}
	if only < 0 {
		return ""
	}
	if _, eligible := list.Accounts[only].headroom(now); !eligible {
		return ""
	}
	return list.Accounts[only].ID
}

// claudeAllocationError names why no account could be assigned. It is still
// errNoClaudeAllocation for callers that handle that case.
type claudeAllocationError struct{ message string }

func (e claudeAllocationError) Error() string        { return e.message }
func (e claudeAllocationError) Is(target error) bool { return target == errNoClaudeAllocation }

// claudeAccountShownName is the account's list number, with the name the
// user gave it. An email is left out: the privacy mask can't hide it here.
func claudeAccountShownName(a claudeAccount) string {
	name := fmt.Sprintf("#%02d", a.Number)
	if label := strings.TrimSpace(a.Label); label != "" && !strings.Contains(label, "@") {
		name += " " + label
	}
	return name
}

// exhaustedUntil is the reset time of a fully used window, or zero.
func (a claudeAccount) exhaustedUntil(now time.Time) int64 {
	if a.Quota == nil {
		return 0
	}
	var until int64
	for _, w := range []*claudeWindow{a.Quota.FiveHour, a.Quota.SevenDay} {
		if validClaudeWindow(w) && w.UsedPercentage >= 100 && w.ResetsAt > now.Unix() && w.ResetsAt > until {
			until = w.ResetsAt
		}
	}
	return until
}

// noClaudeAllocation explains, account by account, why none could start,
// and gives the one action that helps first.
// joined holds each shell login's stored 「加入调度」 choice: the caller's
// view turns an unverified one off for this launch only.
func noClaudeAllocation(list claudeAccountList, logins, joined map[string]bool, defaultSubject string, now time.Time) error {
	var reasons []string
	advice, blocked := "", 0
	note := func(text, action string) {
		blocked++
		if len(reasons) < 3 {
			reasons = append(reasons, text)
		}
		if advice == "" {
			advice = action
		}
	}
	for _, a := range list.Accounts {
		name := claudeAccountShownName(a)
		switch {
		case a.CodeUnlinked:
			note(fmt.Sprintf("%s 未授权 Code", name), fmt.Sprintf("在账号面板为 %s 授权 Code", name))
		case logins[a.ID]:
			note(fmt.Sprintf("%s 正在登录", name), "完成登录后重试")
		case a.Status == "changed":
			note(fmt.Sprintf("%s 登录身份已改变", name), fmt.Sprintf("在账号面板对 %s 点「检查状态」，仍未恢复时用原账号重新授权 Code", name))
		case a.Status == "duplicate":
			note(fmt.Sprintf("%s 与其他账号重复", name), fmt.Sprintf("在账号面板为 %s 登录另一个账号", name))
		case a.Status != "ready":
			note(fmt.Sprintf("%s 需要登录", name), fmt.Sprintf("在账号面板为 %s 授权 Code", name))
		case a.Source == "default" && !joined[a.ID]:
			note(fmt.Sprintf("%s 未加入调度", name), fmt.Sprintf("在账号面板为 %s 点「加入调度」", name))
		case a.Source == "default" && !usableClaudeAccount(a, logins, defaultSubject):
			note(fmt.Sprintf("%s 的普通终端登录未核验", name), fmt.Sprintf("在账号面板对 %s 点「检查状态」", name))
		case a.exhaustedUntil(now) > 0:
			note(fmt.Sprintf("%s 额度用完，%s 重置", name, time.Unix(a.exhaustedUntil(now), 0).Format("01-02 15:04")), "等待额度重置，或在账号面板添加账号")
		case !a.Enabled:
			note(fmt.Sprintf("%s 未参与分配", name), "在账号面板为要使用的账号打开「参与分配」")
		}
	}
	if len(reasons) == 0 {
		return errNoClaudeAllocation
	}
	if blocked > len(reasons) {
		reasons = append(reasons, fmt.Sprintf("另有 %d 个账号不可用", blocked-len(reasons)))
	}
	return claudeAllocationError{fmt.Sprintf("分配 Claude 账号失败，原因是 %s。解决建议：%s。", strings.Join(reasons, "；"), advice)}
}
