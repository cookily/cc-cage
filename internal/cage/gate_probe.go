package cage

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/Lee-xeo/Claude-Cage/internal/usererror"
	"github.com/miekg/dns"
)

//go:embed browser-check.html
var browserCheckPage []byte

// ProbeExitIP sends a fixed request through the configured proxy. It does not
// include user headers, credentials, a report or arbitrary guest data.
func ProbeExitIP(ctx context.Context, cfg Config) (string, error) {
	e, err := NewEgress(cfg)
	if err != nil {
		return "", err
	}
	ip, err := probeExitIP(context.WithValue(ctx, selectedRouteProbe{}, true), e, exitProbeReachabilityURL)
	if err != nil && e.splitClientHello {
		err = splitAlreadyOn(err)
	}
	return ip, err
}

// selectedRouteProbe marks a probe through the applied route, whose hops are
// the ones the core log consumer maps REALITY failures to.
type selectedRouteProbe struct{}

// exitProbeService is a fixed public IPv4 echo endpoint. Each one is reached
// only through the selected proxy, so any of them measures the same egress.
type exitProbeService struct {
	id, name, endpoint string
	// trace marks Cloudflare's key=value trace format, which carries the
	// client address on a single "ip=" line.
	trace bool
}

// The proxy resolves the names remotely. IPv4-only endpoints measure the same
// address family as the guest policy even when the proxy is dual-stack; the
// trace endpoint is an IPv4 literal, so its "ip=" line is the IPv4 exit.
// Services span distinct networks and operators (Cloudflare, AWS, Akamai,
// IPv4 literal, ipify, GeoJS) so blocking or throttling one provider does not
// prevent exit sampling.
var exitProbeServices = []exitProbeService{
	{id: "icanhazip", name: "主检测服务", endpoint: "https://ipv4.icanhazip.com/"},
	{id: "amazonaws", name: "AWS 备用服务", endpoint: "https://checkip.amazonaws.com/"},
	{id: "akamai", name: "Akamai 备用服务", endpoint: "https://whatismyip.akamai.com/"},
	{id: "cftrace", name: "IP 直连检测服务", endpoint: "https://1.1.1.1/cdn-cgi/trace", trace: true},
	{id: "ipify", name: "ipify 备用服务", endpoint: "https://api.ipify.org/"},
	{id: "geojs", name: "GeoJS 备用服务", endpoint: "https://ipv4.geojs.io/v1/ip"},
}

// exitProbeReachabilityURL is the fixed target of the node latency test. It is
// requested only after every exit service timed out, to tell a node that
// cannot reach the internet from one whose exit blocks the echo services; its
// response never supplies an exit IP.
const exitProbeReachabilityURL = "https://www.gstatic.com/generate_204"

// The exit check accepts only a public IPv4 address. A node whose exit
// cannot reach IPv4 destinations ends each request the same way as a
// handshake problem, with an EOF, so the advice for an EOF names that
// requirement beside the handshake and node causes instead of picking one.
// probeIPv4Next: the exit check reads a public IPv4 address. An exit that
// reaches only IPv6 ends its TLS handshakes the same way (#1146).
const probeIPv4Next = "换一个节点，或向服务商确认节点有 IPv4 出口"

const (
	// exitProbeRequestTimeout bounds each individual echo service attempt.
	// 7s accommodates higher-RTT residential proxy chains while keeping
	// worst-case all-timeout (5*1s stagger + 7s = 12s) comfortably under
	// diagnosticProbeTimeout (14s).
	exitProbeRequestTimeout = 7 * time.Second
	// A slow service does not hold back the next one. Each service starts when
	// every earlier one has failed or after this delay, whichever comes first.
	// Worst-case all-timeout duration across exitProbeServices stays under
	// diagnosticProbeTimeout so guest/browser probes receive a 503 instead of
	// timing out without a status.
	exitProbeStagger = time.Second
	// diagnosticProbeTimeout bounds one synthetic guest/browser diagnostic probe.
	diagnosticProbeTimeout = 14 * time.Second
)

// An empty reachability URL skips the follow-up request after a timeout.
func probeExitIP(ctx context.Context, e *Egress, reachability string) (string, error) {
	transport := &http.Transport{Proxy: nil, DialContext: e.DialContext, DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: exitProbeRequestTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("probe redirect refused") }}
	return probeExitIPServices(ctx, client, exitProbeServices, exitProbeStagger, reachability)
}

var (
	// ErrProxyConnectFailed reports that every exit probe failed while connecting
	// through the configured proxy (before TLS or HTTP response).
	ErrProxyConnectFailed = errors.New("proxy connect failed")
	// ErrTLSHandshakeFailed reports that every exit probe failed during TLS
	// handshake after connecting through the configured proxy (for example EOF
	// or timeout caused by large ClientHello packets on some proxy chains).
	ErrTLSHandshakeFailed = errors.New("tls handshake failed")
	// ErrExitProbeTimeout reports that every exit probe timed out waiting for a
	// live exit IP measurement.
	ErrExitProbeTimeout = errors.New("exit probe timed out")
	// ErrExitProbeBlocked reports that every exit probe timed out while the
	// same proxy reached the fixed reachability target, so the exit most
	// likely blocks the echo services rather than the node being down.
	ErrExitProbeBlocked = errors.New("exit probe services blocked by the proxy exit")
	// ErrRealityAuthFailed reports that the managed proxy core logged a failed
	// REALITY handshake with a proxy server while the exit probe ran.
	ErrRealityAuthFailed = errors.New("proxy REALITY authentication failed")
	// The remaining steps at which the managed proxy core logged that it
	// could not reach a node while the exit probe ran (upstream #1189);
	// reaching the node's port is ErrProxyConnectFailed.
	ErrProxyBindFailed      = errors.New("proxy could not leave through its network interface")
	ErrProxyResolveFailed   = errors.New("proxy node address not resolved")
	ErrProxyHandshakeFailed = errors.New("proxy node did not accept the handshake")
	// ErrInterfaceDialRefused reports that Windows refused the managed proxy
	// core's own connection to a proxy server (WSAEADDRNOTAVAIL) while the
	// exit probe ran, so no request left the host.
	ErrInterfaceDialRefused = errors.New("proxy core dial refused by the host interface")
)

type exitProbeStageTiming struct {
	stage      string
	dialMS     int64
	tlsMS      int64
	ttfbMS     int64
	proxyError bool
	tlsError   bool
	// answered: the target's TLS finished or its first byte came, so the
	// request got past the proxy.
	answered bool
}

type exitProbeResult struct {
	index    int
	ip       string
	err      error
	duration time.Duration
	timing   exitProbeStageTiming
}

// probeExitIPServices returns the first valid public IPv4 reported by any
// service. Every request uses the same proxied client; no result is accepted
// unless it passes the same validation, so a fallback never widens the check.
func probeExitIPServices(ctx context.Context, client *http.Client, services []exitProbeService, stagger time.Duration, reachability string) (string, error) {
	probeStarted := time.Now()
	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan exitProbeResult, len(services))
	start := func(index int) {
		go func() {
			started := time.Now()
			ip, timing, err := queryExitIPServiceTimed(requestCtx, client, services[index])
			results <- exitProbeResult{index: index, ip: ip, err: err, duration: time.Since(started), timing: timing}
		}()
	}
	failures := make([]probeFailure, len(services))
	allTimedOut := true
	allProxyConnectFailed := true
	allTLSHandshakeFailed := true
	allSchemeMismatch := true
	allHandshakeInterruptions := true
	// targetAnswered: some request got past the proxy to the target (its TLS
	// finished or a response came). A dial failure in the core's shared log
	// then explains none of this probe's own answers (cage-4d, batch 2).
	targetAnswered := false
	started, pending := 1, 1
	start(0)
	timer := time.NewTimer(stagger)
	defer timer.Stop()
	for pending > 0 {
		var result exitProbeResult
		select {
		case result = <-results:
		case <-timer.C:
			if started < len(services) && ctx.Err() == nil {
				start(started)
				started, pending = started+1, pending+1
				timer.Reset(stagger)
			}
			continue
		case <-ctx.Done():
			// Wait for started requests so diagnostics stay complete; their
			// shared context is already canceled.
			cancel()
			result = <-results
		}
		pending--
		if result.err == nil {
			return result.ip, nil
		}
		service := services[result.index]
		// Fixed service IDs survive URL redaction in exported diagnostics.
		diagnostics.Log("warn", "exit-probe", fmt.Sprintf("service=%s stage=%s dial_ms=%d tls_ms=%d ttfb_ms=%d duration_ms=%d error=%v cause=%v", service.id, result.timing.stage, result.timing.dialMS, result.timing.tlsMS, result.timing.ttfbMS, result.duration.Milliseconds(), result.err, errors.Unwrap(result.err)))
		failures[result.index] = probeFailure{service: service.name, reason: shortProbeReason(probeReason(result.err))}
		var networkError net.Error
		if !errors.Is(result.err, context.DeadlineExceeded) && !(errors.As(result.err, &networkError) && networkError.Timeout()) {
			allTimedOut = false
		}
		if !result.timing.proxyError {
			allProxyConnectFailed = false
		}
		if !result.timing.tlsError || !connectionInterrupted(result.err) {
			allHandshakeInterruptions = false
		}
		if result.timing.answered {
			targetAnswered = true
		}
		if !result.timing.tlsError {
			allTLSHandshakeFailed = false
		}
		if !errors.Is(result.err, http.ErrSchemeMismatch) {
			allSchemeMismatch = false
		}
		if pending == 0 && started < len(services) && ctx.Err() == nil {
			start(started)
			started, pending = started+1, pending+1
			timer.Reset(stagger)
		}
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return "", usererror.Wrap("通过所选代理查询出口 IP", ctx.Err(), "")
	}
	selected, _ := ctx.Value(selectedRouteProbe{}).(bool)
	// Through the applied route only a failure at one of its hops counts: the
	// core dials other nodes meanwhile (speed tests, other accounts' exits,
	// an auto 前置's health checks), and their failures are not this probe's.
	failure, dialLogged := coreDialFailure(probeStarted, selected)
	if failure.Stage != "" && !targetAnswered {
		// The core never reached the node, so the tunnel carried nothing to a
		// target site: any timeout or EOF seen by the services is a
		// consequence, and what they suggest would not help (#1189).
		if !selected {
			failure.Hop = ""
		}
		return "", probeDialFailure(failure)
	}
	if allSchemeMismatch {
		// A plain HTTP answer proves the node is reachable, so the
		// connectivity check and the ClientHello hints would not help. Trojan
		// and similar servers hand unauthenticated or unparsable streams to a
		// fallback web server, which produces exactly this answer.
		return "", probeSchemeMismatch(failures, errors.Join(ErrTLSHandshakeFailed, http.ErrSchemeMismatch))
	}
	if allHandshakeInterruptions && coreInterfaceDialRefused(probeStarted) {
		// The core log is shared with concurrent requests. Its refusal can
		// explain an interrupted handshake, but never a response, timeout,
		// certificate failure or another specific error from this probe.
		return "", probeInterfaceRefused(ErrInterfaceDialRefused)
	}
	if allTLSHandshakeFailed && !allTimedOut {
		// The bundled core grants a SOCKS5 CONNECT before it dials the node,
		// so a refused, unauthenticated or unroutable node also ends here as
		// an EOF in the handshake. Only a proxy that reaches the plain
		// connectivity address has a handshake problem.
		if reachability != "" && ctx.Err() == nil {
			if reached, _ := proxyReaches(ctx, client, reachability); !reached {
				if diagnostics.Default() != nil && !dialLogged {
					// The core logs every node it cannot reach, and it logged
					// none during this probe: the node most likely took the
					// connection and closed it without carrying anything.
					return "", probeNotForwarded(ErrProxyConnectFailed)
				}
				// An exit without IPv4 also ends here (#1146).
				f := probeUnreachable(failures, ErrProxyConnectFailed)
				f.Next = probeIPv4Next
				return "", f
			}
		}
		return "", probeTLS(failures, false, ErrTLSHandshakeFailed)
	}
	if allTimedOut {
		cause := errors.Join(ErrExitProbeTimeout, context.DeadlineExceeded)
		failure := probeTimedOut(failures, cause)
		if allTLSHandshakeFailed {
			cause = errors.Join(ErrTLSHandshakeFailed, cause)
			failure = probeTLS(failures, true, cause)
		}
		if reachability != "" && ctx.Err() == nil {
			// Through the bundled core a SOCKS5 CONNECT is granted before the
			// node is dialed, so an unreachable node and an exit that blocks
			// the echo services both end as response timeouts.
			switch reached, timedOut := proxyReaches(ctx, client, reachability); {
			case reached:
				failure = probeBlocked(failures, errors.Join(ErrExitProbeBlocked, cause))
			case timedOut:
				failure = probeUnreachable(failures, cause)
			}
		}
		return "", failure
	}
	if allProxyConnectFailed {
		return "", probeCoreUnreachable(failures, ErrProxyConnectFailed)
	}
	return "", probeMixed(failures, nil)
}

// coreDialFailure returns why the managed proxy core could not reach a node
// since the probe started: the failure it logged most often, the earliest one
// among equals, and its hop when every record of it names the same one. With
// onRoute only failures at a hop of the applied route count. logged reports
// whether the core logged any failed dial at all.
func coreDialFailure(since time.Time, onRoute bool) (failure managedproxy.DialFailure, logged bool) {
	store := diagnostics.Default()
	if store == nil {
		return failure, false
	}
	events, err := store.EventsSince(since, "proxy")
	if err != nil {
		return failure, false
	}
	type kind struct{ stage, cause string }
	counts, hops := map[kind]int{}, map[kind]map[string]bool{}
	var most kind
	for _, event := range events {
		record, ok := managedproxy.ParseDialFailure(event.Message)
		if !ok {
			continue
		}
		logged = true
		if onRoute && record.Hop == "" {
			continue
		}
		k := kind{record.Stage, record.Cause}
		if hops[k] == nil {
			hops[k] = map[string]bool{}
		}
		counts[k]++
		hops[k][record.Hop] = true
		if counts[k] > counts[most] {
			most = k
		}
	}
	if counts[most] == 0 {
		return failure, logged
	}
	failure = managedproxy.DialFailure{Stage: most.stage, Cause: most.cause}
	if len(hops[most]) == 1 {
		for hop := range hops[most] {
			failure.Hop = hop
		}
	}
	return failure, logged
}

func connectionInterrupted(err error) bool {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNABORTED) {
		return true
	}
	// Windows reports a reset or aborted stream as WSAECONNRESET (10054) or
	// WSAECONNABORTED (10053), which syscall.ECONNRESET does not match there.
	var errno syscall.Errno
	return runtime.GOOS == "windows" && errors.As(err, &errno) && (errno == 10054 || errno == 10053)
}

// coreInterfaceDialRefused reports whether the managed proxy core logged a
// Windows WSAEADDRNOTAVAIL refusal for its own connection since the given time.
func coreInterfaceDialRefused(since time.Time) bool {
	store := diagnostics.Default()
	if store == nil {
		return false
	}
	events, err := store.EventsSince(since, "proxy")
	if err != nil {
		return false
	}
	for _, event := range events {
		if managedproxy.InterfaceDialRefused(event.Message) {
			return true
		}
	}
	return false
}

// proxyReaches reports whether one GET to endpoint returned HTTP 204 through
// the client, and otherwise whether the request timed out.
func proxyReaches(ctx context.Context, client *http.Client, endpoint string) (reached, timedOut bool) {
	started := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return false, false
	}
	resp, err := client.Do(req)
	if ctx.Err() != nil {
		// The caller's deadline says nothing about the node.
		if err == nil {
			_ = resp.Body.Close()
		}
		return false, false
	}
	if err != nil {
		var netErr net.Error
		timedOut = errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout()
		diagnostics.Log("warn", "exit-probe", fmt.Sprintf("service=reachability duration_ms=%d timeout=%t error=%v", time.Since(started).Milliseconds(), timedOut, usererror.Reason(err)))
		return false, timedOut
	}
	_ = resp.Body.Close()
	diagnostics.Log("info", "exit-probe", fmt.Sprintf("service=reachability duration_ms=%d status=%d", time.Since(started).Milliseconds(), resp.StatusCode))
	return resp.StatusCode == http.StatusNoContent, false
}

func queryExitIP(ctx context.Context, client *http.Client, endpoint string) (string, error) {
	ip, _, err := queryExitIPServiceTimed(ctx, client, exitProbeService{endpoint: endpoint})
	return ip, err
}

func queryExitIPService(ctx context.Context, client *http.Client, service exitProbeService) (string, error) {
	ip, _, err := queryExitIPServiceTimed(ctx, client, service)
	return ip, err
}

func queryExitIPServiceTimed(ctx context.Context, client *http.Client, service exitProbeService) (string, exitProbeStageTiming, error) {
	// The transport may still be dialing in the background after Do returns
	// (a canceled or timed-out request leaves its dial running), and the trace
	// callbacks then run on that goroutine. Every field the callbacks touch is
	// guarded, and the result is read as a snapshot under the same lock.
	var (
		mu                                                               sync.Mutex
		timing                                                           exitProbeStageTiming
		connectStart, tlsStart, wroteRequest                             time.Time
		connected, tlsStarted, tlsDone, gotFirstByte, connectFailedEarly bool
	)
	timing.stage = "proxy_connect"
	snapshot := func() exitProbeStageTiming {
		mu.Lock()
		defer mu.Unlock()
		return timing
	}
	trace := &httptrace.ClientTrace{
		ConnectStart: func(_, _ string) {
			mu.Lock()
			defer mu.Unlock()
			connectStart = time.Now()
		},
		ConnectDone: func(_, _ string, err error) {
			mu.Lock()
			defer mu.Unlock()
			if !connectStart.IsZero() {
				timing.dialMS = time.Since(connectStart).Milliseconds()
			}
			if err != nil {
				connectFailedEarly = true
				return
			}
			connected = true
			timing.stage = "response"
		},
		TLSHandshakeStart: func() {
			mu.Lock()
			defer mu.Unlock()
			tlsStart = time.Now()
			tlsStarted = true
			timing.stage = "tls"
		},
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			mu.Lock()
			defer mu.Unlock()
			if !tlsStart.IsZero() {
				timing.tlsMS = time.Since(tlsStart).Milliseconds()
			}
			if err == nil {
				tlsDone = true
				timing.answered = true
				timing.stage = "response"
			}
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			mu.Lock()
			defer mu.Unlock()
			wroteRequest = time.Now()
			if info.Err == nil && (!tlsStarted || tlsDone) {
				timing.stage = "response"
			}
		},
		GotFirstResponseByte: func() {
			mu.Lock()
			defer mu.Unlock()
			gotFirstByte = true
			timing.answered = true
			if !wroteRequest.IsZero() {
				timing.ttfbMS = time.Since(wroteRequest).Milliseconds()
			} else if !connectStart.IsZero() {
				timing.ttfbMS = time.Since(connectStart).Milliseconds()
			}
			timing.stage = "response"
		},
	}
	req, _ := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), "GET", service.endpoint, nil)
	resp, err := client.Do(req)
	if err != nil {
		var requestError *url.Error
		if errors.As(err, &requestError) {
			err = requestError.Err
		}
		var netErr net.Error
		timedOut := errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout())
		mu.Lock()
		result := timing
		if !connected || connectFailedEarly {
			result.stage = "proxy_connect"
			if !timedOut {
				result.proxyError = true
			}
		} else if tlsStarted && !tlsDone && !gotFirstByte {
			result.stage = "tls"
			result.tlsError = true
		} else {
			result.stage = "response"
		}
		mu.Unlock()
		return "", result, usererror.Display("通过所选代理查询出口 IP", err, "请检查网络与代理，再重新检测。")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", snapshot(), fmt.Errorf("查询出口 IP 失败：检测服务返回 HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	if err != nil {
		return "", snapshot(), usererror.Wrap("读取出口检测响应", err, "请稍后重新检测。")
	}
	if len(body) > 4096 {
		return "", snapshot(), errors.New("查询出口 IP 失败：检测服务没有返回有效的 IP 记录")
	}
	text := strings.TrimSpace(string(body))
	if service.trace {
		text = traceIP(string(body))
	}
	ip, err := netip.ParseAddr(text)
	if err != nil || !ip.Is4() || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return "", snapshot(), errors.New("出口检测结果不是有效公网 IPv4 地址")
	}
	return ip.String(), snapshot(), nil
}

// traceIP returns the value of the single "ip=" line, or "" when the line is
// missing or repeated. Other trace fields are ignored and never reported.
func traceIP(body string) string {
	var ip string
	found := 0
	for _, line := range strings.Split(body, "\n") {
		if value, ok := strings.CutPrefix(strings.TrimRight(line, "\r"), "ip="); ok {
			ip, found = strings.TrimSpace(value), found+1
		}
	}
	if found != 1 {
		return ""
	}
	return ip
}

func probeDNS(ctx context.Context, e *Egress) error {
	q := new(dns.Msg)
	q.SetQuestion("example.com.", dns.TypeA)
	r, err := e.ExchangeDNS(ctx, q)
	if err != nil {
		return err
	}
	if r.Rcode != dns.RcodeSuccess {
		return errors.New("DNS probe did not resolve its fixed target")
	}
	for _, answer := range r.Answer {
		if a, ok := answer.(*dns.A); ok && a.A.IsGlobalUnicast() && !a.A.IsPrivate() {
			return nil
		}
	}
	return errors.New("DNS probe returned no usable answer")
}

func (g *EgressGate) dialDiagnostic(ctx context.Context) (net.Conn, error) {
	_, done, epoch, err := g.operation(ctx, true)
	if err != nil {
		return nil, err
	}
	defer done()
	client, server := net.Pipe()
	tracked, err := g.track(client, epoch)
	if err != nil {
		server.Close()
		return nil, err
	}
	g.mu.Lock()
	if !g.validLocked(epoch) {
		g.mu.Unlock()
		_ = tracked.Close()
		_ = server.Close()
		return nil, ErrGateClosed
	}
	parent, fault := g.epochContext, g.state.Fault
	g.mu.Unlock()
	go g.serveDiagnostic(parent, server, fault)
	return tracked, nil
}

// This synthetic HTTP service terminates guest input locally. It constructs
// fixed upstream probes instead of forwarding a CONNECT target, URL, query,
// body or headers. It is not a proxy to allowlisted shared CDN addresses.
func (g *EgressGate) serveDiagnostic(parent context.Context, conn net.Conn, fault bool) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(diagnosticProbeTimeout + time.Second))
	ctx, cancel := context.WithTimeout(parent, diagnosticProbeTimeout)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	req, err := http.ReadRequest(bufio.NewReader(io.LimitReader(conn, 8192)))
	if err != nil {
		return
	}
	defer req.Body.Close()
	host := strings.TrimSuffix(strings.ToLower(req.Host), ":80")
	if req.Method != "GET" || host != DiagnosticHost || req.URL.IsAbs() || req.URL.RawQuery != "" || req.ContentLength > 0 || len(req.TransferEncoding) != 0 ||
		(req.URL.Path != "/" && req.URL.Path != "/egress" && req.URL.Path != "/dns" && req.URL.Path != "/browser-check") {
		writeDiagnostic(conn, 400, map[string]string{"error": "fixed_probe_only"})
		return
	}
	if req.URL.Path == "/browser-check" {
		writeDiagnosticResponse(conn, 200, "text/html; charset=utf-8", browserCheckPage)
		return
	}
	if req.URL.Path == "/" {
		writeDiagnostic(conn, 200, map[string]string{"service": "cage-diagnostic"})
		return
	}
	g.mu.Lock()
	if g.probeRequests >= 32 {
		g.mu.Unlock()
		writeDiagnostic(conn, 429, map[string]string{"error": "probe_limit"})
		return
	}
	g.probeRequests++
	g.mu.Unlock()
	e := g.diagnostic
	if fault {
		e = g.failedDiagnostic
	}
	if req.URL.Path == "/dns" {
		err = probeDNS(ctx, e)
		g.mu.Lock()
		g.state.Counters.ProbeDNS++
		if fault && err != nil {
			g.state.Counters.FaultDNS++
		}
		g.mu.Unlock()
		if err != nil {
			writeDiagnostic(conn, 503, map[string]string{"error": "dns_unavailable"})
			return
		}
		writeDiagnostic(conn, 200, map[string]bool{"ok": true})
		return
	}
	// The guest diagnostic reports only availability, so it skips the
	// follow-up reachability request that classifies a timeout.
	ip, err := probeExitIP(ctx, e, "")
	g.mu.Lock()
	g.state.Counters.ProbeTCP++
	if fault && err != nil {
		g.state.Counters.FaultTCP++
	}
	g.mu.Unlock()
	if err != nil {
		writeDiagnostic(conn, 503, map[string]string{
			"error":  "proxy_unavailable",
			"reason": diagnosticProbeReason(err),
		})
		return
	}
	writeDiagnostic(conn, 200, map[string]string{"ip": ip})
}

// diagnosticProbeReason maps an exit-probe error to a fixed, bounded reason
// token for the internal diagnostic channel. It never includes raw errors, URLs,
// addresses, or credentials.
func diagnosticProbeReason(err error) string {
	switch {
	case errors.Is(err, ErrRealityAuthFailed):
		return "reality_auth"
	case errors.Is(err, ErrProxyBindFailed):
		return "proxy_bind"
	case errors.Is(err, ErrProxyResolveFailed):
		return "proxy_resolve"
	case errors.Is(err, ErrProxyHandshakeFailed):
		return "proxy_handshake"
	case errors.Is(err, ErrInterfaceDialRefused):
		return "interface_dial"
	case errors.Is(err, ErrTLSHandshakeFailed) && errors.Is(err, ErrExitProbeTimeout):
		return "tls_timeout"
	case errors.Is(err, ErrTLSHandshakeFailed):
		return "tls_handshake"
	case errors.Is(err, ErrExitProbeTimeout), errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, ErrProxyConnectFailed):
		return "proxy_connect"
	default:
		return "probe_failed"
	}
}

func writeDiagnostic(conn net.Conn, status int, value any) {
	body, _ := json.Marshal(value)
	writeDiagnosticResponse(conn, status, "application/json", body)
}

func writeDiagnosticResponse(conn net.Conn, status int, contentType string, body []byte) {
	resp := http.Response{StatusCode: status, Status: fmt.Sprintf("%d %s", status, http.StatusText(status)), ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{"Content-Type": {contentType}, "X-Content-Type-Options": {"nosniff"}, "Referrer-Policy": {"no-referrer"}, "Cache-Control": {"no-store"}, "Access-Control-Allow-Origin": {"*"}, "Connection": {"close"}},
		Body:   io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Close: true}
	_ = resp.Write(conn)
}

type probeFailure struct{ service, reason string }

// probeReason is a failure's cause without the action and next step every
// service's message repeats.
func probeReason(err error) string {
	if reason := usererror.Reason(err); reason != "" {
		return reason
	}
	return strings.TrimRight(err.Error(), "。；;")
}

// summarizeProbeFailures names each distinct cause once. Six services that
// all broke off the same way made one paragraph of six identical sentences
// (customer report, 0.2.2); the log keeps each service's own line.
func summarizeProbeFailures(failures []probeFailure) string {
	var order []string
	services := map[string][]string{}
	for _, failure := range failures {
		if failure.service == "" {
			continue
		}
		if _, seen := services[failure.reason]; !seen {
			order = append(order, failure.reason)
		}
		services[failure.reason] = append(services[failure.reason], failure.service)
	}
	if len(order) == 1 && len(services[order[0]]) > 1 {
		return fmt.Sprintf("%d 个出口检测服务均失败（%s）", len(services[order[0]]), order[0])
	}
	parts := make([]string, 0, len(order))
	for _, reason := range order {
		parts = append(parts, strings.Join(services[reason], "、")+"："+reason)
	}
	return strings.Join(parts, "；")
}
