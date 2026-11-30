package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
)

// One conversation history for all accounts (user decision, 2026-11-30).
// In the environment, an account's projects/ and file-history/ are bind
// mounts of ~/.claude's (claude-account share_history), so every login and
// every entry point (workbench, cage claude, cage run, a shell's claude)
// lists and resumes the same conversations. An account set to keep its
// history separate (HistoryIsolated) keeps its own folders.

// claudeHistorySync is how often the controller makes the environment's
// mounts match the account list; launches also mount on their own.
const claudeHistorySync = 10 * time.Minute

// historyAccounts splits the accounts whose history lives in their own
// directory into shared and separate ones. The shell login is the shared
// folder itself, and a Desktop-only identity has no Code history.
func (list claudeAccountList) historyAccounts() (shared, separate []string) {
	for _, a := range list.Accounts {
		if a.Source != "managed" || a.CodeUnlinked || !validClaudeGuestID(a.guestID()) || a.guestID() == "default" {
			continue
		}
		if a.HistoryIsolated {
			separate = append(separate, a.guestID())
		} else {
			shared = append(shared, a.guestID())
		}
	}
	return shared, separate
}

// runHistoryCommand runs a claude-account history mode for these guest
// profiles and returns each one's result ("shared", "isolated", "absent",
// "failed").
func (s *Server) runHistoryCommand(ctx context.Context, mode string, guests []string) (map[string]string, error) {
	if hook := s.claudeAccounts.historyCommand; hook != nil {
		return hook(ctx, mode, guests)
	}
	data, err := s.guest(ctx, "exec /usr/local/libexec/claude-account "+mode+" "+strings.Join(guests, " "))
	if err != nil {
		return nil, err
	}
	var result map[string]string
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, errors.New("environment components predate the shared history")
	}
	return result, nil
}

// startHistorySync runs syncSharedHistory in the background, one at a time:
// a first merge can take a while and must not hold up the monitor loop.
func (s *Server) startHistorySync() {
	if !s.historySyncing.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer s.historySyncing.Store(false)
		s.syncSharedHistory()
	}()
}

// syncSharedHistory mounts the shared history for every account that uses
// it and keeps the others separate. Failures leave folders as they were.
func (s *Server) syncSharedHistory() {
	m := &s.claudeAccounts
	m.historyMu.Lock()
	defer m.historyMu.Unlock()
	m.mu.Lock()
	list, err := s.loadClaudeAccounts()
	m.mu.Unlock()
	if err != nil {
		return
	}
	shared, separate := list.historyAccounts()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for mode, guests := range map[string][]string{"history-share": shared, "history-isolate": separate} {
		if len(guests) == 0 {
			continue
		}
		result, err := s.runHistoryCommand(ctx, mode, guests)
		if err != nil {
			diagnostics.Log("warn", "accounts", fmt.Sprintf("shared history %s: %v", mode, err))
			continue
		}
		for guest, state := range result {
			if state == "failed" {
				diagnostics.Log("warn", "accounts", fmt.Sprintf("shared history for account %s stays private", shortAccountID(guest)))
			}
		}
	}
}

// holdClaudeData keeps every account command off ~/.claude and the account
// folders while a device reset or a restore moves them (11-30: an account
// folder came back seconds after a reset, so the restore skipped it). The
// history sync and switches wait on historyMu, shell login reads on the
// default gate, other reads and quota checks are refused, and the ones
// already running are waited for (up to 20 s).
func (s *Server) holdClaudeData(ctx context.Context) (release func()) {
	m := &s.claudeAccounts
	m.historyMu.Lock()
	m.mu.Lock()
	m.dataHold = true
	if m.defaultGate == nil {
		m.defaultGate = make(chan struct{}, 1)
	}
	gate := m.defaultGate
	m.mu.Unlock()
	wait, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	gated := false
	select {
	case gate <- struct{}{}: // a shell login read in progress has ended
		gated = true
	case <-wait.Done():
	}
	for wait.Err() == nil {
		m.mu.Lock()
		busy := len(m.usageActive) > 0 || len(m.refreshing) > 0
		m.mu.Unlock()
		if !busy {
			break
		}
		select {
		case <-wait.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
	return func() {
		m.mu.Lock()
		m.dataHold = false
		m.mu.Unlock()
		if gated {
			<-gate
		}
		m.historyMu.Unlock()
	}
}

// dataMoving refuses an account read while a device reset or a restore
// moves the Claude data. It does not wait: holdClaudeData waits for reads
// already running, and one waiting here would hold it up. A refused read is
// a misread, which changes no account; the restore reads all again after.
func (m *claudeAccountManager) dataMoving() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dataHold {
		return errClaudeDataMoving
	}
	return nil
}

// afterClaudeDataRestore mounts the shared history for the account folders
// a restore put back and reads every account again, so accounts the reset
// signed out show as signed in without waiting for the next poll.
func (s *Server) afterClaudeDataRestore() {
	if s.historySyncing.CompareAndSwap(false, true) {
		s.syncSharedHistory()
		s.historySyncing.Store(false)
	}
	m := &s.claudeAccounts
	m.mu.Lock()
	list, err := s.loadClaudeAccounts()
	m.mu.Unlock()
	if err != nil {
		return
	}
	for _, a := range list.Accounts {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		if err := s.refreshClaudeAccount(ctx, a.ID); err != nil {
			diagnostics.Log("warn", "accounts", fmt.Sprintf("read account %s after a restore: %v", shortAccountID(a.ID), err))
		}
		cancel()
	}
}

// setClaudeHistory switches an account between the shared history and its
// own folders. The folders are remounted, so nothing may be using them.
func (s *Server) setClaudeHistory(ctx context.Context, id string, isolated *bool) error {
	if isolated == nil || !validClaudeID(id) {
		return errors.New("请选择要切换的账号和历史保存方式")
	}
	s.mu.Lock()
	ready := s.ready && !s.closing
	s.mu.Unlock()
	if !ready {
		return errors.New("请先启动环境，再切换历史保存方式")
	}
	// op keeps terminals from starting meanwhile. The account lock is not
	// held across the guest command: joining can merge a large history.
	if !s.op.TryLock() {
		return errors.New("环境正在处理其他操作，请稍后重试")
	}
	defer s.op.Unlock()
	m := &s.claudeAccounts
	m.historyMu.Lock()
	defer m.historyMu.Unlock()
	m.mu.Lock()
	list, err := s.loadClaudeAccounts()
	m.mu.Unlock()
	if err != nil {
		return err
	}
	a := list.find(id)
	if a == nil {
		return errors.New("未找到 Claude 账号，请刷新面板")
	}
	if a.Source != "managed" || a.CodeUnlinked {
		return errors.New("普通终端登录和只登录 Desktop 的账号没有单独的历史目录")
	}
	if a.HistoryIsolated == *isolated {
		return nil
	}
	for _, session := range s.terminals.snapshot() {
		if session["claude_account_id"] == id && session["closed"] == false {
			return errors.New("请先结束该账号的终端，再切换历史保存方式")
		}
	}
	if s.activeAccountRuns()[id] > 0 {
		return errors.New("请等待该账号的 CLI 任务结束，再切换历史保存方式")
	}
	mode, want := "history-join", "shared"
	if *isolated {
		mode, want = "history-isolate", "isolated"
	}
	// A quota check runs the CLI on the account's folders, which keeps them
	// from being unmounted (2026-11-30: 4 of 24 switches failed beside one):
	// none starts now, and a running one is waited for.
	subject := claudeIdentityHash(a.Email, a.Organization)
	m.mu.Lock()
	m.historySwitch = subject
	call := m.usageActive[subject]
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.historySwitch = ""
		m.mu.Unlock()
	}()
	if call != nil {
		select {
		case <-call.done:
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Second):
		}
	}
	guest := a.guestID()
	result, err := s.runHistoryCommand(ctx, mode, []string{guest})
	if err != nil || result[guest] != want && result[guest] != "absent" {
		diagnostics.Log("warn", "accounts", fmt.Sprintf("switch history of account %s to %s: %v %v", shortAccountID(id), want, result, err))
		if result[guest] == "busy" {
			// The helper put the folders back as they were.
			return errors.New("切换历史保存方式失败，原因是该账号的历史目录正被占用，例如额度查询或 CLI 任务。解决建议：稍后重试")
		}
		return errors.New("切换历史保存方式失败，原因是未能更改该账号的历史目录。解决建议：重启环境后重试")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	list, err = s.loadClaudeAccounts()
	if err != nil {
		return err
	}
	if a = list.find(id); a == nil || a.guestID() != guest {
		return errors.New("账号已变化，请刷新面板后重试")
	}
	a.HistoryIsolated = *isolated
	return s.saveClaudeAccounts(list)
}

// preferDiscovered picks, among copies of one conversation that the shared
// history shows under several accounts, the one the record should follow:
// a running or connected copy, then the record's own directory, then an
// account that can run it, then the first.
func preferDiscovered(items []terminalConversation, record *mobileRecord, list claudeAccountList) terminalConversation {
	best, bestScore := items[0], -1
	for _, item := range items {
		score := 0
		switch {
		case item.Connection != "" || item.Running:
			score = 4
		case record != nil && record.GuestConfig != "" && item.Config == record.GuestConfig:
			score = 3
		default:
			if selection, _ := matchDiscoveredAccount(list, item.Config); selection.ID != "" {
				if a := list.find(selection.ID); a != nil && a.Status == "ready" {
					score = 1
					if a.Enabled {
						score = 2 // in rotation, as the allocator would pick
					}
				}
			}
		}
		if score > bestScore {
			best, bestScore = item, score
		}
	}
	return best
}

// conversationRecords maps each conversation the workbench keeps a record
// of to that record: the account directory it ran in picks among the copies
// the shared history shows.
func (s *Server) conversationRecords() (map[string]*mobileRecord, error) {
	m := &s.mobileCLI
	m.mu.Lock()
	defer m.mu.Unlock()
	return s.conversationRecordsLocked()
}

// conversationRecordsLocked is conversationRecords with s.mobileCLI.mu held.
func (s *Server) conversationRecordsLocked() (map[string]*mobileRecord, error) {
	m := &s.mobileCLI
	known := map[string]*mobileRecord{}
	for id := range m.catalog {
		record, err := m.record(s.profile, id)
		if err != nil {
			return nil, err
		}
		known[record.CLIID] = record
		for _, execution := range record.Executions {
			known[execution.CLIID] = record
		}
	}
	return known, nil
}

// dedupeDiscovered keeps one entry per conversation.
func dedupeDiscovered(found []terminalConversation, known map[string]*mobileRecord, list claudeAccountList) []terminalConversation {
	groups := map[string][]terminalConversation{}
	var order []string
	for _, item := range found {
		if _, seen := groups[item.CLIID]; !seen {
			order = append(order, item.CLIID)
		}
		groups[item.CLIID] = append(groups[item.CLIID], item)
	}
	if len(order) == len(found) {
		return found
	}
	out := make([]terminalConversation, 0, len(order))
	for _, id := range order {
		out = append(out, preferDiscovered(groups[id], known[id], list))
	}
	return out
}
