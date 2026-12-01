package managedproxy

import (
	"net/url"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

type renderedRuntime struct {
	Authentication, Rules []string
	Proxies               []map[string]any
}

func renderRuntime(t *testing.T, store Store, profile string) renderedRuntime {
	t.Helper()
	data, err := store.Runtime(profile)
	if err != nil {
		t.Fatal(err)
	}
	var runtime renderedRuntime
	if err := yaml.Unmarshal(data, &runtime); err != nil {
		t.Fatal(err)
	}
	return runtime
}

// accountRule is the target the rule of an account route's credential names.
func accountRule(t *testing.T, store Store, runtime renderedRuntime, id string) string {
	t.Helper()
	endpoint, err := store.NodeEndpoint(id)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(runtime.Authentication, u.User.String()) {
		t.Fatalf("%s: credential not in the core", id)
	}
	for _, rule := range runtime.Rules {
		if prefix := "IN-USER," + u.User.Username() + ","; len(rule) > len(prefix) && rule[:len(prefix)] == prefix {
			return rule[len(prefix):]
		}
	}
	t.Fatalf("%s: no rule", id)
	return ""
}

func proxyNamed(runtime renderedRuntime, name string) map[string]any {
	for _, p := range runtime.Proxies {
		if p["name"] == name {
			return p
		}
	}
	return nil
}

// A store with an airport source (hk, jp), the user's own (vps) and Ferry's
// (us, tokyo), on the route hk → us.
func accountRouteStore(t *testing.T) (Store, string, map[string]string) {
	t.Helper()
	profile := t.TempDir()
	store, err := Load(profile)
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range []struct{ id, yaml string }{
		{"airport", `proxies: [{name: hk, type: ss, server: 198.51.100.1, port: 1, cipher: aes-128-gcm, password: a}, {name: jp, type: ss, server: 198.51.100.2, port: 1, cipher: aes-128-gcm, password: b}]`},
		{"own", `proxies: [{name: vps, type: socks5, server: 198.51.100.3, port: 1}]`},
		{"ferry", `proxies: [{name: us, type: ss, server: 198.51.100.4, port: 1, cipher: aes-128-gcm, password: c}, {name: tokyo, type: ss, server: 198.51.100.5, port: 1, cipher: aes-128-gcm, password: d}]`},
	} {
		if err := store.Import(src.id, "", []byte(src.yaml), src.id, 0, ""); err != nil {
			t.Fatal(err)
		}
	}
	ids := map[string]string{}
	for _, src := range store.Sources {
		for _, n := range src.Nodes {
			ids[n.Name] = n.ID
		}
	}
	if err := store.SetRouteHops([]RouteHop{{NodeID: ids["hk"]}, {NodeID: ids["us"]}}); err != nil {
		t.Fatal(err)
	}
	store.ViaRelaySources = []string{"ferry"}
	return store, profile, ids
}

func TestFerryAccountExitsGoThroughTheEnvironmentRelay(t *testing.T) {
	store, profile, ids := accountRouteStore(t)
	runtime := renderRuntime(t, store, profile)
	// The environment's exit already dials through hk; another Ferry exit
	// gets a copy that does; the 前置's own nodes and other sources stay.
	if got := accountRule(t, store, runtime, ids["us"]); got != ids["us"] {
		t.Fatalf("environment's Ferry exit: %s", got)
	}
	got := accountRule(t, store, runtime, ids["tokyo"])
	if p := proxyNamed(runtime, got); p == nil || p["dialer-proxy"] != ids["hk"] || p["server"] != "198.51.100.5" {
		t.Fatalf("another Ferry exit is not dialed through the 前置: %s %v", got, p)
	}
	for _, name := range []string{"hk", "jp", "vps"} {
		if got := accountRule(t, store, runtime, ids[name]); got != ids[name] {
			t.Fatalf("%s: %s", name, got)
		}
	}
	// An auto 前置: through its group.
	if err := store.SetRouteHops([]RouteHop{{Relay: &RelayGroup{Strategy: RelayStrategyFallback, SourceID: "airport"}}, {NodeID: ids["us"]}}); err != nil {
		t.Fatal(err)
	}
	runtime = renderRuntime(t, store, profile)
	got = accountRule(t, store, runtime, ids["tokyo"])
	if p := proxyNamed(runtime, got); p == nil || p["dialer-proxy"] != relayGroupPrefix+"0" {
		t.Fatalf("Ferry exit with an auto 前置: %s %v", got, p)
	}
	// Ferry's exit between two hops: through the hop before it, as the
	// environment dials it (2026-12-01, it went out directly).
	if err := store.SetRouteHops([]RouteHop{{NodeID: ids["hk"]}, {NodeID: ids["us"]}, {NodeID: ids["vps"]}}); err != nil {
		t.Fatal(err)
	}
	runtime = renderRuntime(t, store, profile)
	got = accountRule(t, store, runtime, ids["us"])
	if p := proxyNamed(runtime, got); p == nil || p["dialer-proxy"] != ids["hk"] || p["server"] != "198.51.100.4" {
		t.Fatalf("Ferry exit in the middle of the route: %s %v", got, p)
	}
	// First in the route, nothing is before it.
	if err := store.SetRouteHops([]RouteHop{{NodeID: ids["us"]}, {NodeID: ids["vps"]}}); err != nil {
		t.Fatal(err)
	}
	runtime = renderRuntime(t, store, profile)
	if p := proxyNamed(runtime, accountRule(t, store, runtime, ids["us"])); p == nil || p["dialer-proxy"] != nil {
		t.Fatalf("Ferry exit first in the route: %v", p)
	}
	// One node, no 前置: as imported.
	store.RouteHops, store.Chain, store.Selected = nil, nil, ids["us"]
	runtime = renderRuntime(t, store, profile)
	if got := accountRule(t, store, runtime, ids["tokyo"]); got != ids["tokyo"] {
		t.Fatalf("no 前置: %s", got)
	}
}

func TestAccountChoosesARelayForItsExit(t *testing.T) {
	store, profile, ids := accountRouteStore(t)
	route := AccountRouteID(ids["vps"], ids["jp"])
	if route == ids["vps"] || !validRouteID(route) || AccountRouteID(ids["vps"], "") != ids["vps"] {
		t.Fatalf("route ID %q", route)
	}
	if store.HasAccountRoute(route) {
		t.Fatal("an unregistered pair has a route")
	}
	if _, err := store.NodeEndpoint(route); err == nil {
		t.Fatal("an unregistered pair got a credential")
	}
	store.AccountVias = []AccountVia{{Exit: ids["vps"], Via: ids["jp"]}}
	runtime := renderRuntime(t, store, profile)
	got := accountRule(t, store, runtime, route)
	if p := proxyNamed(runtime, got); p == nil || p["dialer-proxy"] != ids["jp"] || p["server"] != "198.51.100.3" {
		t.Fatalf("pair route: %s %v", got, p)
	}
	// The exit alone still goes out directly, for another account.
	if got := accountRule(t, store, runtime, ids["vps"]); got != ids["vps"] {
		t.Fatalf("exit without 前置: %s", got)
	}
	if store.AccountExit(route) != ids["vps"] || store.AccountExit(ids["vps"]) != ids["vps"] {
		t.Fatal("AccountExit")
	}
	for _, tc := range []struct {
		exit, via string
		want      error
	}{
		{ids["vps"], ids["tokyo"], ErrAccountViaFerry},
		{ids["vps"], ids["vps"], ErrAccountViaGone},
		{ids["vps"], "000000000000000000000000", ErrAccountViaGone},
	} {
		if err := store.CheckAccountRoute(tc.exit, tc.via); err != tc.want {
			t.Errorf("%s via %s: %v, want %v", tc.exit, tc.via, err, tc.want)
		}
	}
	if store.CheckAccountRoute(ids["tokyo"], ids["hk"]) == nil {
		t.Error("a Ferry exit took a chosen 前置")
	}
	// The 前置 removed: no route, and the account is told why.
	store.Sources[0].Nodes = store.Sources[0].Nodes[:1] // drops jp
	runtime = renderRuntime(t, store, profile)
	if _, err := store.NodeEndpoint(route); err != ErrAccountViaGone {
		t.Fatalf("removed 前置: %v", err)
	}
	if slices.ContainsFunc(runtime.Authentication, func(a string) bool { return strings.HasPrefix(a, nodeUser(route)+":") }) {
		t.Fatal("a broken pair kept its credential")
	}
}

func validRouteID(id string) bool {
	if len(id) != 24 {
		return false
	}
	for _, c := range id {
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}
