package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
)

// limitFerry answers like Ferry with a limit of computers (2026-11-30):
// login, devices/revoke, heartbeat, logout and the long poll.
type limitFerry struct {
	*httptest.Server
	mu       sync.Mutex
	login    map[string]string
	revoke   map[string]string
	full     bool // the next sign-in is refused with device_limit
	revokeAt int  // revoke answers this status (0: 200)
	beat     func(w http.ResponseWriter)
	events   func(w http.ResponseWriter, r *http.Request)
	logout   int // logout answers this status (0: 200); -1 drops the connection
	onLogout func()
	logouts  int
	polls    []string
}

func newLimitFerry(t *testing.T) *limitFerry {
	t.Helper()
	f := &limitFerry{}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		switch r.URL.Path {
		case "/cage/v1/login":
			_ = json.NewDecoder(r.Body).Decode(&f.login)
			full := f.full
			f.mu.Unlock()
			if full {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":"device_limit","limit":2,"devices":[{"id":"d-1","name":"PC-B\u0007","last_seen":1764540000,"online":true},{"id":"d-2","name":"PC-C","last_seen":0,"online":false}]}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"user": "张三", "sub_url": ferryTestSub, "exits": ferryTestExits, "session": "session-2", "max_devices": 2, "state": "state-1"})
			return
		case "/cage/v1/devices/revoke":
			_ = json.NewDecoder(r.Body).Decode(&f.revoke)
			status := f.revokeAt
			f.mu.Unlock()
			if status != 0 {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"error":"unknown_device"}`))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		case "/cage/v1/heartbeat":
			beat := f.beat
			f.mu.Unlock()
			beat(w)
			return
		case "/cage/v1/logout":
			f.logouts++
			status, before := f.logout, f.onLogout
			f.mu.Unlock()
			if before != nil {
				before()
			}
			if status == -1 {
				hj, _ := w.(http.Hijacker)
				conn, _, _ := hj.Hijack()
				_ = conn.Close()
				return
			}
			if status != 0 {
				w.WriteHeader(status)
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		case "/cage/v1/events":
			f.polls = append(f.polls, r.Header.Get("Authorization")+" "+r.URL.RawQuery)
			events := f.events
			f.mu.Unlock()
			if events == nil {
				http.NotFound(w, r) // a Ferry before long polls
				return
			}
			events(w, r)
			return
		}
		f.mu.Unlock()
		http.NotFound(w, r)
	}))
	t.Cleanup(f.Close)
	old := ferryClientFor
	t.Cleanup(func() { ferryClientFor = old })
	ferryClientFor = func(*Server) (*http.Client, error) { return f.Client(), nil }
	return f
}

// noCleanup counts cleanups instead of running them as jobs.
func noCleanup(t *testing.T) *atomic.Int32 {
	t.Helper()
	var runs atomic.Int32
	old := ferryCleanupRun
	t.Cleanup(func() { ferryCleanupRun = old })
	ferryCleanupRun = func(*Server) error { runs.Add(1); return nil }
	return &runs
}

// The sign-in names the computer for the Ferry console (its computer name,
// without control characters, at most 64 characters) and keeps the
// account's limit and the long poll's first state.
func TestFerrySignInSendsTheComputerName(t *testing.T) {
	f := newLimitFerry(t)
	oldHost := ferryHostname
	t.Cleanup(func() { ferryHostname = oldHost })
	ferryHostname = func() (string, error) { return " DESKTOP-\t" + strings.Repeat("长", 70) + " ", nil }
	s := &Server{profile: t.TempDir()}
	s.ferryRevokedAt.Store(1) // signed out earlier in this run
	if _, err := s.ferrySignIn(context.Background(), f.URL, "张三", "correct horse"); err != nil {
		t.Fatal(err)
	}
	if s.ferryRevokedAt.Load() != 0 {
		t.Fatal("a page opened after signing in again would say it was signed out")
	}
	t.Cleanup(func() { _ = saveFerryState(s.profile, ferryState{}); s.ferryEventsSync() })
	name := f.login["device_name"]
	if !strings.HasPrefix(name, "DESKTOP-长") || strings.ContainsAny(name, "\t ") || len([]rune(name)) != 64 || f.login["device"] != s.ferryDevice() {
		t.Fatalf("login sent %q", f.login)
	}
	if got := loadFerryState(s.profile); got.MaxDevices != 2 || got.Events != "state-1" || got.Session != "session-2" {
		t.Fatalf("%+v", got)
	}
	if status := ferryStatusOf(t, s); status["max_devices"] != float64(2) || status["device_name"] != name || status["revoked"] != false {
		t.Fatalf("%v", status)
	}
}

// All the computers the account may use are signed in: the page gets them
// (names cleaned) as JSON, no session is kept, and another 409 of Cage's own
// keeps its plain words.
func TestFerryDeviceLimitListsTheComputers(t *testing.T) {
	f := newLimitFerry(t)
	f.full = true
	s := testServer(t)
	oldCore := proxyCorePath
	t.Cleanup(func() { proxyCorePath = oldCore })
	proxyCorePath = func() (string, error) { return "mihomo", nil }
	body, _ := json.Marshal(map[string]string{"server": f.URL, "username": "张三", "password": "correct horse"})
	w := request(s, "POST", "/api/ferry/login", s.origin, string(body), true)
	if w.Code != http.StatusConflict || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatal(w.Code, w.Header(), w.Body.String())
	}
	var answer struct {
		Error   string        `json:"error"`
		Limit   int           `json:"limit"`
		Devices []ferryDevice `json:"devices"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || answer.Error != "device_limit" || answer.Limit != 2 || len(answer.Devices) != 2 ||
		answer.Devices[0] != (ferryDevice{ID: "d-1", Name: "PC-B", LastSeen: 1764540000, Online: true}) || answer.Devices[1].LastSeen != 0 {
		t.Fatalf("%v %+v", err, answer)
	}
	if got := loadFerryState(s.profile); got.Session != "" || got.LastUser != "张三" {
		t.Fatalf("%+v", got)
	}
	if strings.Contains(w.Body.String(), "correct horse") {
		t.Fatal("the password came back")
	}
	// With a job running (a cleanup, a new link) no sign-in starts: its
	// exits could not be imported.
	f.full = false
	s.setJobForTest(Job{ID: "cleanup", Kind: "proxy", Running: true})
	if w := request(s, "POST", "/api/ferry/login", s.origin, string(body), true); w.Code != http.StatusConflict || strings.Contains(w.Body.String(), "device_limit") || loadFerryState(s.profile).Session != "" {
		t.Fatal(w.Code, w.Body.String(), loadFerryState(s.profile))
	}
	s.setJobForTest(Job{})
	if err := ferryStatusError(http.StatusForbidden, []byte(`{"error":"upgrade_required"}`)); err.Error() != "这个 Ferry 账号需要新版 Cage" {
		t.Fatal(err)
	}
	for _, bad := range []string{`{"error":"device_limit","limit":-1,"devices":[]}`, `{"error":"device_limit","limit":2,"devices":[{"id":""}]}`} {
		if _, err := ferryParseDeviceLimit([]byte(bad)); err == nil {
			t.Fatal("accepted", bad)
		}
	}
}

// Signing a computer out from the dialog sends the sign-in's user name and
// password with Ferry's ID of it; one Ferry no longer lists is gone already.
// Before an account exists the first run may do it too.
func TestFerryRevokeDeviceSignsAnotherComputerOut(t *testing.T) {
	f := newLimitFerry(t)
	s := testServer(t)
	body := `{"server":"` + f.URL + `","username":" 张三 ","password":"correct horse","device_id":"d-1"}`
	if w := request(s, "POST", "/api/ferry/devices/revoke", s.origin, body, true); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	if f.revoke["username"] != "张三" || f.revoke["password"] != "correct horse" || f.revoke["device_id"] != "d-1" {
		t.Fatalf("%v", f.revoke)
	}
	f.revokeAt = http.StatusNotFound
	if w := request(s, "POST", "/api/ferry/devices/revoke", s.origin, body, true); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	f.revokeAt = http.StatusUnauthorized
	if w := request(s, "POST", "/api/ferry/devices/revoke", s.origin, body, true); w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "用户名或密码错误") {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, bad := range []string{`{"server":"` + f.URL + `","username":"张三","password":"x","device_id":""}`, `{"server":"http://x","username":"张三","password":"x","device_id":"d"}`} {
		if w := request(s, "POST", "/api/ferry/devices/revoke", s.origin, bad, true); w.Code != http.StatusBadRequest {
			t.Fatal(bad, w.Code)
		}
	}
	if !firstRunRoute(httptest.NewRequest("POST", "/api/ferry/devices/revoke", nil)) {
		t.Fatal("the first run cannot sign a computer out")
	}
}

// 401 revoked: this computer was signed out of the limited account. The
// session, the exits and their version go; what was typed and the device
// seed stay; the cleanup starts and the page is told once. A revoked answer
// about a session a sign-in has replaced since changes nothing.
func TestFerryRevokedForgetsTheSignInAndCleansUp(t *testing.T) {
	f := newLimitFerry(t)
	runs := noCleanup(t)
	s := &Server{profile: t.TempDir()}
	saved := ferryState{Server: f.URL, User: "张三", Session: "session-1", Exits: ferryTestExits, Source: "ferry", ExitsRev: "r1",
		Events: "state-1", MaxDevices: 2, DeviceSeed: "seed", LastServer: f.URL, LastUser: "张三"}
	if err := saveFerryState(s.profile, saved); err != nil {
		t.Fatal(err)
	}
	f.beat = func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"revoked"}`))
	}
	// Replaced meanwhile: the answer is about session-0.
	if s.ferryTakeReport("session-0", http.StatusUnauthorized, ferryReport{Error: "revoked"}, false) {
		t.Fatal("a stale answer was taken")
	}
	if got := loadFerryState(s.profile); got.Session != "session-1" || got.Revoked != 0 || runs.Load() != 0 {
		t.Fatalf("%+v", got)
	}
	s.ferryReportIfDue()
	got := loadFerryState(s.profile)
	if got.Session != "" || got.Exits != nil || got.ExitsRev != "" || got.Events != "" || got.Revoked == 0 || !got.Cleanup || got.SessionEnded ||
		got.LastServer != f.URL || got.LastUser != "张三" || got.DeviceSeed != "seed" || got.Source != "ferry" {
		t.Fatalf("%+v", got)
	}
	if runs.Load() != 1 || s.ferryRevokedAt.Load() == 0 {
		t.Fatal("no cleanup, or the page was not told", runs.Load())
	}
	if status := ferryStatusOf(t, s); status["revoked"] != true || status["signed_in"] != false || status["cleanup"] != true {
		t.Fatalf("%v", status)
	}
	// 401 session_ended only ends the sign-in: the exits stay. So does 401
	// revoked without a limit: the exits are the account's and still work.
	for _, code := range []string{"session_ended", "revoked"} {
		unlimited := saved
		unlimited.MaxDevices = 0
		_ = saveFerryState(s.profile, unlimited)
		s.ferryTakeReport("session-1", http.StatusUnauthorized, ferryReport{Error: code}, true)
		if got := loadFerryState(s.profile); got.Session != "" || !got.SessionEnded || got.Revoked != 0 || got.Cleanup || got.Source != "ferry" || len(got.Exits) != 1 || runs.Load() != 1 {
			t.Fatalf("%s: %+v", code, got)
		}
	}
	saved.Revoked, saved.Cleanup = 0, false
	_ = saveFerryState(s.profile, saved)
	f.beat = func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"session_ended"}`))
	}
	s.ferryBeat.last = time.Time{}
	s.ferryReportIfDue()
	if got := loadFerryState(s.profile); got.Session != "" || !got.SessionEnded || got.Revoked != 0 || got.Cleanup || got.Source != "ferry" || len(got.Exits) != 1 || runs.Load() != 1 {
		t.Fatalf("%+v", got)
	}
}

// A heartbeat's new subscription link (an administrator set or lifted the
// limit, or reset the link) is put on the Ferry source in place; the same
// link is not; the account's limit is kept from each answer.
func TestFerryReportFollowsANewSubscriptionLink(t *testing.T) {
	s := testServer(t)
	p, _ := managedproxy.Load(s.profile)
	if err := p.Import(ferrySourceName, ferryTestSub, []byte(`proxies: [{name: "🇦🇺 AU", type: socks5, server: 192.0.2.9, port: 1}]`), "ferry", ferryRefreshHours, ""); err != nil {
		t.Fatal(err)
	}
	if err := p.Save(s.profile); err != nil {
		t.Fatal(err)
	}
	if err := saveFerryState(s.profile, ferryState{Server: "https://ferry.example.com", Session: "session-1", Source: "ferry", ExitsRev: "r1"}); err != nil {
		t.Fatal(err)
	}
	var followed []string
	old := ferrySubURLUpdate
	t.Cleanup(func() { ferrySubURLUpdate = old })
	ferrySubURLUpdate = func(_ *Server, src managedproxy.Source, sub string) bool {
		followed = append(followed, src.ID+" "+sub)
		return true
	}
	limit := 2
	next := "https://ferry.example.com/sub/own-token?f=cage"
	if !s.ferryTakeReport("session-1", http.StatusOK, ferryReport{ExitsRev: "r1", SubURL: next, MaxDevices: &limit}, false) {
		t.Fatal("not current")
	}
	if len(followed) != 1 || followed[0] != "ferry "+next || loadFerryState(s.profile).MaxDevices != 2 {
		t.Fatalf("%v %+v", followed, loadFerryState(s.profile))
	}
	for _, same := range []string{ferryTestSub, "", "http://ferry.example.com/sub/x"} {
		s.ferryTakeReport("session-1", http.StatusOK, ferryReport{ExitsRev: "r1", SubURL: same}, false)
	}
	if len(followed) != 1 {
		t.Fatalf("%v", followed)
	}
	zero := 0
	s.ferryTakeReport("session-1", http.StatusOK, ferryReport{ExitsRev: "r1", MaxDevices: &zero}, false)
	if loadFerryState(s.profile).MaxDevices != 0 {
		t.Fatal("the lifted limit was not kept")
	}
}

// The fallback is the hop nearest the exit that is not Ferry's: the 前置 of a
// chain, an auto 前置's node in use (else its first candidate), or for a
// Ferry exit alone the relay subscription's first node. Without one the
// cleanup waits for the user; a route without Ferry's nodes only loses the
// source.
func TestFerryFallbackNode(t *testing.T) {
	nodes := []byte("proxies:\n  - {name: \"🇦🇺 悉尼 01\", type: socks5, server: 192.0.2.10, port: 1080}\n  - {name: \"🇯🇵 东京 01\", type: socks5, server: 192.0.2.11, port: 1080}\n")
	exits := []byte("proxies:\n  - {name: \"🇦🇺 AU\", type: socks5, server: 192.0.2.20, port: 1080}\n")
	p, _ := managedproxy.Load(t.TempDir())
	if err := p.Import(ferryRelaySourceName, "", nodes, "relay", 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := p.Import(ferrySourceName, ferryTestSub, exits, "ferry", ferryRefreshHours, ""); err != nil {
		t.Fatal(err)
	}
	sydney, tokyo := ferryNodeID(t, p, "relay", "🇦🇺 悉尼 01"), ferryNodeID(t, p, "relay", "🇯🇵 东京 01")
	exit := ferryNodeID(t, p, "ferry", "🇦🇺 AU")
	state := ferryState{Source: "ferry"}
	none := func(string) string { return "" }

	chain := p
	chain.Chain, chain.Selected = []string{tokyo, exit}, exit
	if plan := ferryCleanupPlan(chain, state, none); plan.node != tokyo || plan.wait || plan.index != 1 {
		t.Fatalf("%+v", plan)
	}
	grouped := p
	if err := grouped.SetRouteHops([]managedproxy.RouteHop{{Relay: &managedproxy.RelayGroup{Strategy: managedproxy.RelayStrategyFallback, SourceID: "relay"}}, {NodeID: exit}}); err != nil {
		t.Fatal(err)
	}
	if got := ferryCleanupPlan(grouped, state, func(string) string { return tokyo }); got.node != tokyo {
		t.Fatalf("%+v", got)
	}
	if got := ferryCleanupPlan(grouped, state, none); got.node != sydney {
		t.Fatalf("%+v", got)
	}
	alone := p
	alone.Selected = exit
	if got := ferryCleanupPlan(alone, state, none); got.node != sydney {
		t.Fatalf("%+v", got)
	}
	// No relay subscription: nothing to fall back to.
	bare := alone
	bare.Sources = bare.Sources[1:]
	if got := ferryCleanupPlan(bare, state, none); !got.wait || got.node != "" || got.index != 0 {
		t.Fatalf("%+v", got)
	}
	// The card then asks for another proxy.
	waiting := &Server{profile: t.TempDir()}
	if err := bare.Save(waiting.profile); err != nil {
		t.Fatal(err)
	}
	_ = saveFerryState(waiting.profile, ferryState{Source: "ferry", Revoked: 1, Cleanup: true})
	if status := ferryStatusOf(t, waiting); status["cleanup_wait"] != true || status["revoked"] != true {
		t.Fatalf("%v", status)
	}
	own := p
	own.Selected = tokyo
	if got := ferryCleanupPlan(own, state, none); got.node != "" || got.wait || got.index != 1 {
		t.Fatalf("%+v", got)
	}
	if got := ferryCleanupPlan(own, ferryState{}, none); got.index != -1 || got.wait {
		t.Fatalf("%+v", got)
	}
}

// The cleanup moves the route to the relay alone — an ordinary node switch —
// then removes the Ferry source and remembers the node it moved to; nothing
// of Ferry's is left for the proxy settings, and a pending cleanup that a
// sign-in cancelled does nothing.
func TestFerryCleanupFallsBackToTheRelay(t *testing.T) {
	s := testServer(t)
	p, _ := managedproxy.Load(s.profile)
	if err := p.Import(ferryRelaySourceName, "", []byte(`proxies: [{name: "🇦🇺 悉尼 01", type: socks5, server: 192.0.2.10, port: 1080}]`), "relay", 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := p.Import(ferrySourceName, ferryTestSub, []byte(`proxies: [{name: "🇦🇺 AU", type: socks5, server: 192.0.2.20, port: 1080}]`), "ferry", ferryRefreshHours, ""); err != nil {
		t.Fatal(err)
	}
	relay, exit := ferryNodeID(t, p, "relay", "🇦🇺 悉尼 01"), ferryNodeID(t, p, "ferry", "🇦🇺 AU")
	if err := p.Save(s.profile); err != nil {
		t.Fatal(err)
	}
	oldValidate, oldStart := validateProxyCore, startProxyCore
	t.Cleanup(func() { validateProxyCore, startProxyCore = oldValidate, oldStart })
	validateProxyCore = func(_ context.Context, profile string, p managedproxy.Store) error {
		_, err := p.Runtime(profile)
		return err
	}
	startProxyCore = func(context.Context, string, managedproxy.Store) error { return nil }
	if err := s.changeProxy("route", proxyInput{NodeIDs: []string{relay, exit}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := saveFerryState(s.profile, ferryState{Server: "https://ferry.example.com", Session: "session-1", Source: "ferry", MaxDevices: 2, LastUser: "张三"}); err != nil {
		t.Fatal(err)
	}
	if !s.ferryRevoked("session-1", true) {
		t.Fatal("not applied")
	}
	deadline := time.Now().Add(5 * time.Second)
	for (s.jobs.snapshot().Running || loadFerryState(s.profile).Cleanup) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if job := s.jobs.snapshot(); job.Error != "" || job.Kind != "proxy" {
		t.Fatalf("%+v", job)
	}
	after, _ := managedproxy.Load(s.profile)
	if after.Selected != relay || after.Chain != nil || after.RouteHops != nil || ferryKnownSource(after, ferryState{Source: "ferry"}, proxyInput{Name: ferrySourceName, URL: ferryTestSub}) >= 0 {
		t.Fatalf("selected=%q chain=%q sources=%d", after.Selected, after.Chain, len(after.Sources))
	}
	got := loadFerryState(s.profile)
	if got.Cleanup || got.Source != "" || got.Fallback != "🇦🇺 悉尼 01" || got.Revoked == 0 || got.LastUser != "张三" {
		t.Fatalf("%+v", got)
	}
	if s.ferryRouteInUse() {
		t.Fatal("恢复 Ferry 代理链 would still be offered")
	}
	// Signed in again before a cleanup ran: it does nothing.
	if err := saveFerryState(s.profile, ferryState{Source: "relay"}); err != nil {
		t.Fatal(err)
	}
	if err := s.ferryCleanUp(); err != nil {
		t.Fatal(err)
	}
	if again, _ := managedproxy.Load(s.profile); len(again.Sources) != len(after.Sources) {
		t.Fatal("removed a source without a pending cleanup")
	}
}

// 退出 Ferry on a limited account stops this computer's exits, so Cage
// cleans up as when signed out from elsewhere — once Ferry has answered; a
// sign-out that did not reach Ferry changes nothing. Without a limit the
// exits stay.
func TestFerryLogoutOfALimitedAccount(t *testing.T) {
	f := newLimitFerry(t)
	runs := noCleanup(t)
	s := testServer(t)
	signedIn := ferryState{Server: f.URL, User: "张三", Session: "session-1", Source: "ferry", Exits: ferryTestExits, MaxDevices: 2}
	_ = saveFerryState(s.profile, signedIn)
	f.logout = -1
	if w := request(s, "POST", "/api/ferry/logout", s.origin, "{}", true); w.Code != http.StatusBadGateway {
		t.Fatal(w.Code, w.Body.String())
	}
	if got := loadFerryState(s.profile); got.Session != "session-1" || got.Revoked != 0 || runs.Load() != 0 {
		t.Fatalf("%+v", got)
	}
	f.logout = 0
	if w := request(s, "POST", "/api/ferry/logout", s.origin, "{}", true); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"revoked":true`) {
		t.Fatal(w.Code, w.Body.String())
	}
	if got := loadFerryState(s.profile); got.Session != "" || !got.Cleanup || got.Exits != nil || runs.Load() != 1 || s.ferryRevokedAt.Load() != 0 {
		t.Fatalf("%+v runs=%d", got, runs.Load())
	}
	// Ferry ends the session at the sign-out and wakes the long poll, whose
	// news may come first: the sign-out still cleans up, and is no 「失效」.
	for _, limit := range []int{2, 0} {
		raced := signedIn
		raced.MaxDevices = limit
		_ = saveFerryState(s.profile, raced)
		f.mu.Lock()
		f.onLogout = func() {
			s.ferryTakeReport("session-1", http.StatusUnauthorized, ferryReport{Error: "session_ended"}, true)
		}
		f.mu.Unlock()
		before := runs.Load()
		if w := request(s, "POST", "/api/ferry/logout", s.origin, "{}", true); w.Code != http.StatusOK {
			t.Fatal(w.Code, w.Body.String())
		}
		got := loadFerryState(s.profile)
		if got.Session != "" || got.SessionEnded || got.Cleanup != (limit > 0) || limit > 0 && runs.Load() != before+1 {
			t.Fatalf("limit %d: %+v", limit, got)
		}
	}
	f.mu.Lock()
	f.onLogout = nil
	f.mu.Unlock()
	signedIn.MaxDevices = 0
	_ = saveFerryState(s.profile, signedIn)
	f.logout = -1
	if w := request(s, "POST", "/api/ferry/logout", s.origin, "{}", true); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	if got := loadFerryState(s.profile); got.Session != "" || got.Cleanup || got.Source != "ferry" || len(got.Exits) != 1 || runs.Load() != 2 {
		t.Fatalf("%+v", got)
	}
}

// The long poll goes through the relay with the session, waits on the last
// state, takes each answer (a new state, a new link) and stops when Ferry
// signs the computer out; one that broke is opened again.
func TestFerryEventsLongPoll(t *testing.T) {
	f := newLimitFerry(t)
	runs := noCleanup(t)
	oldRetry := ferryEventsRetry
	t.Cleanup(func() { ferryEventsRetry = oldRetry })
	ferryEventsRetry = 10 * time.Millisecond
	var followMu sync.Mutex
	var followed []string
	oldFollow := ferrySubURLUpdate
	t.Cleanup(func() { ferrySubURLUpdate = oldFollow })
	ferrySubURLUpdate = func(_ *Server, _ managedproxy.Source, sub string) bool {
		followMu.Lock()
		defer followMu.Unlock()
		followed = append(followed, sub)
		return true
	}
	profile := t.TempDir()
	p, _ := managedproxy.Load(profile)
	_ = p.Import(ferrySourceName, ferryTestSub, []byte(`proxies: [{name: "🇦🇺 AU", type: socks5, server: 192.0.2.9, port: 1}]`), "ferry", ferryRefreshHours, "")
	_ = p.Save(profile)
	s := &Server{profile: profile}
	_ = saveFerryState(profile, ferryState{Server: f.URL, Session: "session-1", Source: "ferry", Events: "state-1", MaxDevices: 2})
	next := "https://ferry.example.com/sub/own?f=cage"
	round := 0
	f.events = func(w http.ResponseWriter, r *http.Request) {
		round++
		switch round {
		case 1:
			_, _ = w.Write([]byte(`{"state":"state-2","exits_rev":"r1","sub_url":"` + next + `","max_devices":2}`))
		case 2:
			w.WriteHeader(http.StatusBadGateway) // broke: opened again
		default:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"revoked"}`))
		}
	}
	s.ferryEventsSync()
	deadline := time.Now().Add(5 * time.Second)
	for (loadFerryState(profile).Revoked == 0 || runs.Load() == 0) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	f.mu.Lock()
	polls := append([]string(nil), f.polls...)
	f.mu.Unlock()
	if len(polls) != 3 || polls[0] != "Bearer session-1 state=state-1" || polls[1] != "Bearer session-1 state=state-2" {
		t.Fatalf("%q", polls)
	}
	followMu.Lock()
	defer followMu.Unlock()
	if len(followed) != 1 || followed[0] != next || runs.Load() != 1 || loadFerryState(profile).Session != "" {
		t.Fatalf("followed %q runs %d %+v", followed, runs.Load(), loadFerryState(profile))
	}
	s.ferryEvents.mu.Lock()
	running := s.ferryEvents.cancel != nil
	s.ferryEvents.mu.Unlock()
	if running {
		t.Fatal("the long poll still runs without a session")
	}
}

// A signed-out computer still on the shared exits, after the account got a
// limit: Ferry answers cage_only, and the card says to sign in again.
func TestFerryCageOnlySubscription(t *testing.T) {
	s := &Server{profile: t.TempDir()}
	p, _ := managedproxy.Load(s.profile)
	_ = p.Import(ferrySourceName, ferryTestSub, []byte(`proxies: [{name: "🇦🇺 AU", type: socks5, server: 192.0.2.9, port: 1}]`), "ferry", ferryRefreshHours, "")
	_ = saveFerryState(s.profile, ferryState{Source: "ferry"})
	if f := s.ferryCageOnlyFailure("更新订阅", errors.New("订阅服务器返回 HTTP 404"), p, 0); f != nil {
		t.Fatal("another 404 taken for cage_only")
	}
	f := s.ferryCageOnlyFailure("更新订阅", managedproxy.ErrSubscriptionCageOnly, p, 0)
	if f == nil || f.Next != "登录 Ferry" || !loadFerryState(s.profile).SubscriptionOff {
		t.Fatalf("%+v %+v", f, loadFerryState(s.profile))
	}
	if status := ferryStatusOf(t, s); status["subscription_off"] != true {
		t.Fatalf("%v", status)
	}
	// Signed in: the long poll brings this computer's own link.
	_ = saveFerryState(s.profile, ferryState{Source: "ferry", Session: "session-1"})
	if f := s.ferryCageOnlyFailure("更新订阅", managedproxy.ErrSubscriptionCageOnly, p, 0); f != nil || loadFerryState(s.profile).SubscriptionOff {
		t.Fatal("a signed-in computer told to sign in")
	}
	if raw, _ := os.ReadFile(filepath.Join(s.profile, "ferry.json")); strings.Contains(string(raw), "private-token") {
		t.Fatal("the link reached ferry.json")
	}
}
