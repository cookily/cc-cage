package managedproxy

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/miekg/dns"
	"go.yaml.in/yaml/v3"
)

func writeDNSAnswer(t *testing.T, w http.ResponseWriter, r *http.Request, mutate func(*dns.Msg)) {
	t.Helper()
	if r.Method != "POST" || r.Header.Get("Content-Type") != "application/dns-message" || r.Header.Get("Accept") != "application/dns-message" {
		t.Error("bootstrap changed its encrypted DNS request contract")
	}
	wire, _ := io.ReadAll(r.Body)
	var q dns.Msg
	if err := q.Unpack(wire); err != nil || len(q.Question) != 1 || q.Question[0].Qtype != dns.TypeA {
		t.Error("invalid bootstrap question", err)
		w.WriteHeader(400)
		return
	}
	answer := new(dns.Msg)
	answer.SetReply(&q)
	answer.Answer = []dns.RR{&dns.A{Hdr: dns.RR_Header{Name: q.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60}, A: net.ParseIP("8.8.8.8").To4()}}
	if mutate != nil {
		mutate(answer)
	}
	wire, err := answer.Pack()
	if err != nil {
		t.Error(err)
	}
	w.Header().Set("Content-Type", "application/dns-message")
	_, _ = w.Write(wire)
}

// Host downloads never ask 1.1.1.1, directly or through the system proxy:
// both use the transport's resolvers.
func TestHostDownloadsResolveWithMainlandDNS(t *testing.T) {
	transport, ok := BootstrapClient().Transport.(subscriptionHostTransport)
	if !ok || !reflect.DeepEqual(transport.resolvers, MainlandDNSURLs()) || slices.Contains(transport.resolvers, "https://1.1.1.1/dns-query") {
		t.Fatalf("%+v", transport.resolvers)
	}
	// The node resolver keeps its default.
	if want := append([]string{"https://1.1.1.1/dns-query"}, MainlandDNSURLs()...); !reflect.DeepEqual(BootstrapDNSURLs(), want) || !reflect.DeepEqual((Store{}).NodeResolvers(), want) {
		t.Fatal(BootstrapDNSURLs())
	}
}

func TestInfrastructureDNSDoesNotWaitForBlockedResolver(t *testing.T) {
	started, canceled := make(chan struct{}), make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/blocked" {
			_, _ = io.Copy(io.Discard, r.Body)
			close(started)
			select {
			case <-r.Context().Done():
				close(canceled)
			case <-release:
			}
			return
		}
		select {
		case <-started:
		case <-r.Context().Done():
			return
		}
		writeDNSAnswer(t, w, r, nil)
	}))
	defer server.Close()
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ip, err := resolveInfrastructureWith(ctx, "example.com", server.Client(), []string{server.URL + "/blocked", server.URL + "/working"})
	if err != nil || ip.String() != "8.8.8.8" {
		t.Fatal("reachable resolver could not bypass blocked one", ip, err)
	}
	select {
	case <-canceled:
	case <-ctx.Done():
		t.Fatal("unused DNS query was not canceled")
	}
}

func TestInfrastructureDNSRejectsInvalidAnswersAndTriesOtherResolver(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*dns.Msg)
	}{
		{"wrong ID", func(m *dns.Msg) { m.Id++ }},
		{"not a reply", func(m *dns.Msg) { m.Response = false }},
		{"NXDOMAIN", func(m *dns.Msg) { m.Rcode = dns.RcodeNameError }},
		{"truncated", func(m *dns.Msg) { m.Truncated = true }},
		{"wrong question", func(m *dns.Msg) { m.Question[0].Name = "other.example." }},
		{"private IP", func(m *dns.Msg) { m.Answer[0].(*dns.A).A = net.ParseIP("127.0.0.1").To4() }},
		{"no answer", func(m *dns.Msg) { m.Answer = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mutate := tc.mutate
				if r.URL.Path == "/working" {
					mutate = nil
				}
				writeDNSAnswer(t, w, r, mutate)
			}))
			defer server.Close()
			ctx := context.Background()
			if _, err := resolveInfrastructureWith(ctx, "example.com", server.Client(), []string{server.URL + "/invalid"}); err == nil {
				t.Fatal("invalid DNS response was accepted")
			}
			ip, err := resolveInfrastructureWith(ctx, "example.com", server.Client(), []string{server.URL + "/invalid", server.URL + "/working"})
			if err != nil || ip.String() != "8.8.8.8" {
				t.Fatal("valid DNS alternative failed", ip, err)
			}
		})
	}
}

func TestInfrastructureDNSAllUnavailableAndCancellation(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(503)
	}))
	defer server.Close()
	servers := []string{server.URL + "/one", server.URL + "/two"}
	if ip, err := resolveInfrastructureWith(context.Background(), "example.com", server.Client(), servers); err == nil || ip.IsValid() || !strings.Contains(err.Error(), "未使用系统 DNS 回退") {
		t.Fatal("all failed resolvers must fail closed", ip, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := resolveInfrastructureWith(ctx, "example.com", server.Client(), servers); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation was not preserved", err)
	}
}

func TestRuntimeUsesRedundantBootstrapWithoutChangingBusinessDNS(t *testing.T) {
	s, _ := Load(t.TempDir())
	if err := s.Import("test", "", []byte(testNodes), "source", 0, ""); err != nil {
		t.Fatal(err)
	}
	s.Selected = s.Sources[0].Nodes[0].ID
	wire, err := s.Runtime(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		DNS struct {
			Default []string `yaml:"default-nameserver"`
			Proxy   []string `yaml:"proxy-server-nameserver"`
			Names   []string `yaml:"nameserver"`
		} `yaml:"dns"`
		Rules []string `yaml:"rules"`
	}
	if err := yaml.Unmarshal(wire, &config); err != nil {
		t.Fatal(err)
	}
	want := BootstrapDNSURLs()
	if len(want) < 2 || !reflect.DeepEqual(config.DNS.Default, want) || !reflect.DeepEqual(config.DNS.Proxy, want) {
		t.Fatal("node bootstrap did not receive both DNS services", config.DNS)
	}
	if !reflect.DeepEqual(config.DNS.Names, []string{"https://1.1.1.1/dns-query#" + Group}) || (len(config.Rules) < 2 || config.Rules[0] != "IN-USER,cage,"+Group || config.Rules[len(config.Rules)-1] != "MATCH,REJECT") {
		t.Fatal("bootstrap fallback changed business routing", config)
	}
}

func TestInfrastructureDNSLiveIntegration(t *testing.T) {
	if os.Getenv("CAGE_TEST_BOOTSTRAP") != "1" {
		t.Skip("explicit host-network DNS test required")
	}
	tr := &http.Transport{Proxy: nil}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirect refused") }}
	ip, err := resolveInfrastructureWith(context.Background(), "example.com", client, BootstrapDNSURLs())
	if err != nil || !publicIP(ip) {
		t.Fatal("redundant encrypted DNS lookup failed", err)
	}
	// Inspect each service separately as a diagnostic. One may be unreachable
	// on this network; successful combined resolution is the required result.
	for _, endpoint := range BootstrapDNSURLs() {
		t.Run(endpoint, func(t *testing.T) {
			ip, err := resolveInfrastructureWith(context.Background(), "example.com", client, []string{endpoint})
			if err != nil || !publicIP(ip) {
				t.Log("DNS endpoint unavailable on this network", err)
				return
			}
			t.Log("DNS endpoint returned a usable public IPv4")
		})
	}
}

// hostFixture: a DoH resolver answering 8.8.8.8, the subscription server, and
// a host transport whose dials to 8.8.8.8:443 (the direct attempt) go where
// direct says: to the server, or nowhere.
func hostFixture(t *testing.T) (resolver, origin *httptest.Server, transport func(proxy *url.URL, direct func() error) (*http.Transport, *atomic.Int32)) {
	resolver = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { writeDNSAnswer(t, w, r, nil) }))
	t.Cleanup(resolver.Close)
	origin = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "example.com" || r.TLS.ServerName != "example.com" {
			t.Error("subscription authority or TLS name changed")
		}
		if hops, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/moved-")); hops > 0 {
			// An airport subscription moved to its CDN, hop by hop.
			http.Redirect(w, r, "/moved-"+strconv.Itoa(hops-1), http.StatusFound)
			return
		}
		io.WriteString(w, "proxies: []")
	}))
	t.Cleanup(origin.Close)
	transport = func(proxy *url.URL, direct func() error) (*http.Transport, *atomic.Int32) {
		var dials atomic.Int32
		host := origin.Client().Transport.(*http.Transport).Clone()
		host.ForceAttemptHTTP2 = true
		host.Proxy = http.ProxyURL(proxy)
		dialer := &net.Dialer{}
		host.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr == "8.8.8.8:443" {
				dials.Add(1)
				if err := direct(); err != nil {
					return nil, err
				}
				addr = origin.Listener.Addr().String()
			}
			return dialer.DialContext(ctx, network, addr)
		}
		return host, &dials
	}
	return
}

// connectProxy forwards CONNECT example.com:443 to origin and the resolver's
// address to the resolver; anything else is a test failure.
func connectProxy(t *testing.T, resolver, origin *httptest.Server, calls *atomic.Int32) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "CONNECT" {
			http.Error(w, "unexpected proxy method", 400)
			return
		}
		var upstream string
		switch r.Host {
		case resolver.Listener.Addr().String():
			upstream = r.Host
		case "example.com:443":
			upstream = origin.Listener.Addr().String()
		default:
			t.Errorf("proxy asked for %s, not the subscription's name", r.Host)
			http.Error(w, "bad target", 400)
			return
		}
		conn, err := net.Dial("tcp", upstream)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		downstream, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer downstream.Close()
		buf.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
		buf.Flush()
		go io.Copy(conn, buf)
		io.Copy(downstream, conn)
	})
}

// A host download goes directly to the checked public address, around the
// system proxy a proxy app such as Clash may have set (2026-11-29).
func TestHostSubscriptionGoesDirectAroundTheSystemProxy(t *testing.T) {
	resolver, origin, transport := hostFixture(t)
	var proxyCalls atomic.Int32
	proxy := httptest.NewServer(connectProxy(t, resolver, origin, &proxyCalls))
	defer proxy.Close()
	addr, _ := url.Parse(proxy.URL)
	host, dials := transport(addr, func() error { return nil })
	client := &http.Client{Transport: newSubscriptionHostTransport(host, []string{resolver.URL})}
	data, _, err := Fetch(t.Context(), client, "https://example.com/test-token")
	if err != nil || string(data) != "proxies: []" || dials.Load() != 1 || proxyCalls.Load() != 0 {
		t.Fatalf("data=%q err=%v direct=%d proxy=%d", data, err, dials.Load(), proxyCalls.Load())
	}
	if _, _, err = Fetch(t.Context(), client, "https://127.0.0.1/private"); err == nil || err.Error() != errPrivateSubscription.Error() || proxyCalls.Load() != 0 {
		t.Fatalf("private destination: %v, proxy=%d", err, proxyCalls.Load())
	}
}

// When the direct attempt fails — cut off, refused, or no answer — and a
// system proxy is set, the proxy is asked for the subscription by name, as a
// browser asks it. When it fails too, the error names the proxy and is not
// retried.
func TestHostSubscriptionFallsBackToTheSystemProxy(t *testing.T) {
	resolver, origin, transport := hostFixture(t)
	old := firstAttemptTimeout
	firstAttemptTimeout = 300 * time.Millisecond
	t.Cleanup(func() { firstAttemptTimeout = old })
	reset := &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("wsarecv", syscall.ECONNRESET)}
	hang := func() error { time.Sleep(2 * time.Second); return errors.New("late") }

	for _, encrypted := range []bool{false, true} {
		for _, tc := range []struct {
			name   string
			direct func() error
		}{
			{"cut off", func() error { return reset }},
			{"no answer", hang},
		} {
			var proxyCalls atomic.Int32
			proxy := httptest.NewUnstartedServer(connectProxy(t, resolver, origin, &proxyCalls))
			if encrypted {
				proxy.StartTLS()
			} else {
				proxy.Start()
			}
			addr, _ := url.Parse(proxy.URL)
			host, dials := transport(addr, tc.direct)
			client := &http.Client{Transport: newSubscriptionHostTransport(host, []string{resolver.URL}), Timeout: 10 * time.Second}
			data, _, err := Fetch(t.Context(), client, "https://example.com/test-token")
			if err != nil || string(data) != "proxies: []" || dials.Load() != 1 || proxyCalls.Load() == 0 {
				t.Errorf("encrypted=%v %s: data=%q err=%v direct=%d proxy=%d", encrypted, tc.name, data, err, dials.Load(), proxyCalls.Load())
			}
			proxy.Close()
		}
	}

	// Redirects after a direct attempt that got no answer go to the proxy
	// first: one wait, not one per hop (two hops of 12 seconds would leave
	// nothing of the client's 30).
	{
		var proxyCalls atomic.Int32
		proxy := httptest.NewServer(connectProxy(t, resolver, origin, &proxyCalls))
		addr, _ := url.Parse(proxy.URL)
		host, dials := transport(addr, hang)
		client := &http.Client{Transport: newSubscriptionHostTransport(host, []string{resolver.URL}), Timeout: 10 * time.Second, CheckRedirect: SubscriptionRedirect}
		data, _, err := Fetch(t.Context(), client, "https://example.com/moved-2")
		if err != nil || string(data) != "proxies: []" || dials.Load() != 1 {
			t.Errorf("redirects: data=%q err=%v direct=%d proxy=%d", data, err, dials.Load(), proxyCalls.Load())
		}
		proxy.Close()
	}

	// Both fail: the direct reason, the proxy named, no further retries.
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no route", http.StatusBadGateway)
	}))
	defer refusing.Close()
	addr, _ := url.Parse(refusing.URL)
	host, dials := transport(addr, func() error { return reset })
	client := &http.Client{Transport: newSubscriptionHostTransport(host, []string{resolver.URL}), Timeout: 10 * time.Second}
	_, _, err := Fetch(t.Context(), client, "https://example.com/test-token")
	var both *HostRouteError
	if !errors.As(err, &both) || both.Proxy != addr.Host || !errors.Is(err, syscall.ECONNRESET) || dials.Load() != 1 {
		t.Fatalf("err=%v direct=%d", err, dials.Load())
	}
	if err.Error() != "订阅下载失败，请检查下载路径和服务地址" || strings.Contains(errors.Unwrap(err).Error(), "test-token") {
		t.Fatalf("page message or cause changed: %v / %v", err, errors.Unwrap(err))
	}
}

func TestSubscriptionRedirectKeepsOriginalURLPrivate(t *testing.T) {
	destination := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Referer() != "" {
			t.Errorf("redirect sent the subscription URL as Referer: %q", r.Referer())
		}
		io.WriteString(w, "proxies: []")
	}))
	defer destination.Close()
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destination.URL+"/subscription", http.StatusFound)
	}))
	defer origin.Close()
	client := &http.Client{Transport: origin.Client().Transport, CheckRedirect: SubscriptionRedirect}
	data, _, err := Fetch(t.Context(), client, origin.URL+"/private-path?token=fixture")
	if err != nil || string(data) != "proxies: []" {
		t.Fatalf("subscription redirect failed: %q, %v", data, err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFetchRetriesOnlyTransientFailures(t *testing.T) {
	old := subscriptionRetryDelays
	subscriptionRetryDelays = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { subscriptionRetryDelays = old })
	statuses := func(codes ...int) (*httptest.Server, *atomic.Int32) {
		var calls atomic.Int32
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if n := int(calls.Add(1)); n <= len(codes) {
				w.WriteHeader(codes[n-1])
				return
			}
			io.WriteString(w, "proxies: []")
		}))
		t.Cleanup(server.Close)
		return server, &calls
	}
	for _, tc := range []struct {
		name  string
		codes []int
		calls int32
		err   string
	}{
		{"503 then success", []int{503, 503}, 3, ""},
		{"429 then success", []int{429}, 2, ""},
		{"404 is final", []int{404}, 1, "HTTP 404"},
		{"three 502", []int{502, 502, 502}, 3, "HTTP 502"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, calls := statuses(tc.codes...)
			data, _, err := Fetch(t.Context(), server.Client(), server.URL+"/sub")
			if calls.Load() != tc.calls || (tc.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.err)) || (err == nil && string(data) != "proxies: []") {
				t.Fatalf("calls=%d data=%q err=%v", calls.Load(), data, err)
			}
		})
	}

	transport := func(fail error) (*http.Client, *atomic.Int32) {
		var calls atomic.Int32
		return &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			calls.Add(1)
			return nil, fail
		})}, &calls
	}
	for _, tc := range []struct {
		name  string
		fail  error
		calls int32
		want  string
	}{
		{"connection reset", errors.New("connection reset by peer"), 3, "订阅下载失败，请检查下载路径和服务地址"},
		{"resolvers failed", errInfrastructureDNS, 3, errInfrastructureDNS.Error()},
		{"resolvers timed out", infrastructureDNSTimeout{}, 1, errInfrastructureDNS.Error()},
		{"private address", errPrivateSubscription, 1, errPrivateSubscription.Error()},
		{"timeout", context.DeadlineExceeded, 1, "订阅下载失败，请检查下载路径和服务地址"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, calls := transport(tc.fail)
			_, _, err := Fetch(t.Context(), client, "https://example.com/sub")
			if calls.Load() != tc.calls || err == nil || err.Error() != tc.want {
				t.Fatalf("calls=%d err=%v", calls.Load(), err)
			}
		})
	}

	refused := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example.com/plain", http.StatusFound)
	}))
	defer refused.Close()
	client := &http.Client{Transport: refused.Client().Transport, CheckRedirect: SubscriptionRedirect}
	if _, _, err := Fetch(t.Context(), client, refused.URL+"/sub"); err == nil || err.Error() != errSubscriptionRedirect.Error() {
		t.Fatalf("refused redirect: %v", err)
	}
}

// A failed download says the same on the page; the event log gets the
// transport error behind it, without the URL and its token.
func TestFetchKeepsTheCauseWithoutTheURL(t *testing.T) {
	old := subscriptionRetryDelays
	subscriptionRetryDelays = nil
	t.Cleanup(func() { subscriptionRetryDelays = old })
	cause := errors.New("connectex: fixture refused")
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, cause })}
	_, _, err := Fetch(t.Context(), client, "https://sub.example.test/private-path?token=secret-fixture")
	if err == nil || err.Error() != "订阅下载失败，请检查下载路径和服务地址" {
		t.Fatalf("page message changed: %v", err)
	}
	inner := errors.Unwrap(err)
	if inner == nil || !errors.Is(err, cause) || strings.Contains(inner.Error(), "secret-fixture") || strings.Contains(inner.Error(), "private-path") {
		t.Fatalf("cause = %v", inner)
	}
}
