package cage

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/Lee-xeo/Claude-Cage/internal/usererror"
)

// The core's classified dial failures (upstream #1189) in our three lines:
// the step, the hop, and a check that fits it (probeDialFailure).
func TestExitProbeNamesTheStepTheCoreStoppedAt(t *testing.T) {
	for _, tc := range []struct {
		record string
		cause  error
		want   []string
		route  bool
	}{
		{"bind/interface-missing", ErrProxyBindFailed, []string{"本机网卡已不存在", "重新检测"}, false},
		{"bind/address-unavailable hop=single", ErrInterfaceDialRefused, []string{"地址不可用", "10049", "TUN"}, false},
		{"bind/refused", ErrProxyBindFailed, []string{"不允许代理核心", "防火墙"}, false},
		{"resolve/not-found hop=exit", ErrProxyResolveFailed, []string{"代理链出口节点的域名没有解析到地址", "更新订阅"}, true},
		{"resolve/unavailable", ErrProxyResolveFailed, []string{"DNS 都没有应答"}, false},
		{"connect/refused hop=relay", ErrProxyConnectFailed, []string{"代理链前置节点拒绝了连接", "端口没有开放"}, true},
		{"connect/timeout hop=single", ErrProxyConnectFailed, []string{"连接所选节点超时"}, true},
		{"connect/unreachable", ErrProxyConnectFailed, []string{"没有到代理节点的路由"}, true},
		{"connect/reset", ErrProxyConnectFailed, []string{"连接被重置"}, true},
		{"handshake/certificate hop=exit", ErrProxyHandshakeFailed, []string{"证书没有通过验证"}, true},
		{"handshake/ech hop=single", ErrProxyHandshakeFailed, []string{"所选节点的 ECH 配置不可用", "ech-opts"}, true},
		{"handshake/not-tls", ErrProxyHandshakeFailed, []string{"没有按 TLS 应答"}, true},
		{"handshake/rejected", ErrProxyHandshakeFailed, []string{"拒绝了认证"}, true},
		{"handshake/timeout", ErrProxyHandshakeFailed, []string{"没有等到应答", "UDP"}, true},
		{"handshake/closed hop=relay", ErrProxyHandshakeFailed, []string{"代理链前置节点在握手完成前关闭了连接"}, true},
		{"handshake/tls", ErrProxyHandshakeFailed, []string{"TLS 握手失败", "client-fingerprint"}, true},
		{"handshake/reality hop=exit", ErrRealityAuthFailed, []string{"代理链出口节点的 REALITY 认证没有通过"}, true},
	} {
		t.Run(tc.record, func(t *testing.T) {
			store := useDiagnosticStore(t)
			services := stallingTLSServices(t, func() {
				_ = store.Record("warn", "proxy", managedproxy.DialFailureMarker+tc.record)
			})
			// A hop is named through the applied route only; there a record
			// without a hop is another node's and does not count.
			ctx := context.Background()
			if strings.Contains(tc.record, " hop=") {
				ctx = context.WithValue(ctx, selectedRouteProbe{}, true)
			}
			ip, err := probeExitIPServices(ctx, &http.Client{Timeout: 150 * time.Millisecond}, services, time.Minute, "")
			if ip != "" || !errors.Is(err, tc.cause) || errors.Is(err, ErrTLSHandshakeFailed) {
				t.Fatalf("got ip=%q err=%v, want %v", ip, err, tc.cause)
			}
			f, ok := usererror.AsFailure(err)
			if !ok || f.Route != tc.route {
				t.Fatalf("failure %+v (route %v)", f, tc.route)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("missing %q: %s", want, err)
				}
			}
		})
	}
}

// A node that takes the connection and drops it leaves no dial failure in
// the core's log; with the connectivity address unreachable too, the probe
// says the node did not forward (upstream f23a7900).
func TestExitProbeNamesANodeThatDoesNotForward(t *testing.T) {
	useDiagnosticStore(t)
	addr := closingTLSListener(t, func() {})
	unreachable := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, _ := w.(http.Hijacker)
		conn, _, _ := hj.Hijack()
		conn.Close()
	}))
	defer unreachable.Close()
	services := []exitProbeService{{id: "a", name: "主检测服务", endpoint: "https://" + addr}}
	_, err := probeExitIPServices(context.Background(), &http.Client{Timeout: 2 * time.Second}, services, time.Minute, unreachable.URL)
	if !errors.Is(err, ErrProxyConnectFailed) || !strings.Contains(err.Error(), "没有转发数据") {
		t.Fatalf("expected the node not forwarding, got %v", err)
	}
}

// The DNS check names the node failure above its endpoints only when none
// answered (upstream df0b8f11).
func TestDNSNodeFailureOnlyWhenNoEndpointAnswered(t *testing.T) {
	store := useDiagnosticStore(t)
	started := time.Now().Add(-time.Second)
	_ = store.Record("warn", "proxy", managedproxy.DialFailureMarker+"connect/refused hop=relay")
	failed := []DNSEndpointCheck{{Endpoint: "https://a/dns-query", Result: "connection"}, {Endpoint: "https://b/dns-query", Result: "connection"}}
	f := DNSNodeFailure(started, failed)
	if f == nil || !strings.Contains(f.Error(), "检查加密 DNS 失败") || !strings.Contains(f.Error(), "代理链前置节点拒绝了连接") || len(f.Tools) != 0 {
		t.Fatalf("node failure: %+v", f)
	}
	if DNSNodeFailure(started, append(failed, DNSEndpointCheck{Result: "ok"})) != nil {
		t.Fatal("an endpoint answered, yet the node was blamed")
	}
}

// A node the core dialed meanwhile off the applied route (a speed test of a
// dead node) is not why the endpoints failed.
func TestDNSNodeFailureIgnoresOtherNodes(t *testing.T) {
	store := useDiagnosticStore(t)
	started := time.Now().Add(-time.Second)
	_ = store.Record("warn", "proxy", managedproxy.DialFailureMarker+"connect/timeout")
	if f := DNSNodeFailure(started, []DNSEndpointCheck{{Endpoint: "https://a/dns-query", Result: "connection"}}); f != nil {
		t.Fatalf("an off-route dial was blamed: %+v", f)
	}
}

// A service that got past the proxy to its target answered for itself: a
// dial failure in the shared core log (a reset elsewhere on the route) does
// not replace what it said (cage-4d, batch 2).
func TestExitProbeKeepsTargetAnswerOverDialRecord(t *testing.T) {
	store := useDiagnosticStore(t)
	service := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = store.Record("warn", "proxy", managedproxy.DialFailureMarker+"connect/reset hop=exit")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer service.Close()
	services := []exitProbeService{{id: "limited", name: "主检测服务", endpoint: service.URL}}
	_, err := probeExitIPServices(context.WithValue(t.Context(), selectedRouteProbe{}, true), service.Client(), services, time.Minute, "")
	if err == nil || errors.Is(err, ErrProxyConnectFailed) || !strings.Contains(err.Error(), "429") {
		t.Fatalf("expected the service's own answer, got %v", err)
	}
}
