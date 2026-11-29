package cage

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const coreInterfaceRefusal = "[ip] connect error: dial tcp [ip]: connectex: The requested address is not valid in its context."

// closingTLSListener accepts TCP and closes at once, as the core does after
// Windows refuses its dial to the node; clients see an EOF in the handshake.
// onAccept runs for every connection, standing in for the core's log line.
func closingTLSListener(t *testing.T, onAccept func()) string {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			onAccept()
			_ = conn.Close()
		}
	}()
	return ln.Addr().String()
}

func TestExitProbeReportsCoreInterfaceDialRefusal(t *testing.T) {
	store := useDiagnosticStore(t)
	addr := closingTLSListener(t, func() { _ = store.Record("warn", "proxy", coreInterfaceRefusal) })
	services := []exitProbeService{{id: "a", name: "主检测服务", endpoint: "https://" + addr}, {id: "b", name: "备用检测服务", endpoint: "https://" + addr}}
	var checks atomic.Int32
	reachable := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checks.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer reachable.Close()
	ip, err := probeExitIPServices(context.Background(), &http.Client{Timeout: 2 * time.Second}, services, time.Minute, reachable.URL)
	if ip != "" || !errors.Is(err, ErrInterfaceDialRefused) || errors.Is(err, ErrTLSHandshakeFailed) || errors.Is(err, ErrProxyConnectFailed) {
		t.Fatalf("expected ErrInterfaceDialRefused only, got ip=%q err=%v", ip, err)
	}
	message := err.Error()
	for _, want := range []string{"本机网卡连接代理节点失败", "Winsock 错误 10049", "0.0.0.0", "加密 DNS 端点", "不会有帮助", "重启 Cage 核心", "外网保持关闭", "备用检测服务"} {
		if !strings.Contains(message, want) {
			t.Fatalf("missing %q: %s", want, message)
		}
	}
	for _, unwanted := range []string{"TLS 握手失败", "可尝试在", "代理节点无法连通"} {
		if strings.Contains(message, unwanted) {
			t.Fatalf("unexpected %q: %s", unwanted, message)
		}
	}
	if checks.Load() != 0 {
		t.Fatalf("a refused dial must not run the connectivity check, got %d", checks.Load())
	}
	if reason := diagnosticProbeReason(err); reason != "interface_dial" {
		t.Fatalf("diagnostic reason = %q", reason)
	}
}

func TestExitProbeIgnoresInterfaceRefusalOutsideTheProbe(t *testing.T) {
	store := useDiagnosticStore(t)
	_ = store.Record("warn", "proxy", coreInterfaceRefusal)
	time.Sleep(20 * time.Millisecond)
	addr := closingTLSListener(t, func() {
		_ = store.Record("warn", "exit-probe", "error="+coreInterfaceRefusal)
	})
	services := []exitProbeService{{id: "a", name: "主检测服务", endpoint: "https://" + addr}}
	ip, err := probeExitIPServices(context.Background(), &http.Client{Timeout: 2 * time.Second}, services, time.Minute, "")
	if ip != "" || errors.Is(err, ErrInterfaceDialRefused) || !errors.Is(err, ErrTLSHandshakeFailed) {
		t.Fatalf("an earlier or non-core refusal must not change the classification: ip=%q err=%v", ip, err)
	}
}

func TestCheckDNSEndpointsNamesCoreInterfaceDialRefusal(t *testing.T) {
	for _, tc := range []struct {
		name   string
		during bool
		want   bool
	}{
		{"refused during the check", true, true},
		{"refused before the check", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := useDiagnosticStore(t)
			if !tc.during {
				_ = store.Record("warn", "proxy", coreInterfaceRefusal)
				time.Sleep(20 * time.Millisecond)
			}
			addr := closingTLSListener(t, func() {
				if tc.during {
					_ = store.Record("warn", "proxy", coreInterfaceRefusal)
				}
			})
			p, _ := testProxy(t)
			cfg := DefaultConfig()
			cfg.ProxyURL = p.URL
			cfg.DNSURL = "https://" + addr + "/dns-query"
			cfg.DNS = NewDNSOptions([]string{"https://" + addr + "/backup/dns-query"}, nil, false)
			e, err := NewEgress(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer e.client.CloseIdleConnections()
			checks := e.CheckDNSEndpoints(t.Context(), DNSCheckHost)
			if len(checks) != 2 {
				t.Fatalf("expected two endpoints, got %+v", checks)
			}
			for i, check := range checks {
				if check.Result != "connection" || check.Interface != tc.want {
					t.Fatalf("endpoint[%d]: result=%q interface=%v, want connection/%v", i, check.Result, check.Interface, tc.want)
				}
			}
		})
	}
}
