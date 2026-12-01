package workbench

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
)

type accountProbeError struct {
	message  string
	cause    error
	exitCode int
}

func (e *accountProbeError) Error() string {
	if e.message != "" {
		return e.message
	}
	return "无法读取账号状态，请确认环境已启动并检查 Claude Code"
}
func (e *accountProbeError) Unwrap() error { return e.cause }

var errClaudeAccessLost = errors.New("Cage lite 已锁定，请先解锁")

type claudeAccountInput struct {
	ProxyNodeID *string `json:"proxy_node_id,omitempty"`
	// ProxyViaID goes with ProxyNodeID: the 前置 for that exit, "" for none.
	// Left out, the account keeps its 前置.
	ProxyViaID *string `json:"proxy_via_id,omitempty"`
	// ConfirmApply: the user agreed to the restart of the core that the new
	// route needs (errAccountRouteConfirm).
	ConfirmApply            bool              `json:"confirm_apply,omitempty"`
	DesktopDedicatedNetwork *bool             `json:"desktop_dedicated_network,omitempty"`
	Action                  string            `json:"action"`
	Identity                string            `json:"identity"`
	ID                      string            `json:"id"`
	Name                    *string           `json:"name,omitempty"`
	Label                   string            `json:"label"`
	Enabled                 *bool             `json:"enabled"`
	HandoffGroup            *string           `json:"handoff_group"`
	Scheduling              *claudeScheduling `json:"scheduling"`
	Order                   []string          `json:"order"`
	HistoryIsolated         *bool             `json:"history_isolated,omitempty"`
}

func (s *Server) listClaudeAccounts(w http.ResponseWriter, r *http.Request) {
	s.replyClaudeAccounts(w, r, "")
}

func (s *Server) replyClaudeAccounts(w http.ResponseWriter, r *http.Request, applyJob string) {
	if r.URL.Query().Get("panel") == "visible" {
		m := &s.claudeAccounts
		m.mu.Lock()
		if m.panelRunning {
			m.panelUntil = time.Now().Add(claudePanelLease)
		}
		m.mu.Unlock()
	}
	view, list, err := s.claudePanelView(r.Context())
	if err != nil {
		requestError(w, err)
		return
	}
	view.ApplyJob = applyJob
	jsonReply(w, view)
	s.pollClaudeAccounts(list)
}

func (s *Server) mutateClaudeAccounts(w http.ResponseWriter, r *http.Request) {
	var input claudeAccountInput
	if !readJSON(w, r, &input) {
		return
	}
	var err error
	applyJob := ""
	switch input.Action {
	case "login_exit":
		applyJob, err = s.applyLoginExit(input)
	case "join":
		err = s.joinClaudeDefault(r.Context(), input.Identity)
	case "cancel":
		_, err = s.cancelClaudeDraft(input.ID)
	case "delete":
		_, err = s.deleteClaudeAccount(r.Context(), input.ID)
	case "history":
		err = s.setClaudeHistory(r.Context(), input.ID, input.HistoryIsolated)
	case "usage_panel":
		view, list, viewErr := s.claudePanelView(r.Context())
		if viewErr != nil {
			requestError(w, viewErr)
			return
		}
		s.startClaudePanelUsage(list)
		m := &s.claudeAccounts
		m.mu.Lock()
		view.UsagePanelRunning = m.panelRunning
		m.mu.Unlock()
		jsonReply(w, view)
		return
	case "refresh", "refresh_default":
		err = s.refreshClaudeUsage(r.Context(), input)
	case "update", "scheduling":
		if input.ProxyNodeID != nil {
			s.op.Lock()
			defer s.op.Unlock()
		}
		restart := false
		m := &s.claudeAccounts
		m.mu.Lock()
		list, loadErr := s.loadClaudeAccounts()
		err = loadErr
		// Wait for a usage lookup on the previous route, then reload its result.
		for err == nil && input.ProxyNodeID != nil {
			a := list.find(input.ID)
			if a == nil {
				break
			}
			active := m.usageActive[claudeIdentityHash(a.Email, a.Organization)]
			if active == nil {
				break
			}
			m.mu.Unlock()
			select {
			case <-active.done:
			case <-r.Context().Done():
				return
			}
			m.mu.Lock()
			list, err = s.loadClaudeAccounts()
		}
		if err == nil && input.Action == "scheduling" {
			if input.Scheduling == nil || !input.Scheduling.valid() {
				err = errors.New("请选择有效的调度模式和切换授权")
			} else {
				list.Scheduling = *input.Scheduling
			}
			if err == nil && input.Order != nil {
				if len(input.Order) != len(list.Accounts) {
					err = errors.New("账号列表已变化，请刷新后排序")
				} else {
					ordered := make([]claudeAccount, 0, len(input.Order))
					seen := map[string]bool{}
					for _, id := range input.Order {
						a := list.find(id)
						if a == nil || seen[id] {
							err = errors.New("账号顺序无效")
							break
						}
						seen[id] = true
						ordered = append(ordered, *a)
					}
					if err == nil {
						list.Accounts = ordered
					}
				}
			}
		} else if err == nil {
			err = list.change(input)
			if err == nil && input.ProxyNodeID != nil {
				restart, err = s.setAccountNode(&list, input)
			}
		}
		if err == nil {
			err = s.saveClaudeAccounts(list)
		}
		m.mu.Unlock()
		// Saved first: the job applies the saved accounts. It runs once this
		// request lets go of the operation lock.
		if err == nil && restart {
			applyJob = s.applyAccountRoutesNow(true)
		}
	default:
		err = errors.New("未知 Claude 账号操作")
	}
	if err != nil {
		if errors.Is(err, errAccountRouteConfirm) {
			w.Header().Set("X-Cage-Recovery", accountRouteConfirm)
		}
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	s.replyClaudeAccounts(w, r, applyJob)
}

// Terminal admission holds op through publication. Cancellation must not
// remove a draft between selecting the login profile and publishing its PTY.
func (s *Server) cancelClaudeDraft(id string) (claudeAccountList, error) {
	if !validClaudeID(id) {
		return claudeAccountList{}, errors.New("未找到待撤销的账号")
	}
	// Deferred before the locks are taken, so the guest call runs after both
	// are released. The removed draft's directory is never handed out again.
	var discard string
	defer func() {
		if discard != "" {
			s.discardUnusedClaudeProfile(context.Background(), discard)
		}
	}()
	if !s.op.TryLock() {
		return claudeAccountList{}, errors.New("环境正在处理其他操作，请稍后重试")
	}
	defer s.op.Unlock()
	m := &s.claudeAccounts
	m.mu.Lock()
	defer m.mu.Unlock()
	list, err := s.loadClaudeAccounts()
	if err != nil {
		return list, err
	}
	a := list.find(id)
	if a == nil {
		return list, nil
	}
	if a.Email != "" {
		return list, errors.New("已绑定的账号可以暂停参与分配，不能撤销添加")
	}
	if m.refreshing[id] != nil {
		return list, errors.New("账号状态检查尚未结束，请稍后重试")
	}
	for _, session := range s.terminals.snapshot() {
		if session["claude_account_id"] == id && session["closed"] == false {
			return list, errors.New("请先结束该账号的登录或工作终端，再撤销添加")
		}
	}
	if s.accountDesktopsSupported() && s.vmRunning() {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		state, err := s.guest(ctx, "systemctl show --property=ActiveState --value desktop-"+id+".service")
		if err != nil {
			return list, errors.New("无法确认 Desktop 已关闭，请重新连接环境后再撤销账号")
		}
		switch strings.TrimSpace(string(state)) {
		case "inactive", "failed":
		default:
			return list, errors.New("请先关闭该账号的 Desktop，再撤销添加")
		}
	}
	if a.DesktopInstanceID != "" {
		delete(list.DesktopLabels, a.DesktopInstanceID)
	}
	guestID := a.guestID()
	list.Accounts = slices.DeleteFunc(list.Accounts, func(a claudeAccount) bool { return a.ID == id })
	if list.desktopCount() == 0 {
		list.DefaultDesktopRemoved = false
	}
	err = s.saveClaudeAccounts(list)
	if err == nil {
		delete(m.attempted, id)
		discard = guestID
	}
	return list, err
}

// A login that never signed in leaves the private directory the official CLI
// created for it. The guest helper archives the whole directory
// outside the active accounts, and leaves recognizable account data in place.
func (s *Server) discardUnusedClaudeProfile(ctx context.Context, guestID string) {
	if !validClaudeID(guestID) {
		return
	}
	discard := s.claudeAccounts.discardProfile
	if discard == nil {
		if !s.vmRunning() {
			return
		}
		discard = func(ctx context.Context, id string) error {
			_, err := s.guest(ctx, "exec /usr/local/libexec/claude-account discard-login "+id)
			return err
		}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := discard(ctx, guestID); err != nil {
		diagnostics.Log("warn", "accounts", fmt.Sprintf("discard unused claude login profile failed: %v", err))
	}
}

// Removes a Claude account from Cage's registry and scheduling while preserving
// guest CLI history and files. Refuses while terminals, mobile CLI turns,
// Desktop services, or network namespace processes are still using it.
func (s *Server) deleteClaudeAccount(ctx context.Context, id string) (claudeAccountList, error) {
	if !validClaudeID(id) {
		return claudeAccountList{}, errors.New("未找到待删除的账号")
	}
	if !s.op.TryLock() {
		return claudeAccountList{}, errors.New("环境正在处理其他操作，请稍后重试")
	}
	defer s.op.Unlock()
	m := &s.claudeAccounts
	m.mu.Lock()
	defer m.mu.Unlock()
	list, err := s.loadClaudeAccounts()
	if err != nil {
		return list, err
	}
	for {
		a := list.find(id)
		if a == nil {
			return list, nil
		}
		active := m.usageActive[claudeIdentityHash(a.Email, a.Organization)]
		if active == nil {
			break
		}
		m.mu.Unlock()
		select {
		case <-active.done:
		case <-ctx.Done():
			m.mu.Lock()
			return list, errors.New("账号状态检查尚未结束，请稍后重试")
		}
		m.mu.Lock()
		list, err = s.loadClaudeAccounts()
		if err != nil {
			return list, err
		}
	}
	a := list.find(id)
	if a == nil {
		return list, nil
	}
	if m.refreshing[id] != nil {
		return list, errors.New("账号状态检查尚未结束，请稍后重试")
	}
	for _, session := range s.terminals.snapshot() {
		if session["claude_account_id"] == id && session["closed"] == false {
			return list, errors.New("请先结束该账号的登录或工作终端，再删除账号")
		}
	}
	if s.activeAccountRuns()[id] > 0 {
		return list, errors.New("请等待该账号的 CLI 任务结束后再删除账号")
	}
	if s.accountDesktopsSupported() && s.vmRunning() {
		checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		desktopID := a.DesktopInstanceID
		if desktopID == "" {
			desktopID = a.ID
		}
		unit := "desktop-" + desktopID + ".service"
		if desktopID == "default" {
			unit = "desktop-session.service"
		}
		state, err := s.guest(checkCtx, "systemctl show --property=ActiveState --value "+unit)
		if err != nil {
			return list, errors.New("无法确认 Desktop 已关闭，请重新连接环境后再删除账号")
		}
		switch strings.TrimSpace(string(state)) {
		case "inactive", "failed":
		default:
			return list, errors.New("请先关闭该账号的 Desktop，再删除账号")
		}
		if a.ProxyNodeID != "" {
			if err := s.checkAccountNetworkIdle(checkCtx, a.ID, "无法确认账号进程状态，暂未删除账号", "该账号仍有后台进程，请结束后再删除账号"); err != nil {
				return list, err
			}
		}
	}
	removed := *a
	list.Accounts = slices.DeleteFunc(list.Accounts, func(item claudeAccount) bool { return item.ID == id })
	if removed.Email != "" {
		list.dismissDefault(claudeIdentityHash(removed.Email, removed.Organization))
	}
	if removed.DesktopInstanceID != "" && removed.DesktopInstanceID != "default" {
		delete(list.DesktopLabels, removed.DesktopInstanceID)
		for old, target := range list.DesktopRedirects {
			if old == removed.DesktopInstanceID || target == removed.DesktopInstanceID {
				delete(list.DesktopRedirects, old)
			}
		}
	}
	if list.desktopCount() == 0 {
		list.DefaultDesktopRemoved = false
	}
	err = s.saveClaudeAccounts(list)
	if err == nil {
		delete(m.attempted, id)
		delete(m.notices, id)
		if m.lastPick == id {
			m.lastPick = ""
		}
		for project, pick := range m.recent {
			if pick.id == id {
				delete(m.recent, project)
			}
		}
		if removed.ProxyNodeID != "" {
			s.stopAccountNetworkLink(id)
		}
	}
	return list, err
}

func (s *Server) claudeLoginActive(id string) bool {
	for _, session := range s.terminals.snapshot() {
		if session["kind"] == "claude-login" && session["claude_account_id"] == id && session["closed"] == false {
			return true
		}
	}
	return false
}

func (s *Server) recoverClaudePending(ctx context.Context, id string, force bool) error {
	m := &s.claudeAccounts
	m.mu.Lock()
	recent := time.Since(m.attempted[id]) < time.Minute
	m.mu.Unlock()
	if !force && recent {
		return nil
	}
	return s.refreshClaudeAccount(ctx, id)
}

func (s *Server) pollClaudeAccounts(list claudeAccountList) {
	s.pollClaudeAccountsFrom(list, false)
}

// claudePollInterval says whether and how often a poll reads an account.
// The panel keeps its pace for accounts in allocation. In the background,
// an account a misread took out (changed, signed out) is read every couple
// of minutes, a ready one only rarely: launches verify identity themselves.
func claudePollInterval(a claudeAccount, background bool) (time.Duration, bool) {
	switch {
	case a.CodeUnlinked:
		return 0, false
	case a.Status != "ready" && background:
		return claudeBackgroundRecheck, true
	case a.Status != "ready" && !a.Enabled:
		return claudeIdleRecheck, true
	case a.Source == "default" || !a.Enabled:
		return 0, false
	case background:
		return claudeBackgroundReadyRecheck, true
	default:
		return time.Minute, true
	}
}

func (s *Server) pollClaudeAccountsFrom(list claudeAccountList, background bool) {
	s.mu.Lock()
	ready := s.ready && !s.closing
	s.mu.Unlock()
	epoch, unlocked := s.account.access()
	if !unlocked || !ready || (len(list.Accounts) == 0 && list.PendingLogin == "") {
		return
	}
	now := time.Now()
	m := &s.claudeAccounts
	m.mu.Lock()
	if m.panelRunning || len(m.usageActive) > 0 || len(m.refreshing) > 0 || m.dataHold {
		m.mu.Unlock()
		return
	}
	id := ""
	var oldest time.Time
	for _, a := range list.Accounts {
		attempt := m.attempted[a.ID]
		interval, polled := claudePollInterval(a, background)
		if polled && m.usageActive[claudeIdentityHash(a.Email, a.Organization)] == nil && now.Sub(attempt) >= interval && (id == "" || attempt.Before(oldest)) {
			id, oldest = a.ID, attempt
		}
	}
	if pending := list.PendingLogin; pending != "" && !s.claudeLoginActive(pending) {
		at := m.attempted[pending]
		if now.Sub(at) >= time.Minute && (id == "" || at.Before(oldest)) {
			id = pending
		}
	}
	if id == "" {
		m.mu.Unlock()
		return
	}
	guestID := id
	shellLogin := false
	if a := list.find(id); a != nil {
		guestID, shellLogin = a.guestID(), a.Source == "default"
	}
	call := m.claim(id)
	m.mu.Unlock()
	ctx, finish, err := s.beginActivity(epoch)
	if err != nil {
		m.finish(id, call, err)
		return
	}
	go func() {
		defer finish()
		if shellLogin {
			// The shell login is observed, and archived, through its own path.
			_, _, err := s.inspectClaudeDefault(ctx, true)
			m.finish(id, call, err)
			return
		}
		s.runClaudeRefresh(ctx, id, guestID, call, false)
	}()
}

func (m *claudeAccountManager) claim(id string) *claudeRefresh {
	if m.refreshing == nil {
		m.refreshing = make(map[string]*claudeRefresh)
		m.attempted = make(map[string]time.Time)
	}
	m.attempted[id] = time.Now()
	call := &claudeRefresh{done: make(chan struct{})}
	m.refreshing[id] = call
	return call
}

func (m *claudeAccountManager) finish(id string, call *claudeRefresh, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if errors.Is(err, errClaudeAccessLost) {
		delete(m.attempted, id)
	}
	delete(m.refreshing, id)
	call.err = err
	close(call.done)
}

// A poll begun before login completed might have observed the previous
// identity. Wait for it before requesting a post-login observation.
func (s *Server) confirmClaudeLogin(ctx context.Context, id string) error {
	m := &s.claudeAccounts
	m.mu.Lock()
	list, err := s.loadClaudeAccounts()
	if err != nil {
		m.mu.Unlock()
		return err
	}
	for _, a := range list.Accounts {
		if a.ProfileID == id && id != "" {
			id = a.ID
			break
		}
	}
	prior := m.refreshing[id]
	m.mu.Unlock()
	if prior != nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-prior.done:
		}
	}
	return s.refreshClaude(ctx, id, true)
}

// Login completion, panel polls, and manual refreshes share one probe per
// account. A cancelled waiter does not cancel another request's probe.
func (s *Server) refreshClaudeAccount(ctx context.Context, id string) error {
	return s.refreshClaude(ctx, id, false)
}

func (s *Server) refreshClaude(ctx context.Context, id string, finished bool) error {
	m := &s.claudeAccounts
	m.mu.Lock()
	if call := m.refreshing[id]; call != nil {
		m.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-call.done:
			return call.err
		}
	}
	list, err := s.loadClaudeAccounts()
	if err == nil {
		if a := list.find(id); a != nil && a.Source == "default" {
			m.mu.Unlock()
			_, _, err := s.inspectClaudeDefault(ctx, true)
			return err
		}
	}
	if err == nil && list.find(id) == nil && (id == "" || list.PendingLogin != id) {
		err = errors.New("未找到 Claude 账号")
	}
	if err != nil {
		m.mu.Unlock()
		return err
	}
	guestID := id
	if a := list.find(id); a != nil {
		guestID = a.guestID()
	}
	call := m.claim(id)
	m.mu.Unlock()
	s.runClaudeRefresh(ctx, id, guestID, call, finished)
	return call.err
}

func (s *Server) runClaudeRefresh(parent context.Context, id, guestID string, call *claudeRefresh, finished bool) {
	m := &s.claudeAccounts
	var err error
	var notice string
	defer func() { m.finish(id, call, err) }()
	epoch, unlocked := s.account.access()
	if !unlocked {
		err = errClaudeAccessLost
		return
	}
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	stop := context.AfterFunc(epoch, cancel)
	defer func() { stop(); cancel() }()
	reading, probeErr := s.probeClaude(ctx, guestID)
	if epoch.Err() != nil {
		err = errClaudeAccessLost
		return
	}
	if probeErr != nil {
		if errors.Is(probeErr, errAccountRouteFailed) || errors.Is(probeErr, errUnsupportedAccountNetwork) {
			err = probeErr
			return
		}
		diagnostics.Log("warn", "accounts", fmt.Sprintf("probe claude account failed: %v", probeErr))
		var classified *accountProbeError
		if errors.As(probeErr, &classified) {
			err = classified
			return
		}
		err = &accountProbeError{cause: probeErr, exitCode: -1}
		return
	}
	// A ready account leaves allocation only when a second read, a few
	// seconds later, still shows it signed out or as another account.
	if !finished && s.refreshWouldDemote(id, reading) {
		select {
		case <-ctx.Done():
		case <-time.After(claudeChangeConfirmDelay):
		}
		second, secondErr := s.probeClaude(ctx, guestID)
		if secondErr != nil || epoch.Err() != nil || ctx.Err() != nil {
			diagnostics.Log("warn", "accounts", fmt.Sprintf("account %s recheck not completed; state kept", shortAccountID(id)))
			err = errors.New("账号状态未能复核，状态未改，请稍后再检查")
			return
		}
		if s.refreshWouldDemote(id, second) {
			found := "another account"
			if second.email() == "" {
				found = "signed out"
			}
			diagnostics.Log("warn", "accounts", fmt.Sprintf("account %s confirmed by recheck: %s", shortAccountID(id), found))
		} else {
			diagnostics.Log("warn", "accounts", fmt.Sprintf("account %s: first read did not name it, recheck did; state kept", shortAccountID(id)))
		}
		reading = second
	}
	// Runs after the account lock is released; the cleared pending ID is
	// never handed to another login.
	discard := false
	defer func() {
		if discard && err == nil {
			s.discardUnusedClaudeProfile(ctx, guestID)
		}
	}()
	m.mu.Lock()
	defer m.mu.Unlock()
	if epoch.Err() != nil {
		err = errClaudeAccessLost
		return
	}
	if ctx.Err() != nil {
		err = errors.New("账号状态检查已取消")
		return
	}
	list, err := s.loadClaudeAccounts()
	if err == nil {
		if id != "" && id == list.PendingLogin {
			switch {
			case reading.subject() != "":
				if existing := list.bySubject(reading.subject()); existing != nil {
					if existing.Source == "default" || existing.CodeUnlinked {
						existing.CodeUnlinked = false
						// Keep the identity and terminal labels stable while future
						// sessions use this independently authenticated directory.
						existing.Source, existing.ProfileID = "managed", id
						// A login the user just completed takes part in allocation.
						existing.Enabled = true
						err = list.observe(existing.ID, reading, time.Now())
						notice = "已为已有账号绑定独立登录，保留原备注"
					} else {
						// Rebinding ProfileID would strand conversations pinned to
						// the old directory. Recover its missing login in the guest.
						recovered, recoveryErr := s.recoverClaudeLogin(ctx, existing.ID, existing.guestID(), id, reading.subject())
						if epoch.Err() != nil {
							err = errClaudeAccessLost
							return
						}
						if ctx.Err() != nil {
							err = errors.New("账号状态检查已取消")
							return
						}
						if recoveryErr == nil && recovered.subject() == reading.subject() {
							existing.Enabled = true
							err = list.observe(existing.ID, recovered, time.Now())
							notice = "已恢复已有账号的登录，保留原目录和会话"
						} else {
							notice = "此身份已在账号列表中，本次登录未更新原账号。请先等待该账号的 CLI 任务结束，并关闭仍使用它的终端，再从原账号卡片重新登录。"
						}
					}
				} else {
					list.Accounts = append(list.Accounts, claudeAccount{ID: id, Source: "managed", Label: reading.email(), ProxyNodeID: list.PendingProxyNode, ProxyViaID: list.PendingProxyVia, Enabled: true})
					list.undismissDefault(reading.subject())
					err = list.observe(id, reading, time.Now())
					notice = "已保存 Claude 账号，可在创建实例时选择"
				}
				list.PendingLogin, list.PendingProxyNode, list.PendingProxyVia = "", "", ""
			case finished:
				notice = "本次登录未完成，没有添加账号"
				// A new attempt may already be entering this guest profile.
				// Keep its ID unless terminal admission is certainly idle.
				if s.op.TryLock() {
					if !s.claudeLoginActive(id) {
						list.PendingLogin, list.PendingProxyNode, list.PendingProxyVia = "", "", ""
						discard = true
					}
					s.op.Unlock()
				}
			}
		} else if a := list.find(id); a != nil && reading.subject() != "" && (a.CodeUnlinked || a.Email != "" && claudeIdentityHash(a.Email, a.Organization) != reading.subject()) {
			_, err = s.archiveCodeReading(ctx, &list, guestID, reading)
			if err == nil {
				m.loginNotice = "已按 Claude 确认的身份归档"
			}
			return
		} else {
			err = list.observe(id, reading, time.Now())
		}
	}
	if err == nil {
		err = s.saveClaudeAccounts(list)
		if err == nil && notice != "" {
			m.loginNotice = notice
		}
	}
}

func (s *Server) recoverClaudeLogin(ctx context.Context, accountID, target, source, subject string) (claudeGuestSnapshot, error) {
	// Refresh holds the account lock. TryLock preserves terminal admission's
	// op -> account lock order and keeps the original login exclusion in force.
	if !s.op.TryLock() {
		return claudeGuestSnapshot{}, errTerminalBusy
	}
	defer s.op.Unlock()
	if s.activeAccountRuns()[accountID] > 0 {
		return claudeGuestSnapshot{}, errors.New("请先结束该账号正在执行的 CLI 任务，再重新登录")
	}
	if login, err := s.terminals.existingClaudeLogin(accountID, true); err != nil {
		return claudeGuestSnapshot{}, err
	} else if login != nil {
		return claudeGuestSnapshot{}, errors.New("请先完成原账号的登录")
	}
	if recover := s.claudeAccounts.recoverLogin; recover != nil {
		return recover(ctx, target, source, subject)
	}
	if !validClaudeID(target) || !validClaudeID(source) || len(subject) != 64 || strings.Trim(subject, "0123456789abcdef") != "" {
		return claudeGuestSnapshot{}, errors.New("Claude 登录恢复参数无效")
	}
	return s.readClaudeGuestReport(ctx, target, "exec /usr/local/libexec/claude-account recover-login "+target+" "+source+" "+subject)
}

// refreshWouldDemote reports whether observing this reading would take a
// ready account out of allocation (signed out, or another account).
func (s *Server) refreshWouldDemote(id string, reading claudeGuestSnapshot) bool {
	m := &s.claudeAccounts
	m.mu.Lock()
	defer m.mu.Unlock()
	list, err := s.loadClaudeAccounts()
	if err != nil {
		return false
	}
	a := list.find(id)
	if a == nil || a.Status != "ready" || a.Email == "" {
		return false
	}
	email := reading.email()
	return email == "" || !strings.EqualFold(a.Email, email) || a.Organization != strings.TrimSpace(reading.Organization)
}

const (
	claudeBackgroundRecheck      = 2 * time.Minute
	claudeIdleRecheck            = 5 * time.Minute
	claudeBackgroundReadyRecheck = 10 * time.Minute
)

// recheckClaudeAccounts runs one background account poll; the panel keeps
// polling on its own requests.
func (s *Server) recheckClaudeAccounts() {
	m := &s.claudeAccounts
	m.mu.Lock()
	list, err := s.loadClaudeAccounts()
	m.mu.Unlock()
	if err == nil {
		s.pollClaudeAccountsFrom(list, true)
	}
}
