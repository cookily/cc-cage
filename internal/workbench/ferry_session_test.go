package workbench

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sylvinus/agent-vm/internal/managedproxy"
	"github.com/sylvinus/agent-vm/internal/usererror"
)

// sessionFerry answers login, heartbeat, logout and password like Ferry does
// since sessions (2026-11-29).
type sessionFerry struct {
	*httptest.Server
	mu        sync.Mutex
	login     map[string]string
	bearer    []string
	beat      map[string]any
	beatReply func(w http.ResponseWriter)
	logouts   int
	password  map[string]string
	pwReply   func(w http.ResponseWriter)
}

func newSessionFerry(t *testing.T) *sessionFerry {
	t.Helper()
	f := &sessionFerry{}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.bearer = append(f.bearer, r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/cage/v1/login":
			_ = json.NewDecoder(r.Body).Decode(&f.login)
			reply := map[string]any{"user": "张三", "sub_url": ferryTestSub, "exits": ferryTestExits}
			if _, ok := f.login["device"]; ok {
				reply["session"] = "session-2"
			}
			_ = json.NewEncoder(w).Encode(reply)
		case "/cage/v1/heartbeat":
			_ = json.NewDecoder(r.Body).Decode(&f.beat)
			f.beatReply(w)
		case "/cage/v1/logout":
			f.logouts++
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/cage/v1/password":
			_ = json.NewDecoder(r.Body).Decode(&f.password)
			f.pwReply(w)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.Close)
	old := ferryClientFor
	t.Cleanup(func() { ferryClientFor = old })
	ferryClientFor = func(*Server) (*http.Client, error) { return f.Client(), nil }
	return f
}

func ferryStatusOf(t *testing.T, s *Server) map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	s.ferryStatus(rec, httptest.NewRequest(http.MethodGet, "/api/ferry", nil))
	if strings.Contains(rec.Body.String(), "session-") {
		t.Fatal("the session reached the page:", rec.Body.String())
	}
	var status map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	return status
}

// The computer's ID is a hash of the machine ID, the same every time; without
// a machine ID, of a seed kept in ferry.json.
func TestFerryDeviceIsAStableHash(t *testing.T) {
	old := ferryDeviceRaw
	t.Cleanup(func() { ferryDeviceRaw = old })
	s := &Server{profile: t.TempDir()}
	ferryDeviceRaw = func() string { return "4c4c4544-0042-3510-8052-b4c04f564433" }
	id := s.ferryDevice()
	if len(id) != 16 || strings.Contains(id, "4c4c4544") || s.ferryDevice() != id {
		t.Fatal(id)
	}
	ferryDeviceRaw = func() string { return "" }
	seeded := s.ferryDevice()
	if len(seeded) != 16 || seeded == id || s.ferryDevice() != seeded || loadFerryState(s.profile).DeviceSeed == "" {
		t.Fatal(seeded, loadFerryState(s.profile))
	}
}

// A sign-in sends this computer's ID and its previous session, and keeps the
// new one in the backend; the page learns only that the computer is signed in.
func TestFerrySignInKeepsTheSession(t *testing.T) {
	f := newSessionFerry(t)
	s := &Server{profile: t.TempDir()}
	state := ferryState{Session: "session-1", SessionEnded: true}
	if err := saveFerryState(s.profile, state); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ferrySignIn(context.Background(), f.URL, "张三", "correct horse"); err != nil {
		t.Fatal(err)
	}
	if f.login["session"] != "session-1" || f.login["device"] != s.ferryDevice() {
		t.Fatalf("login sent %v", f.login)
	}
	if got := loadFerryState(s.profile); got.Session != "session-2" || got.SessionEnded {
		t.Fatalf("%+v", got)
	}
	status := ferryStatusOf(t, s)
	if status["signed_in"] != true || status["session_ended"] != false || status["device"] != s.ferryDevice() {
		t.Fatalf("%v", status)
	}
}

// Reports go out with the session and what the exit watcher saw. Ferry
// ending the session, or the account, shows on the card; a new version of
// the exits updates the Ferry source at once.
func TestFerryReportsAndItsAnswers(t *testing.T) {
	f := newSessionFerry(t)
	oldEvery, oldUpdate := ferryHeartbeatEvery, ferryUpdateNow
	t.Cleanup(func() { ferryHeartbeatEvery, ferryUpdateNow = oldEvery, oldUpdate })
	ferryHeartbeatEvery = 0
	s, _ := ferryChainProfile(t)
	state := loadFerryState(s.profile)
	state.Server, state.Session, state.ExitsRev = f.URL, "session-2", "aaaa"
	if err := saveFerryState(s.profile, state); err != nil {
		t.Fatal(err)
	}
	updated := []string{}
	ferryUpdateNow = func(_ *Server, id string) bool { updated = append(updated, id); return true }

	f.beatReply = func(w http.ResponseWriter) { _, _ = w.Write([]byte(`{"ok":true,"user":"张三","exits_rev":"aaaa"}`)) }
	s.ferryNoteExit("🇦🇺 AU · SS", true)
	s.ferryReportIfDue()
	if f.bearer[len(f.bearer)-1] != "Bearer session-2" || f.beat["exit"] != "🇦🇺 AU · SS" || f.beat["exit_ok"] != true || f.beat["checked_at"].(float64) < float64(time.Now().Add(-time.Minute).Unix()) || f.beat["version"] == nil {
		t.Fatalf("report %v %v", f.bearer, f.beat)
	}
	if len(updated) != 0 {
		t.Fatal("updated without a change", updated)
	}

	f.beatReply = func(w http.ResponseWriter) { _, _ = w.Write([]byte(`{"ok":true,"user":"张三","exits_rev":"bbbb"}`)) }
	s.ferryReportIfDue()
	if len(updated) != 1 || updated[0] != "ferry" || loadFerryState(s.profile).ExitsRev != "bbbb" {
		t.Fatal("new exits did not update the Ferry source", updated, loadFerryState(s.profile).ExitsRev)
	}

	f.beatReply = func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"expired"}`))
	}
	s.ferryReportIfDue()
	if got := loadFerryState(s.profile); got.AccountOff != "expired" || got.Session != "session-2" {
		t.Fatalf("expired: %+v", got)
	}

	f.beatReply = func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"session_ended"}`))
	}
	s.ferryReportIfDue()
	if got := loadFerryState(s.profile); got.Session != "" || !got.SessionEnded {
		t.Fatalf("ended: %+v", got)
	}
	if status := ferryStatusOf(t, s); status["signed_in"] != false || status["session_ended"] != true {
		t.Fatalf("%v", status)
	}
	// No session, no report.
	reports := len(f.bearer)
	s.ferryReportIfDue()
	if len(f.bearer) != reports {
		t.Fatal("reported without a session")
	}
}

// Ferry out of reach changes nothing: the employee keeps using Cage and
// stays signed in. An answer about a session that a sign-in replaced while
// the report was on its way (Ferry ends the old session at a new sign-in)
// leaves the new session alone.
func TestFerryReportOnlyEndsTheSessionItUsed(t *testing.T) {
	f := newSessionFerry(t)
	oldEvery := ferryHeartbeatEvery
	t.Cleanup(func() { ferryHeartbeatEvery = oldEvery })
	ferryHeartbeatEvery = 0
	s, _ := ferryChainProfile(t)
	state := loadFerryState(s.profile)
	state.Server, state.Session = f.URL, "session-2"
	if err := saveFerryState(s.profile, state); err != nil {
		t.Fatal(err)
	}

	f.beatReply = func(w http.ResponseWriter) {
		// A hijacked connection: the relay drops Ferry.
		conn, _, _ := w.(http.Hijacker).Hijack()
		_ = conn.Close()
	}
	s.ferryReportIfDue()
	if got := loadFerryState(s.profile); got.Session != "session-2" || got.SessionEnded || got.AccountOff != "" {
		t.Fatalf("Ferry out of reach signed the computer out: %+v", got)
	}

	f.beatReply = func(w http.ResponseWriter) {
		// The employee signs in again while the report is on its way.
		if _, err := s.ferryUpdateState(func(st *ferryState) bool { st.Session = "session-3"; return true }); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"session_ended"}`))
	}
	s.ferryReportIfDue()
	if got := loadFerryState(s.profile); got.Session != "session-3" || got.SessionEnded {
		t.Fatalf("the old session's 401 ended the new one: %+v", got)
	}
}

// Only a report sent counts: rounds before the sign-in do not delay the first
// report. A round a few seconds early still reports, so a computer reporting
// every round never shows offline in between.
func TestFerryReportTimingCountsOnlyReportsSent(t *testing.T) {
	f := newSessionFerry(t)
	f.beatReply = func(w http.ResponseWriter) { _, _ = w.Write([]byte(`{"ok":true}`)) }
	s, _ := ferryChainProfile(t)
	s.ferryReportIfDue() // not signed in yet
	state := loadFerryState(s.profile)
	state.Server, state.Session = f.URL, "session-2"
	if err := saveFerryState(s.profile, state); err != nil {
		t.Fatal(err)
	}
	s.ferryReportIfDue()
	if len(f.bearer) != 1 {
		t.Fatal("the round after the sign-in did not report:", f.bearer)
	}
	s.ferryReportIfDue()
	if len(f.bearer) != 1 {
		t.Fatal("reported twice in one interval:", f.bearer)
	}
	s.ferryBeat.mu.Lock()
	s.ferryBeat.last = time.Now().Add(-ferryHeartbeatEvery + 10*time.Second)
	s.ferryBeat.mu.Unlock()
	s.ferryReportIfDue()
	if len(f.bearer) != 2 {
		t.Fatal("a round 10 seconds early skipped its report:", f.bearer)
	}
}

// Signing out tells Ferry and forgets the session; the exits stay.
func TestFerryLogoutForgetsTheSession(t *testing.T) {
	f := newSessionFerry(t)
	s := &Server{profile: t.TempDir()}
	if err := saveFerryState(s.profile, ferryState{Server: f.URL, User: "张三", Session: "session-2", Exits: ferryTestExits}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.ferryLogout(rec, httptest.NewRequest(http.MethodPost, "/api/ferry/logout", nil))
	got := loadFerryState(s.profile)
	if rec.Code != http.StatusOK || f.logouts != 1 || f.bearer[0] != "Bearer session-2" || got.Session != "" || got.SessionEnded || len(got.Exits) != 1 {
		t.Fatalf("%d %d %v %+v", rec.Code, f.logouts, f.bearer, got)
	}
}

// Signed in, a new password goes to Ferry first and keeps this computer's
// session; Ferry's refusals are said in words; not signed in, nothing is sent.
func TestFerryPasswordChangeGoesToFerryFirst(t *testing.T) {
	f := newSessionFerry(t)
	s := &Server{profile: t.TempDir()}
	if err := s.ferryChangePassword(context.Background(), "old password", "new password"); err != nil || len(f.bearer) != 0 {
		t.Fatal("not signed in", err, f.bearer)
	}
	if err := saveFerryState(s.profile, ferryState{Server: f.URL, User: "张三", Session: "session-2"}); err != nil {
		t.Fatal(err)
	}
	f.pwReply = func(w http.ResponseWriter) { _, _ = w.Write([]byte(`{"ok":true}`)) }
	if err := s.ferryChangePassword(context.Background(), "old password", "new password"); err != nil {
		t.Fatal(err)
	}
	if f.bearer[0] != "Bearer session-2" || f.password["username"] != "张三" || f.password["password"] != "old password" || f.password["new_password"] != "new password" {
		t.Fatalf("%v %v", f.bearer, f.password)
	}
	for _, tc := range []struct {
		status int
		code   string
		want   string
	}{
		{400, "bad_user_password", "新密码不符合 Ferry 的要求，需要至少 8 个字符"},
		{401, "bad_login", "Ferry 不接受当前密码，Cage 密码和 Ferry 密码不一致"},
		{403, "disabled", "Ferry 账号已停用，暂时不能修改密码"},
		{429, "rate_limited", "Ferry 尝试次数过多，请稍后再试"},
		{409, "changed", "Ferry 密码已被管理员修改，请先重新登录 Ferry"},
	} {
		f.pwReply = func(w http.ResponseWriter) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(`{"error":"` + tc.code + `"}`))
		}
		if err := s.ferryChangePassword(context.Background(), "old password", "new password"); err == nil || err.Error() != tc.want {
			t.Errorf("%s: %v", tc.code, err)
		}
	}
	f.Close()
	if err := s.ferryChangePassword(context.Background(), "old password", "new password"); err != errFerryPasswordOffline {
		t.Fatal("offline", err)
	}
}

// Ferry's own subscription is the exits: as the 前置订阅 it is refused. Other
// sources on that host (a user's own import) are not the relay.
func TestFerryRelayCannotBeFerrysOwnSubscription(t *testing.T) {
	p := managedproxy.Store{Sources: []managedproxy.Source{
		{Name: "AU", URL: "https://kova.example.com:8443/sub/a?f=clash"},
		{Name: "前置订阅", URL: "https://airport.example.net/link/x?clash=3"},
	}}
	sub := "https://kova.example.com:8443/sub/b?f=cage"
	if ferryRelayIsFerry(p, sub) {
		t.Fatal("an airport relay was refused")
	}
	p.Sources[1].URL = "https://KOVA.example.com:8443/sub/c?f=cage"
	if !ferryRelayIsFerry(p, sub) {
		t.Fatal("Ferry's own subscription was taken as the relay")
	}
	if ferryRelayIsFerry(p, "https://kova.example.com/sub/b?f=cage") {
		t.Fatal("another port is another server")
	}
}

// A failure of the route itself on a Ferry route first offers 「恢复 Ferry
// 代理链」: reapplying the same chain would fail the same way. Other
// failures, even with network tools (an install download, a subscription,
// the IP rule), and other routes keep their own advice.
func TestFerryRestoreIsOfferedForNetworkFailuresOnAFerryRoute(t *testing.T) {
	s, p := ferryChainProfile(t)
	reality := func() *usererror.Failure {
		return usererror.Fail("联网检查", "原因是终端检测通道未能确认（检测通道 HTTP 503，内部检测代理节点 REALITY 认证失败）", "重新应用节点", nil, usererror.ToolReapply, usererror.ToolDiagnostics).OnRoute()
	}
	for _, unrelated := range []*usererror.Failure{
		usererror.Because("原因是下载工具时 TLS 握手中断", "开启「安装与工具下载兼容模式」后继续安装", nil, usererror.ToolTLS12Retry, usererror.ToolSettingsNetwork),
		usererror.Fail("导入订阅", "原因是订阅服务器拒绝访问（HTTP 403）", "到服务商处重新复制订阅地址", nil, usererror.ToolSettingsNetwork, usererror.ToolRefresh),
		{Level: usererror.LevelError, Lead: "联网检查未通过", Reason: "原因是出口已偏离", Next: "换一个符合 IP 变化规则的节点", Tools: []string{usererror.ToolSettingsNetwork}},
		usererror.Fail("应用节点", "原因是代理核心启动后立即退出", "重新应用节点", nil, usererror.ToolReapply, usererror.ToolLog),
	} {
		next := unrelated.Next
		s.ferryFailureTools(unrelated)
		if unrelated.Next != next || slices.Contains(unrelated.Tools, usererror.ToolFerryRestore) {
			t.Errorf("an unrelated failure got the restore: %+v", unrelated)
		}
	}
	f := reality()
	s.ferryFailureTools(f)
	if f.Next != "恢复 Ferry 代理链" || len(f.Tools) != 3 || f.Tools[0] != usererror.ToolFerryRestore || f.Tools[1] != usererror.ToolReapply {
		t.Fatalf("%+v", f)
	}
	s.ferryFailureTools(f)
	if len(f.Tools) != 3 {
		t.Fatal("offered twice", f.Tools)
	}
	other := usererror.Fail("打开 Claude Desktop", "原因是没有响应", "重新打开", nil, usererror.ToolReopenDesktop)
	s.ferryFailureTools(other)
	if other.Tools[0] != usererror.ToolReopenDesktop || other.Next != "重新打开" {
		t.Fatalf("%+v", other)
	}
	// The user's own exit: not Ferry's chain.
	p.Chain, p.Selected = nil, p.Chain[0]
	if err := p.Save(s.profile); err != nil {
		t.Fatal(err)
	}
	f = reality()
	s.ferryFailureTools(f)
	if f.Tools[0] != usererror.ToolReapply {
		t.Fatalf("%+v", f)
	}
}
