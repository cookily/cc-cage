package workbench

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
)

// Account exits and their 前置 (user, 2026-12-01): Ferry's exits go through
// the environment's 前置, other nodes through one the account chose, and
// accounts on a Ferry exit move with it.
func accountRouteServer(t *testing.T) (*Server, map[string]string) {
	t.Helper()
	s := testServer(t)
	p, err := managedproxy.Load(s.profile)
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range []struct{ id, name, yaml string }{
		{"relay", "前置订阅", `proxies: [{name: hk, type: socks5, server: 192.0.2.10, port: 1}, {name: jp, type: socks5, server: 192.0.2.11, port: 1}]`},
		{"ferry", ferrySourceName, `proxies: [{name: "🇦🇺 AU", type: socks5, server: 192.0.2.20, port: 1}, {name: "🇯🇵 JP", type: socks5, server: 192.0.2.21, port: 1}]`},
	} {
		if err := p.Import(src.name, "", []byte(src.yaml), src.id, 0, ""); err != nil {
			t.Fatal(err)
		}
	}
	ids := map[string]string{}
	for _, src := range p.Sources {
		for _, n := range src.Nodes {
			ids[n.Name] = n.ID
		}
	}
	if err := p.SetRouteHops([]managedproxy.RouteHop{{NodeID: ids["hk"]}, {NodeID: ids["🇦🇺 AU"]}}); err != nil {
		t.Fatal(err)
	}
	if err := p.Save(s.profile); err != nil {
		t.Fatal(err)
	}
	if err := saveFerryState(s.profile, ferryState{Source: "ferry"}); err != nil {
		t.Fatal(err)
	}
	return s, ids
}

const (
	routeAccountA = "aaaaaaaaaaaaaaaaaaaaaaaa"
	routeAccountB = "bbbbbbbbbbbbbbbbbbbbbbbb"
	routePending  = "cccccccccccccccccccccccc"
)

func TestAccountExitChecksItsRelay(t *testing.T) {
	s, ids := accountRouteServer(t)
	for _, tc := range []struct {
		exit, via string
		ok        bool
		want      error
	}{
		{exit: ids["qa"], via: ids["hk"], ok: true},
		{exit: ids["qa"], ok: true},
		{exit: ids["🇯🇵 JP"], ok: true},
		{exit: ids["qa"], via: ids["🇯🇵 JP"], want: managedproxy.ErrAccountViaFerry},
		{exit: ids["qa"], via: ids["qa"], want: managedproxy.ErrAccountViaGone},
		{exit: ids["🇯🇵 JP"], via: ids["hk"]},
	} {
		err := s.validateAccountNode(tc.exit, tc.via)
		if tc.ok != (err == nil) || tc.want != nil && !errors.Is(err, tc.want) {
			t.Errorf("%s via %q: %v", tc.exit, tc.via, err)
		}
	}
	list := claudeAccountList{Accounts: []claudeAccount{
		{ID: routeAccountA, Source: "managed", ProxyNodeID: ids["qa"], ProxyViaID: ids["hk"], Enabled: true},
		{ID: routeAccountB, Source: "managed", ProxyNodeID: ids["qa"], ProxyViaID: ids["hk"], Enabled: true},
	}, PendingLogin: routePending, PendingProxyNode: ids["qa"], PendingProxyVia: ids["jp"]}
	if err := s.saveClaudeAccounts(list); err != nil {
		t.Fatal(err)
	}
	p, _ := managedproxy.Load(s.profile)
	ferry, vias := s.accountRoutes(p)
	want := []managedproxy.AccountVia{{Exit: ids["qa"], Via: ids["hk"]}, {Exit: ids["qa"], Via: ids["jp"]}}
	if !slices.Equal(ferry, []string{"ferry"}) || !slices.Equal(vias, want) {
		t.Fatalf("routes: %v %v", ferry, vias)
	}
	if got := list.Accounts[0].route(); got != managedproxy.AccountRouteID(ids["qa"], ids["hk"]) || got == ids["qa"] {
		t.Fatalf("account route %q", got)
	}
	// A 前置 without an exit is a damaged record.
	list.Accounts[1].ProxyNodeID = ""
	if err := writePrivate(s.profile+"/claude-accounts.json", list); err != nil {
		t.Fatal(err)
	}
	if _, err := s.loadClaudeAccounts(); err == nil {
		t.Fatal("a 前置 without an exit was accepted")
	}
}

// The core restarts only for an account route it lacks; one that cannot
// start during another job waits for the network monitor.
func TestAccountRoutesRestartTheCoreOnlyWhenMissing(t *testing.T) {
	s, ids := accountRouteServer(t)
	cfg, _ := loadConfig(s.configPath)
	p, _ := managedproxy.Load(s.profile)
	p.Revision = "account-routes"
	p.ViaRelaySources = []string{"ferry"}
	if err := p.Save(s.profile); err != nil {
		t.Fatal(err)
	}
	cfg.ProxyURL, cfg.ProxyRevision = p.Endpoint(), p.Revision
	if err := writePrivate(s.configPath, cfg); err != nil {
		t.Fatal(err)
	}
	if s.accountRoutesStale() {
		t.Fatal("stale with no account 前置")
	}
	// An exit without a 前置, and back to the environment: nothing to apply.
	if err := s.accountRouteApplied(ids["qa"]); err != nil {
		t.Fatal(err)
	}
	list := claudeAccountList{Accounts: []claudeAccount{}, PendingLogin: routePending}
	if err := s.saveClaudeAccounts(list); err != nil {
		t.Fatal(err)
	}
	s.setJobForTest(Job{ID: "busy", Kind: "start", Running: true})
	if err := s.setLoginDraftNode(routePending, "", nil); err != nil {
		t.Fatal(err)
	}
	if s.applyAccountRoutesNow(true) != "" || s.accountRoutesPending.Load() {
		t.Fatal("the environment's exit asked for a core restart")
	}
	// A chosen 前置 the core lacks, during another job: queued.
	hk := ids["hk"]
	if err := s.setLoginDraftNode(routePending, ids["qa"], &hk); err != nil {
		t.Fatal(err)
	}
	if s.applyAccountRoutesNow(true) != "" || !s.accountRoutesStale() || !s.accountRoutesPending.Load() {
		t.Fatal("a missing account route was not queued")
	}
	if err := s.accountRouteApplied(managedproxy.AccountRouteID(ids["qa"], ids["hk"])); !errors.Is(err, managedproxy.ErrAccountViaNotApplied) {
		t.Fatalf("missing route: %v", err)
	}
	// Other accounts' routes do not block this one.
	if err := s.accountRouteApplied(ids["qa"]); err != nil {
		t.Fatalf("an account without a 前置 was held up: %v", err)
	}
	// An unreadable account list keeps the pairs the store has.
	p.AccountVias = []managedproxy.AccountVia{{Exit: ids["qa"], Via: ids["jp"]}}
	if err := os.WriteFile(filepath.Join(s.profile, "claude-accounts.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, vias := s.accountRoutes(p); !slices.Equal(vias, p.AccountVias) {
		t.Fatalf("pairs dropped: %v", vias)
	}
}

// Ferry's state that cannot be read now is not "no Ferry": its exits would be
// dialed directly. Without the file there is no Ferry.
func TestUnreadableFerryStateKeepsItsSource(t *testing.T) {
	s, ids := accountRouteServer(t)
	p, _ := managedproxy.Load(s.profile)
	p.ViaRelaySources = []string{"ferry"}
	path := filepath.Join(s.profile, "ferry.json")
	for name, damage := range map[string]func() error{
		"invalid":   func() error { return os.WriteFile(path, []byte("{"), 0o600) },
		"too large": func() error { return os.WriteFile(path, make([]byte, 64<<10), 0o600) },
		"not a file": func() error {
			if err := os.Remove(path); err != nil {
				return err
			}
			return os.Mkdir(path, 0o700)
		},
	} {
		if err := damage(); err != nil {
			t.Fatal(err)
		}
		if ferry, _ := s.accountRoutes(p); !slices.Equal(ferry, p.ViaRelaySources) {
			t.Errorf("%s: %v", name, ferry)
		}
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
		if err := saveFerryState(s.profile, ferryState{Source: "ferry"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if ferry, _ := s.accountRoutes(p); len(ferry) != 0 {
		t.Fatalf("signed out of Ferry: %v", ferry)
	}
	_ = ids
}

func TestFerryUpdateMovesBoundAccountsToTheNewExit(t *testing.T) {
	s, ids := accountRouteServer(t)
	list := claudeAccountList{Accounts: []claudeAccount{
		{ID: routeAccountA, Source: "managed", ProxyNodeID: ids["🇦🇺 AU"], Enabled: true},
		{ID: routeAccountB, Source: "managed", ProxyNodeID: ids["qa"], ProxyViaID: ids["hk"], Enabled: true},
	}, PendingLogin: routePending, PendingProxyNode: ids["🇦🇺 AU"]}
	if err := s.saveClaudeAccounts(list); err != nil {
		t.Fatal(err)
	}
	p, _ := managedproxy.Load(s.profile)
	index := slices.IndexFunc(p.Sources, func(src managedproxy.Source) bool { return src.ID == "ferry" })
	before := slices.Clone(p.Sources[index].Nodes)
	// Not applied yet (an update put off): nothing moves.
	s.ferryFollowAccounts("ferry", before)
	if got, _ := s.loadClaudeAccounts(); got.Accounts[0].ProxyNodeID != ids["🇦🇺 AU"] {
		t.Fatal("an account moved before the update was applied")
	}
	// Ferry renamed AU and listed JP first: the same region wins.
	p.RouteHops, p.Chain, p.Selected = nil, nil, ids["hk"]
	if err := p.Import(ferrySourceName, "", []byte(`proxies: [{name: "🇯🇵 JP", type: socks5, server: 192.0.2.21, port: 1}, {name: "🇦🇺 悉尼", type: socks5, server: 192.0.2.22, port: 1}]`), "ferry", 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := p.Save(s.profile); err != nil {
		t.Fatal(err)
	}
	sydney := ""
	for _, n := range p.Sources[index].Nodes {
		if n.Name == "🇦🇺 悉尼" {
			sydney = n.ID
		}
	}
	s.ferryFollowAccounts("ferry", before)
	got, err := s.loadClaudeAccounts()
	if err != nil {
		t.Fatal(err)
	}
	if got.Accounts[0].ProxyNodeID != sydney || got.PendingProxyNode != sydney {
		t.Fatalf("Ferry accounts did not follow: %q, pending %q, want %q", got.Accounts[0].ProxyNodeID, got.PendingProxyNode, sydney)
	}
	if got.Accounts[1].ProxyNodeID != ids["qa"] || got.Accounts[1].ProxyViaID != ids["hk"] {
		t.Fatal("an account on the user's own exit moved")
	}
}

func TestProxyStatusNamesFerrySourceAndAccountRelay(t *testing.T) {
	s, ids := accountRouteServer(t)
	w := request(s, "GET", "/api/proxy", s.origin, "", true)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var status struct {
		Sources []struct {
			ID    string `json:"id"`
			Ferry bool   `json:"ferry"`
		} `json:"sources"`
		AccountVia string `json:"account_via"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	for _, src := range status.Sources {
		if src.Ferry != (src.ID == "ferry") {
			t.Errorf("source %s ferry=%v", src.ID, src.Ferry)
		}
	}
	if status.AccountVia != "hk" {
		t.Fatalf("account_via %q", status.AccountVia)
	}
	_ = ids
}
