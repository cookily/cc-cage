package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
)

// routeApplyServer has an applied route and a core that runs, or not: only
// the core itself is replaced, so a job applies the store for real.
func routeApplyServer(t *testing.T, running *bool) (*Server, map[string]string) {
	t.Helper()
	s, ids := accountRouteServer(t)
	oldValidate, oldStart, oldRunning, oldCarries := validateProxyCore, startProxyCore, proxyCoreRunning, proxyCarriesConnections
	t.Cleanup(func() {
		validateProxyCore, startProxyCore, proxyCoreRunning, proxyCarriesConnections = oldValidate, oldStart, oldRunning, oldCarries
	})
	validateProxyCore = func(_ context.Context, profile string, p managedproxy.Store) error {
		_, err := p.Runtime(profile)
		return err
	}
	startProxyCore = func(context.Context, string, managedproxy.Store) error { return nil }
	proxyCoreRunning = func(context.Context, string, managedproxy.Store) bool { return *running }
	proxyCarriesConnections = func(context.Context, string) bool { return false }
	if err := s.changeProxy("restart", proxyInput{}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.saveClaudeAccounts(claudeAccountList{Accounts: []claudeAccount{
		{ID: routeAccountA, Source: "managed", Email: "a@example.test", Status: "ready", Enabled: true},
	}}); err != nil {
		t.Fatal(err)
	}
	return s, ids
}

func changeAccounts(s *Server, input map[string]any) *httptest.ResponseRecorder {
	body, _ := json.Marshal(input)
	return request(s, "POST", "/api/claude-accounts", s.origin, string(body), true)
}

func accountExit(t *testing.T, s *Server) [2]string {
	t.Helper()
	list, err := s.loadClaudeAccounts()
	if err != nil {
		t.Fatal(err)
	}
	return [2]string{list.Accounts[0].ProxyNodeID, list.Accounts[0].ProxyViaID}
}

func applyJobOf(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var reply struct {
		ApplyJob string `json:"apply_job"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &reply) != nil {
		t.Fatal(w.Code, w.Body.String())
	}
	return reply.ApplyJob
}

func routePendingInPanel(t *testing.T, s *Server) bool {
	t.Helper()
	view, _, err := s.claudePanelView(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return view.Accounts[0].RoutePending
}

// A route the running core lacks is saved and applied only once the user
// agreed (user, 2026-12-01); the saved one is what is applied (M1).
func TestAccountRouteIsConfirmedSavedAndApplied(t *testing.T) {
	running := true
	s, ids := routeApplyServer(t, &running)
	change := map[string]any{"action": "update", "id": routeAccountA, "proxy_node_id": ids["qa"], "proxy_via_id": ids["hk"]}
	w := changeAccounts(s, change)
	if w.Code != http.StatusConflict || w.Header().Get("X-Cage-Recovery") != accountRouteConfirm {
		t.Fatal(w.Code, w.Header(), w.Body.String())
	}
	if got := accountExit(t, s); got != [2]string{} || s.jobs.snapshot().ID != "" || s.accountRoutesPending.Load() {
		t.Fatalf("changed before the user agreed: %v %+v", got, s.jobs.snapshot())
	}

	change["confirm_apply"] = true
	job := applyJobOf(t, changeAccounts(s, change))
	if got := accountExit(t, s); got != [2]string{ids["qa"], ids["hk"]} {
		t.Fatalf("not saved: %v", got)
	}
	if done := awaitJobIdle(t, &s.jobs); job == "" || done.ID != job || done.Error != "" || done.Kind != "proxy" {
		t.Fatalf("job %q: %+v", job, done)
	}
	route := managedproxy.AccountRouteID(ids["qa"], ids["hk"])
	if err := s.accountRouteApplied(route); err != nil {
		t.Fatalf("the core still lacks the route: %v", err)
	}
	if routePendingInPanel(t, s) {
		t.Fatal("an applied route is shown as pending")
	}

	// In the core: no question, no restart.
	delete(change, "confirm_apply")
	if job := applyJobOf(t, changeAccounts(s, change)); job != "" {
		t.Fatalf("restarted again: %s", job)
	}
}

// While another job runs, the saved route waits for its end; the first use
// used to find it neither applied nor queued (M1).
func TestAccountRouteWaitsForTheRunningJob(t *testing.T) {
	running := true
	s, ids := routeApplyServer(t, &running)
	s.setJobForTest(Job{ID: "busy", Kind: "start", Running: true})
	change := map[string]any{"action": "update", "id": routeAccountA, "proxy_node_id": ids["qa"], "proxy_via_id": ids["hk"], "confirm_apply": true}
	if job := applyJobOf(t, changeAccounts(s, change)); job != "" || !s.accountRoutesPending.Load() {
		t.Fatalf("job %q, queued %v", job, s.accountRoutesPending.Load())
	}
	if !routePendingInPanel(t, s) {
		t.Fatal("a route that waits is shown as applied")
	}
	s.setJobForTest(Job{})
	s.refreshProxySubscriptions()
	if done := awaitJobIdle(t, &s.jobs); done.Kind != "proxy" || done.Error != "" || s.accountRoutesPending.Load() {
		t.Fatalf("%+v", done)
	}
	if routePendingInPanel(t, s) {
		t.Fatal("the queued route did not go in")
	}
}

// A core that does not run cuts nothing off: no question, and its next start
// renders the route.
func TestAccountRouteNeedsNoConfirmationWithoutACore(t *testing.T) {
	running := false
	s, ids := routeApplyServer(t, &running)
	change := map[string]any{"action": "update", "id": routeAccountA, "proxy_node_id": ids["qa"], "proxy_via_id": ids["hk"]}
	if job := applyJobOf(t, changeAccounts(s, change)); job != "" {
		t.Fatalf("job %q for a core that does not run", job)
	}
	if got := accountExit(t, s); got != [2]string{ids["qa"], ids["hk"]} || routePendingInPanel(t, s) {
		t.Fatalf("%v", got)
	}
	// A job queued before the core stopped does not start it.
	started := false
	startProxyCore = func(context.Context, string, managedproxy.Store) error { started = true; return nil }
	if err := s.applyAccountRoutes(true); err != nil || started {
		t.Fatalf("started a stopped core: %v", err)
	}
}

// Changing the exit keeps the 前置; only "" turns it off. It goes away with
// the exit, or with a Ferry exit, and must be chosen again when the new exit
// is the 前置 itself (user, 2026-12-01).
func TestAccountKeepsItsRelayWhenTheExitChanges(t *testing.T) {
	running := false
	s, ids := routeApplyServer(t, &running)
	set := func(exit, via string) {
		t.Helper()
		list, _ := s.loadClaudeAccounts()
		list.Accounts[0].ProxyNodeID, list.Accounts[0].ProxyViaID = exit, via
		if err := s.saveClaudeAccounts(list); err != nil {
			t.Fatal(err)
		}
	}
	update := func(exit string, extra map[string]any) *httptest.ResponseRecorder {
		change := map[string]any{"action": "update", "id": routeAccountA, "proxy_node_id": exit}
		for k, v := range extra {
			change[k] = v
		}
		return changeAccounts(s, change)
	}
	for name, tc := range map[string]struct {
		exit  string
		extra map[string]any
		want  [2]string
	}{
		"another exit":                    {ids["jp"], nil, [2]string{ids["jp"], ids["hk"]}},
		"the same exit":                   {ids["qa"], nil, [2]string{ids["qa"], ids["hk"]}},
		"turned off":                      {ids["qa"], map[string]any{"proxy_via_id": ""}, [2]string{ids["qa"], ""}},
		"another relay":                   {ids["qa"], map[string]any{"proxy_via_id": ids["jp"]}, [2]string{ids["qa"], ids["jp"]}},
		"a Ferry exit":                    {ids["🇯🇵 JP"], nil, [2]string{ids["🇯🇵 JP"], ""}},
		"the environment's exit":          {"", nil, [2]string{"", ""}},
		"the environment's exit, a relay": {"", map[string]any{"proxy_via_id": ids["jp"]}, [2]string{"", ""}},
	} {
		set(ids["qa"], ids["hk"])
		if w := update(tc.exit, tc.extra); w.Code != http.StatusOK {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		} else if got := accountExit(t, s); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	for name, tc := range map[string]struct {
		exit  string
		extra map[string]any
		want  error
	}{
		"the relay itself":         {ids["hk"], nil, managedproxy.ErrAccountViaIsExit},
		"the relay itself, again":  {ids["hk"], map[string]any{"proxy_via_id": ids["hk"]}, managedproxy.ErrAccountViaIsExit},
		"a relay for a Ferry exit": {ids["🇯🇵 JP"], map[string]any{"proxy_via_id": ids["hk"]}, nil},
		"a Ferry relay":            {ids["qa"], map[string]any{"proxy_via_id": ids["🇯🇵 JP"]}, managedproxy.ErrAccountViaFerry},
	} {
		set(ids["qa"], ids["hk"])
		w := update(tc.exit, tc.extra)
		if w.Code != http.StatusConflict || tc.want != nil && !strings.Contains(w.Body.String(), tc.want.Error()) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
		if got := accountExit(t, s); got != [2]string{ids["qa"], ids["hk"]} {
			t.Errorf("%s changed the account: %v", name, got)
		}
	}
	// A 前置 that is gone never becomes a direct route.
	set(ids["qa"], routeAccountB)
	if w := update(ids["jp"], nil); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), managedproxy.ErrAccountViaGone.Error()) {
		t.Errorf("a removed relay: %d %s", w.Code, w.Body.String())
	}
}

// The sign-in of an added account goes out through a new pair: it is applied
// before the sign-in starts, which holds the operation lock the job needs (H3).
func TestLoginExitIsAppliedBeforeTheSignIn(t *testing.T) {
	running := true
	s, ids := routeApplyServer(t, &running)
	node, via := ids["qa"], ids["hk"]
	if err := s.checkLoginExit(node, &via); !errors.Is(err, errAccountRouteConfirm) {
		t.Fatalf("sign-in: %v", err)
	}
	login := map[string]any{"action": "login_exit", "proxy_node_id": node, "proxy_via_id": via}
	w := changeAccounts(s, login)
	if w.Code != http.StatusConflict || w.Header().Get("X-Cage-Recovery") != accountRouteConfirm {
		t.Fatal(w.Code, w.Body.String())
	}
	if list, _ := s.loadClaudeAccounts(); list.PendingLogin != "" || list.PendingProxyNode != "" {
		t.Fatalf("saved before the user agreed: %+v", list)
	}
	login["confirm_apply"] = true
	job := applyJobOf(t, changeAccounts(s, login))
	if done := awaitJobIdle(t, &s.jobs); job == "" || done.ID != job || done.Error != "" {
		t.Fatalf("job %q: %+v", job, done)
	}
	list, _ := s.loadClaudeAccounts()
	if list.PendingLogin == "" || list.PendingProxyNode != node || list.PendingProxyVia != via {
		t.Fatalf("draft %+v", list)
	}
	// The sign-in now starts at once, with the same exit.
	if err := s.checkLoginExit(node, &via); err != nil {
		t.Fatalf("sign-in: %v", err)
	}
	if err := s.setLoginDraftNode(list.PendingLogin, node, &via); err != nil {
		t.Fatal(err)
	}
	if err := s.accountRouteApplied(managedproxy.AccountRouteID(node, via)); err != nil {
		t.Fatalf("the sign-in's route: %v", err)
	}
	p, _ := managedproxy.Load(s.profile)
	if !slices.Contains(p.AccountVias, managedproxy.AccountVia{Exit: node, Via: via}) {
		t.Fatalf("%+v", p.AccountVias)
	}
}

// A route nobody confirmed (a job that failed, an upgrade) does not cut
// connections: it goes in when there are none.
func TestUnconfirmedAccountRouteWaitsForIdleConnections(t *testing.T) {
	s, gate, starts, busy := quietRefreshServer(t, spareNodeAdded)
	p, err := managedproxy.Load(s.profile)
	if err != nil {
		t.Fatal(err)
	}
	for i := range p.Sources {
		p.Sources[i].Interval = 0 // only the account's route is due
	}
	if err := p.Import("own", "", []byte(`proxies: [{name: own, type: socks5, server: 192.0.2.30, port: 1}]`), "own", 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := p.Save(s.profile); err != nil {
		t.Fatal(err)
	}
	exit, via := p.Sources[len(p.Sources)-1].Nodes[0].ID, p.Selected
	if err := s.saveClaudeAccounts(claudeAccountList{Accounts: []claudeAccount{
		{ID: routeAccountA, Source: "managed", ProxyNodeID: exit, ProxyViaID: via, Enabled: true},
	}}); err != nil {
		t.Fatal(err)
	}
	route := managedproxy.AccountRouteID(exit, via)
	if err := s.accountRouteApplied(route); !errors.Is(err, managedproxy.ErrAccountViaNotApplied) {
		t.Fatal(err)
	}
	runScheduledRefresh(t, s)
	if *starts != 0 || gate.Status().Mode != cage.GateOpen || !s.accountRoutesWaiting.Load() {
		t.Fatalf("cut connections: %d core starts", *starts)
	}
	*busy = false
	oldRunning := proxyCoreRunning
	t.Cleanup(func() { proxyCoreRunning = oldRunning })
	proxyCoreRunning = func(context.Context, string, managedproxy.Store) bool { return true }
	runScheduledRefresh(t, s)
	if *starts != 1 || s.accountRoutesWaiting.Load() {
		t.Fatalf("idle: %d core starts, %+v", *starts, s.jobs.snapshot())
	}
	if p, _ := managedproxy.Load(s.profile); !p.HasAccountRoute(route) {
		t.Fatal("the route did not go in")
	}
}
