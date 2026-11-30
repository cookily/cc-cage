package workbench

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
)

const (
	claudePanelLease    = 30 * time.Second
	claudeUsageInterval = time.Minute
)

var errClaudeUsageBusy = errors.New("正在检查其他账号的额度，请稍后重试")

var errClaudeHistorySwitching = errors.New("该账号正在切换历史保存方式，请稍后重试")

var errClaudeDataMoving = errors.New("正在换机或恢复 Claude 资料，请稍后重试")

func claudeUsageDue(checked int64) bool {
	return checked == 0 || time.Since(time.Unix(checked, 0)) >= claudeUsageInterval
}

type claudeUsageCall struct {
	done chan struct{}
	err  error
}

type claudeUsageTarget struct {
	id, guest, subject string
}

// Only opening a visible account panel starts a batch. It uses one worker,
// leaving one slot available for an explicit refresh. Reading panel snapshots
// can keep an existing batch alive but never starts another one.
func (s *Server) startClaudePanelUsage(list claudeAccountList) {
	if s.usageAvailability() != nil {
		return
	}
	epoch, unlocked := s.account.access()
	if !unlocked {
		return
	}
	m := &s.claudeAccounts
	m.mu.Lock()
	m.panelUntil = time.Now().Add(claudePanelLease)
	if m.panelRunning {
		m.mu.Unlock()
		return
	}
	var targets []claudeUsageTarget
	for _, a := range list.Accounts {
		if a.CodeUnlinked || a.Status != "ready" || a.Email == "" || !claudeUsageDue(a.UsageCheckedAt) {
			continue
		}
		subject := claudeIdentityHash(a.Email, a.Organization)
		if a.Source == "default" && (m.defaultError != nil || m.defaultReading.subject() != subject) {
			continue
		}
		targets = append(targets, claudeUsageTarget{a.ID, a.guestID(), subject})
	}
	if len(targets) == 0 {
		m.mu.Unlock()
		return
	}
	m.panelRunning = true
	m.mu.Unlock()
	ctx, finish, err := s.beginActivity(epoch)
	if err != nil {
		m.mu.Lock()
		m.panelRunning = false
		m.mu.Unlock()
		return
	}
	go func() {
		defer finish()
		defer func() { m.mu.Lock(); m.panelRunning = false; m.mu.Unlock() }()
		for i := 0; i < len(targets); {
			m.mu.Lock()
			visible := time.Now().Before(m.panelUntil)
			m.mu.Unlock()
			if !visible || ctx.Err() != nil || s.usageAvailability() != nil {
				return
			}
			if err := s.checkClaudeUsage(ctx, targets[i], true); !errors.Is(err, errClaudeUsageBusy) {
				i++
				continue
			}
			m.mu.Lock()
			var done <-chan struct{}
			for _, call := range m.usageActive {
				done = call.done
				break
			}
			m.mu.Unlock()
			if done != nil {
				select {
				case <-ctx.Done():
					return
				case <-done:
				}
			}
		}
	}()
}

func (s *Server) usageAvailability() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.guestUpdateRequired:
		return errors.New("请先同步环境组件后再查询额度")
	case s.closing || !s.ready:
		return errors.New("请先启动环境后再查询额度")
	case s.networkPaused:
		return errors.New("网络已暂停，恢复连接后可查询订阅额度")
	default:
		return nil
	}
}

func (s *Server) refreshClaudeUsage(ctx context.Context, input claudeAccountInput) error {
	if err := s.usageAvailability(); err != nil {
		return err
	}
	if input.Action == "refresh_default" {
		current, _, err := s.inspectClaudeDefault(ctx, true)
		if err != nil {
			return err
		}
		if input.Identity == "" || current.subject() != input.Identity {
			return errors.New("默认登录身份已经变化，请刷新账号面板")
		}
		return s.checkClaudeUsage(ctx, claudeUsageTarget{guest: "default", subject: input.Identity}, false)
	}
	m := &s.claudeAccounts
	m.mu.Lock()
	list, err := s.loadClaudeAccounts()
	m.mu.Unlock()
	if err != nil {
		return err
	}
	a := list.find(input.ID)
	if a == nil {
		return errors.New("未找到要检查的账号")
	}
	if a.CodeUnlinked {
		return errors.New("Code 待授权")
	}
	if a.Email == "" {
		if err = s.refreshClaudeAccount(ctx, input.ID); err != nil {
			return err
		}
		m.mu.Lock()
		list, err = s.loadClaudeAccounts()
		m.mu.Unlock()
		if err != nil {
			return err
		}
		a = list.find(input.ID)
		if a == nil || a.Email == "" {
			return errors.New("尚未检测到此账号的有效订阅登录")
		}
	}
	return s.checkClaudeUsage(ctx, claudeUsageTarget{a.ID, a.guestID(), claudeIdentityHash(a.Email, a.Organization)}, false)
}

func (s *Server) checkClaudeUsage(parent context.Context, target claudeUsageTarget, automatic bool) error {
	if err := s.usageAvailability(); err != nil {
		return err
	}
	epoch, unlocked := s.account.access()
	if !unlocked {
		return errClaudeAccessLost
	}
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	stop := context.AfterFunc(epoch, cancel)
	defer func() { stop(); cancel() }()
	m := &s.claudeAccounts
	m.mu.Lock()
	if call := m.usageActive[target.subject]; call != nil {
		m.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-call.done:
			return call.err
		}
	}
	if m.dataHold {
		m.mu.Unlock()
		return errClaudeDataMoving
	}
	if m.historySwitch != "" && m.historySwitch == target.subject {
		// The check would hold the folders being remounted.
		m.mu.Unlock()
		return errClaudeHistorySwitching
	}
	list, err := s.loadClaudeAccounts()
	if err != nil {
		m.mu.Unlock()
		return err
	}
	owner := s.usageOwner(list, target)
	if owner == nil {
		m.mu.Unlock()
		return errors.New("账号来源或身份已变化，请刷新面板")
	}
	if automatic && !claudeUsageDue(owner.UsageCheckedAt) {
		m.mu.Unlock()
		return nil
	}
	if len(m.usageActive) >= 2 {
		m.mu.Unlock()
		return errClaudeUsageBusy
	}
	if m.usageActive == nil {
		m.usageActive = make(map[string]*claudeUsageCall)
	}
	call := &claudeUsageCall{done: make(chan struct{})}
	m.usageActive[target.subject] = call
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.usageActive, target.subject)
		call.err = err
		close(call.done)
		m.mu.Unlock()
	}()
	probe := m.usageProbe
	if probe == nil {
		probe = s.readClaudeGuestUsage
	}
	reading, probeErr := probe(ctx, target.guest, target.subject)
	otherAccount := reading.email() != "" && !reading.matches(target.subject) && reading.UsageStatus != "error" && reading.UsageStatus != "unverified"
	if probeErr == nil && (reading.UsageStatus == "identity_changed" || otherAccount) {
		reading = s.confirmAccountChange(ctx, target.guest, target.subject, reading)
	}
	if epoch.Err() != nil {
		err = errClaudeAccessLost
		return err
	}
	if parent.Err() != nil {
		err = parent.Err()
		return err
	}
	if err = s.usageAvailability(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if epoch.Err() != nil {
		err = errClaudeAccessLost
		return err
	}
	if parent.Err() != nil {
		err = parent.Err()
		return err
	}
	list, err = s.loadClaudeAccounts()
	if err != nil {
		return err
	}
	owner = s.usageOwner(list, target)
	if owner == nil {
		err = errors.New("账号来源或身份已变化，未记录此次额度")
		return err
	}
	now := time.Now()
	status, reason := reading.UsageStatus, ""
	switch {
	case probeErr != nil || status == "error":
		status = "error"
	case status == "unverified":
		// A read that named no account leaves the account as it was.
		reason = reading.Reason
	case status == "identity_changed":
		// Confirmed by a second, complete read (confirmAccountChange).
		reason = reading.Reason
		owner.Status = "changed"
		if target.guest == "default" {
			m.defaultChecked = time.Time{}
		}
	case !reading.matches(target.subject):
		status, reason = "unverified", "missing_email"
	case status == "reported" || status == "partial" || status == "cached":
		owner.mergeQuota(reading.Quota, now)
	case status == "unavailable" || status == "not_applicable":
	default:
		status = "error"
	}
	if status == "unverified" || status == "identity_changed" {
		diagnostics.Log("warn", "accounts", fmt.Sprintf("usage identity check for account %s: %s (reason %s, stage %s)",
			shortAccountID(owner.ID), status, reason, reading.Stage))
	}
	if status != "error" && status != "identity_changed" && status != "unverified" {
		owner.Status = "ready"
		if reading.Plan != "" {
			owner.Plan = reading.Plan
		}
	}
	owner.UsageStatus, owner.UsageReason, owner.UsageCheckedAt = status, reason, now.Unix()
	if target.id != "" || list.bySubject(target.subject) == owner {
		err = s.saveClaudeAccounts(list)
	}
	return err
}

// Under the manager lock, resolve only the original guest source and identity.
func (s *Server) usageOwner(list claudeAccountList, target claudeUsageTarget) *claudeAccount {
	if a := list.bySubject(target.subject); a != nil {
		// A Desktop-only identity has no Code login to read or record (#970).
		if !a.CodeUnlinked && a.guestID() == target.guest && (target.id == "" || target.id == a.ID) {
			return a
		}
		return nil
	}
	return nil
}

// claudeChangeConfirmDelay separates the two reads that must both name
// another account before Cage takes one out of allocation. A single read
// can catch the CLI mid-refresh or without its profile (2026-11-30).
var claudeChangeConfirmDelay = 3 * time.Second

// confirmAccountChange reads the identity again after a usage check reported
// another account. Only a second complete read of a different account is a
// change; anything else leaves the account unverified and unchanged.
func (s *Server) confirmAccountChange(ctx context.Context, guest, subject string, first claudeGuestSnapshot) claudeGuestSnapshot {
	unverified := claudeGuestSnapshot{UsageStatus: "unverified", Reason: "unconfirmed", Stage: first.Stage}
	select {
	case <-ctx.Done():
		return unverified
	case <-time.After(claudeChangeConfirmDelay):
	}
	second, err := s.probeClaude(ctx, guest)
	if err != nil || ctx.Err() != nil || second.matches(subject) {
		return unverified
	}
	if second.email() == "" {
		unverified.Reason = "not_logged_in"
		return unverified
	}
	first.UsageStatus, first.Reason = "identity_changed", "other_account"
	return first
}

func shortAccountID(id string) string {
	return id[:min(6, len(id))]
}
