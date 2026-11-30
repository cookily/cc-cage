package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/Lee-xeo/Claude-Cage/internal/usererror"
)

// A Ferry account may be limited to a number of computers signed in at once
// (max_devices, user 2026-11-30): 「员工同时只能在X台设备上登录，当超过X台时，弹窗
// 提示注销某台设备再继续……当设备被注销且联网时，立即断开并清除配置文件，回落到前置
// 的某个单节点」. Each computer of a limited account has its own subscription
// and exit credentials, so Ferry can stop one computer's exits alone.
//
//   - A sign-in when every place is taken is refused with the computers signed
//     in (409 device_limit, ferryDeviceLimit). The page lists them; one is
//     signed out with the same user name and password (ferryRevokeDevice) and
//     the sign-in is tried again.
//   - A computer signed out — from that dialog on another computer, from the
//     Ferry console, or here with 退出 Ferry — loses its exits at once. Cage
//     hears of it within seconds (the long poll, ferry_events.go) or at the
//     next report (401 revoked), and then cleans up after itself
//     (ferryRevoked): the session and the exits are forgotten, the route moves
//     to the relay alone so the network keeps working, the Ferry source is
//     removed, and the card says 这台电脑已被注销. What was typed (last_server,
//     last_user) and the device seed stay, so 登录 Ferry starts again from
//     the relay already imported; nothing is left behind that choosing another
//     proxy would trip over.

// ferryRevokeDevice is POST /api/ferry/devices/revoke: signs another computer
// of the account out, from the dialog of a refused sign-in, with the user
// name and password of that sign-in. A computer Ferry no longer lists is gone
// already: the page signs in again either way.
func (s *Server) ferryRevokeDevice(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Server   string `json:"server"`
		Username string `json:"username"`
		Password string `json:"password"`
		DeviceID string `json:"device_id"`
	}
	if !readJSON(w, r, &in, 64<<10) {
		return
	}
	endpoint, err := ferryEndpoint(in.Server, "cage/v1/devices/revoke")
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	username := strings.TrimSpace(in.Username)
	if username == "" || in.Password == "" {
		http.Error(w, "请填写 Ferry 用户名和密码", http.StatusBadRequest)
		return
	}
	if in.DeviceID == "" || len(in.DeviceID) > 64 || !utf8.ValidString(in.DeviceID) || strings.ContainsFunc(in.DeviceID, unicode.IsControl) {
		http.Error(w, "请选择要注销的电脑", http.StatusBadRequest)
		return
	}
	client, err := ferryClientFor(s)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	body, _ := json.Marshal(map[string]string{"username": username, "password": in.Password, "device_id": in.DeviceID})
	status, raw, err := ferryPost(ctx, client, endpoint, body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if status != http.StatusOK {
		var fe *ferryError
		if err := ferryStatusError(status, raw); errors.As(err, &fe) {
			if fe.status == http.StatusNotFound {
				jsonReply(w, map[string]any{"ok": true})
				return
			}
			http.Error(w, fe.message, fe.status)
			return
		} else {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
	}
	diagnostics.Log("info", "ferry", "Signed another computer out of the Ferry account")
	jsonReply(w, map[string]any{"ok": true})
}

// ferryRevoked: Ferry signed this computer out of a limited account (401
// revoked), or the user did here (退出 Ferry, own). The answer is about the
// session sent: one that a sign-in has replaced since is not this computer's
// any more, and its news must not remove what the new sign-in brought. The
// user's own sign-out also applies when that session ended meanwhile: Ferry
// ends it at the sign-out and tells the long poll or a report at once, which
// may come first. notify: the page says so once (not when the user signed out
// here). Reports whether it applied.
func (s *Server) ferryRevoked(sent string, notify bool) bool {
	return s.ferryRevokedAs(sent, notify, false)
}

func (s *Server) ferryRevokedAs(sent string, notify, own bool) bool {
	applied := false
	if _, err := s.ferryUpdateState(func(st *ferryState) bool {
		if sent == "" || st.Session != sent && !(own && st.Session == "") {
			return false
		}
		st.Session, st.SessionEnded, st.AccountOff, st.ExitsRev, st.Events = "", false, "", "", ""
		st.Exits = nil
		st.Revoked, st.Cleanup, st.Fallback, st.SubscriptionOff = time.Now().Unix(), true, "", false
		applied = true
		return true
	}); err != nil {
		diagnostics.Log("warn", "ferry", "Ferry 状态未能保存："+err.Error())
	}
	if !applied {
		return false
	}
	if notify {
		s.ferryRevokedAt.Store(time.Now().Unix())
		diagnostics.Log("warn", "ferry", "Ferry signed this computer out")
	} else {
		diagnostics.Log("info", "ferry", "Signed out of a Ferry account limited to some computers")
	}
	s.ferryEventsSync()
	s.ferryCleanupIfDue()
	return true
}

// ferryCageOnlyFailure: the Ferry source's shared subscription is no longer
// served (managedproxy.ErrSubscriptionCageOnly): an administrator limited the
// account to computers signed in to Cage while this one was signed out, and
// Ferry does not know it is there. Signing in again gives it a place and its
// own subscription; the card says 需要重新登录 Ferry. nil for any other failure.
func (s *Server) ferryCageOnlyFailure(lead string, err error, p managedproxy.Store, index int) *usererror.Failure {
	// Signed in: this computer has its own link, which the long poll brings.
	if !errors.Is(err, managedproxy.ErrSubscriptionCageOnly) || loadFerryState(s.profile).Session != "" {
		return nil
	}
	if index >= 0 {
		id := p.Sources[index].ID
		if _, err := s.ferryUpdateState(func(st *ferryState) bool {
			if st.Source != id || st.Session != "" || st.SubscriptionOff {
				return false
			}
			st.SubscriptionOff = true
			return true
		}); err != nil {
			diagnostics.Log("warn", "ferry", "Ferry 状态未能保存："+err.Error())
		}
	}
	return usererror.Fail(lead, "原因是这个 Ferry 账号改为只能登录 Cage 后使用", "登录 Ferry", err, usererror.ToolSettingsNetwork)
}

// ferryCleanupState spaces out cleanups that failed: one that cannot apply
// the relay node is tried again after a while, not every monitor round.
type ferryCleanupState struct {
	mu       sync.Mutex
	next     time.Time
	failures int
}

// After a cleanup failed it is tried again after this, doubling up to
// ferryCleanupRetryMax. Tests replace them.
var (
	ferryCleanupRetry    = time.Minute
	ferryCleanupRetryMax = 15 * time.Minute
	// ferryCleanupRun runs the cleanup as a proxy job. Tests replace it.
	ferryCleanupRun = func(s *Server) error {
		_, err := s.submitJob("proxy", s.ferryCleanUp)
		return err
	}
)

// ferryCleanupIfDue starts the cleanup of a computer signed out when one is
// pending and nothing else runs: right away from ferryRevoked, else from the
// network monitor's rounds (a cleanup a running job held up, or one pending
// since Cage last ran).
func (s *Server) ferryCleanupIfDue() {
	state := loadFerryState(s.profile)
	if !state.Cleanup {
		return
	}
	c := &s.ferryCleanup
	c.mu.Lock()
	wait := time.Now().Before(c.next)
	c.mu.Unlock()
	if wait || s.busy() {
		return
	}
	p, err := managedproxy.Load(s.profile)
	if err != nil {
		return
	}
	if plan := ferryCleanupPlan(p, state, s.relayActive); plan.wait {
		return // Nothing to move the route to: the user chooses; then the source goes.
	}
	if err := ferryCleanupRun(s); err != nil {
		return // Another job started meanwhile: the next round.
	}
}

// ferryCleanupWaits: signed out, and the route still at the Ferry exits with
// no relay to fall back to: the card asks for another proxy.
func (s *Server) ferryCleanupWaits(state ferryState) bool {
	if !state.Cleanup {
		return false
	}
	p, err := managedproxy.Load(s.profile)
	return err == nil && ferryCleanupPlan(p, state, func(string) string { return "" }).wait
}

// ferryCleanupNoted spaces out a failed cleanup, or resets after one that
// finished.
func (s *Server) ferryCleanupNoted(err error) {
	c := &s.ferryCleanup
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		c.failures, c.next = 0, time.Time{}
		return
	}
	wait := ferryCleanupRetry << min(c.failures, 8)
	c.failures++
	c.next = time.Now().Add(min(wait, ferryCleanupRetryMax))
}

// relayActive is the node an auto 前置 group uses now, as the core says, or "".
func (s *Server) relayActive(group string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return readRelayGroupActive(ctx, s.profile, group)
}

// ferryCleanup is what a cleanup does to the store: the Ferry source to
// remove (index, -1 for none), the node to apply alone first when the route
// uses that source, and wait when it does and there is none to apply.
type ferryCleanup struct {
	index int
	node  string
	wait  bool
}

func ferryCleanupPlan(p managedproxy.Store, state ferryState, active func(group string) string) ferryCleanup {
	index := ferrySourceIndex(p, state)
	// UsesSource leaves out a node used alone: deleting its source would
	// leave no node at all, and stop the proxy.
	if index < 0 || !p.UsesSource(p.Sources[index].ID) && !sourceHasNode(p.Sources[index], p.Selected) {
		return ferryCleanup{index: index}
	}
	node := ferryFallbackNode(p, p.Sources[index], active)
	return ferryCleanup{index: index, node: node, wait: node == ""}
}

// ferryFallbackNode is the node the route falls back to when Ferry's exits
// stop: the hop nearest the exit that is not Ferry's — the 前置 before the
// exit, for an auto 前置 the node it uses now (else its first candidate) —
// or, for a route without one, the first node of the relay subscription
// that can be an exit. "" when there is none.
func ferryFallbackNode(p managedproxy.Store, ferry managedproxy.Source, active func(group string) string) string {
	blocked := p.BlockedNodes()
	usable := func(id string) bool {
		if id == "" || blocked[id] != "" || sourceHasNode(ferry, id) {
			return false
		}
		_, ok := p.Find(id)
		return ok
	}
	if len(p.RouteHops) > 0 {
		hops, err := p.ResolveRoute()
		if err == nil {
			for i := len(hops) - 1; i >= 0; i-- {
				hop := hops[i]
				if hop.Relay == nil {
					if usable(hop.NodeID) {
						return hop.NodeID
					}
					continue
				}
				if id := active(hop.GroupName); usable(id) && slices.Contains(hop.Candidates, id) {
					return id
				}
				for _, id := range hop.Candidates {
					if usable(id) {
						return id
					}
				}
			}
		}
	} else {
		route := p.Chain
		if len(route) == 0 {
			route = []string{p.Selected}
		}
		for i := len(route) - 1; i >= 0; i-- {
			if usable(route[i]) {
				return route[i]
			}
		}
	}
	for _, src := range p.Sources {
		if src.Name != ferryRelaySourceName {
			continue
		}
		for _, n := range src.Nodes {
			if usable(n.ID) {
				return n.ID
			}
		}
	}
	return ""
}

// ferryCleanUp is the cleanup job: the route moves to the fallback node
// alone (an ordinary node switch, as choosing one in the proxy settings
// does), then the Ferry source is removed. A step that fails leaves the
// cleanup pending, tried again later; a sign-in meanwhile cancels it.
func (s *Server) ferryCleanUp() (err error) {
	defer func() { s.ferryCleanupNoted(err) }()
	state := loadFerryState(s.profile)
	if !state.Cleanup {
		return nil
	}
	p, err := managedproxy.Load(s.profile)
	if err != nil {
		return err
	}
	plan := ferryCleanupPlan(p, state, s.relayActive)
	if plan.wait {
		return nil
	}
	fallback := ""
	if plan.node != "" {
		if n, ok := p.Find(plan.node); ok {
			fallback = n.Name
		}
		if err := s.changeProxy("select", proxyInput{NodeID: plan.node}, nil); err != nil {
			return err
		}
		if p, err = managedproxy.Load(s.profile); err != nil {
			return err
		}
	}
	// Signed in again while the route moved (the sign-in waits for no job
	// to run, but this one may have started first): the source is the new
	// sign-in's.
	if now := loadFerryState(s.profile); !now.Cleanup || now.Revoked != state.Revoked {
		return nil
	}
	if index := ferrySourceIndex(p, state); index >= 0 {
		if err := s.changeProxy("delete", proxyInput{ID: p.Sources[index].ID}, nil); err != nil {
			return err
		}
	}
	if _, err := s.ferryUpdateState(func(st *ferryState) bool {
		if !st.Cleanup || st.Revoked != state.Revoked {
			return false // Signed in again meanwhile.
		}
		st.Cleanup, st.Source = false, ""
		if fallback != "" {
			st.Fallback = fallback
		}
		return true
	}); err != nil {
		return err
	}
	if fallback != "" {
		diagnostics.Log("info", "ferry", "Ferry 出口已停用，代理改用前置节点")
	}
	return nil
}
