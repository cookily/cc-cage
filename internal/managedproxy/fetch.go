package managedproxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/hostproxy"
	"github.com/miekg/dns"
)

// BootstrapClient downloads subscriptions over the host network, and serves
// nothing else. It resolves names with MainlandDNSURLs only, whatever the
// node DNS setting says: a download through a node uses the resolvers behind
// that node (2026-12-01).
func BootstrapClient() *http.Client {
	return &http.Client{Transport: newSubscriptionHostTransport(hostproxy.NewTransport(), MainlandDNSURLs()), Timeout: 30 * time.Second, CheckRedirect: SubscriptionRedirect}
}

// SubscriptionRedirect follows at most three HTTPS redirects without
// credentials. A subscription URL often carries its token in the path or
// query, so it is never sent on to the next server as the Referer.
func SubscriptionRedirect(r *http.Request, via []*http.Request) error {
	if len(via) >= 3 || r.URL.Scheme != "https" || r.URL.User != nil {
		return errSubscriptionRedirect
	}
	r.Header.Del("Referer")
	return nil
}

var (
	errSubscriptionRedirect = errors.New("订阅重定向被拒绝")
	errPrivateSubscription  = errors.New("订阅服务器必须使用公网地址")
	errInfrastructureName   = errors.New("代理基础设施域名无效")
	errInfrastructureDNS    = errors.New("代理基础设施 DNS 均不可用或未返回公网 IPv4；请检查主机网络后重试，未使用系统 DNS 回退")
	// ErrSubscriptionCageOnly is a Ferry panel's 404 {"error":"cage_only"}
	// for an account's shared subscription once the account is limited to
	// computers signed in to Cage (2026-11-30): each signed-in computer has
	// its own. Its words are those of any 404.
	ErrSubscriptionCageOnly = errors.New("订阅服务器返回 HTTP 404")
)

// infrastructureDNSTimeout is errInfrastructureDNS when no resolver answered
// in time. Fetch does not retry it: another attempt would wait just as long.
type infrastructureDNSTimeout struct{}

func (infrastructureDNSTimeout) Error() string        { return errInfrastructureDNS.Error() }
func (infrastructureDNSTimeout) Is(target error) bool { return target == errInfrastructureDNS }
func (infrastructureDNSTimeout) Timeout() bool        { return true }

type subscriptionHostTransport struct {
	host      *http.Transport
	resolvers []string
	// directDown keeps the direct attempt's failure for the client's later
	// requests (each redirect, a retry), which then ask the system proxy
	// first instead of waiting for the direct attempt again: two redirects
	// would otherwise spend the client's 30 seconds on direct attempts.
	directDown *routeMemo
}

func newSubscriptionHostTransport(host *http.Transport, resolvers []string) subscriptionHostTransport {
	return subscriptionHostTransport{host, resolvers, &routeMemo{}}
}

type routeMemo struct {
	mu  sync.Mutex
	err error
}

func (m *routeMemo) get() error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.err
}

func (m *routeMemo) set(err error) {
	if m != nil {
		m.mu.Lock()
		m.err = err
		m.mu.Unlock()
	}
}

// RoundTrip downloads over this computer's own network, directly: around a
// system (or environment) proxy, which a proxy app such as Clash may have set
// without the user knowing (2026-11-29: Clash's domain rules sent Cage's
// IP-addressed requests out directly and they were cut off).
//
// Only when the direct attempt fails and a system proxy is set is the proxy
// tried, asking it for the subscription's host by name the way a browser
// does; when both fail, the error names the proxy (HostRouteError). Once the
// direct attempt failed, the client's later requests (redirects, retries) ask
// the proxy first and go direct only when it fails too.
//
// The name is resolved and checked first either way, so a subscription
// whose name resolves to a private address is refused. Through the proxy the
// proxy resolves the name again and may get another address; reaching some
// other service that way gets nothing, since the subscription is HTTPS only
// and the certificate must be valid for the subscription's own name.
func (t subscriptionHostTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// Resolve routing for the original hostname (including on redirects).
	routing := req.Clone(req.Context())
	routing.URL.Path, routing.URL.RawPath, routing.URL.RawQuery = "", "", ""
	route, err := t.host.Proxy(routing)
	if err != nil || route == nil {
		// No system proxy to fall back to (or none that can be read).
		return t.direct(req)
	}
	if direct := t.directDown.get(); direct != nil {
		res, viaProxy := t.viaProxy(req, route)
		if viaProxy == nil || final(req.Context(), viaProxy) {
			return res, viaProxy
		}
		res, direct = t.direct(req)
		if direct == nil || final(req.Context(), direct) {
			return res, direct
		}
		return nil, &HostRouteError{Proxy: route.Host, ViaProxy: viaProxy, Direct: direct}
	}
	res, direct := t.bounded(req, t.direct)
	if direct == nil || final(req.Context(), direct) {
		return res, direct
	}
	t.directDown.set(direct)
	res, viaProxy := t.viaProxy(req, route)
	if viaProxy == nil || final(req.Context(), viaProxy) {
		return res, viaProxy
	}
	return nil, &HostRouteError{Proxy: route.Host, ViaProxy: viaProxy, Direct: direct}
}

// firstAttemptTimeout bounds the direct attempt up to the response headers
// when the system proxy is still to be tried, leaving it time within the
// client's 30 seconds.
var firstAttemptTimeout = 12 * time.Second

// final: an answer the other path would not change, or the caller gave up.
func final(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, errPrivateSubscription) || errors.Is(err, errInfrastructureName)
}

// bounded runs attempt with firstAttemptTimeout. Running out is reported as
// attemptTimedOut, so the caller can tell it from its own deadline.
func (t subscriptionHostTransport) bounded(req *http.Request, attempt func(*http.Request) (*http.Response, error)) (*http.Response, error) {
	ctx, cancel := context.WithCancel(req.Context())
	timer := time.AfterFunc(firstAttemptTimeout, cancel)
	res, err := attempt(req.WithContext(ctx))
	if !timer.Stop() && req.Context().Err() == nil {
		// Ran out (the headers may have come just then: their body is cut off).
		if res != nil {
			res.Body.Close()
		}
		cancel()
		return nil, attemptTimedOut{}
	}
	if err != nil {
		cancel()
		return nil, err
	}
	res.Body = cancelOnClose{res.Body, cancel}
	return res, nil
}

// viaProxy asks the proxy for the subscription's host by name, after checking
// that the name resolves to a public address. DoH goes through the proxy too.
func (t subscriptionHostTransport) viaProxy(req *http.Request, route *url.URL) (*http.Response, error) {
	tr := t.host.Clone()
	tr.Proxy = http.ProxyURL(route)
	tr.DisableKeepAlives = true
	if route.Scheme == "https" {
		// The outer TLS handshake authenticates the proxy, independently of
		// the inner TLS session established through its CONNECT tunnel.
		outer := &tls.Config{ServerName: route.Hostname(), NextProtos: []string{"http/1.1"}}
		if tr.TLSClientConfig != nil {
			outer = tr.TLSClientConfig.Clone()
			outer.ServerName, outer.NextProtos = route.Hostname(), []string{"http/1.1"}
		}
		tr.DialTLSContext = (&tls.Dialer{Config: outer, NetDialer: &net.Dialer{Timeout: 10 * time.Second}}).DialContext
	}
	if _, err := t.publicHost(req, tr); err != nil {
		return nil, err
	}
	return tr.RoundTrip(req)
}

// direct connects to the resolved, validated IP itself, while HTTP Host and
// TLS SNI/certificate checks still use the subscription's original name.
func (t subscriptionHostTransport) direct(req *http.Request) (*http.Response, error) {
	tr := t.host.Clone()
	tr.Proxy = nil
	tr.DisableKeepAlives = true
	ip, err := t.publicHost(req, tr)
	if err != nil {
		return nil, err
	}
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{}
	} else {
		tr.TLSClientConfig = tr.TLSClientConfig.Clone()
	}
	tr.TLSClientConfig.ServerName = req.URL.Hostname()
	pinned := req.Clone(req.Context())
	pinned.Host = req.URL.Host
	pinned.URL.Host = ip.String()
	if port := req.URL.Port(); port != "" {
		pinned.URL.Host = net.JoinHostPort(ip.String(), port)
	}
	return tr.RoundTrip(pinned)
}

// publicHost resolves the request's host with the infrastructure resolvers,
// over tr, and refuses an address that is not public.
func (t subscriptionHostTransport) publicHost(req *http.Request, tr *http.Transport) (netip.Addr, error) {
	host := req.URL.Hostname()
	ip, err := netip.ParseAddr(host)
	if err != nil {
		// DoH requests may still be finishing when the download starts, so
		// they use a copy of the transport.
		dnsClient := &http.Client{Transport: tr.Clone(), CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("DNS redirect refused") }}
		if ip, err = resolveInfrastructureWith(req.Context(), host, dnsClient, t.resolvers); err != nil {
			return netip.Addr{}, err
		}
	}
	if !publicIP(ip) {
		return netip.Addr{}, errPrivateSubscription
	}
	return ip, nil
}

type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c cancelOnClose) Close() error { err := c.ReadCloser.Close(); c.cancel(); return err }

type attemptTimedOut struct{}

func (attemptTimedOut) Error() string {
	return "no answer within " + firstAttemptTimeout.String()
}
func (attemptTimedOut) Timeout() bool { return true }

// HostRouteError: a host download failed both directly and through the
// system proxy. Proxy is the proxy's host:port.
type HostRouteError struct {
	Proxy            string
	ViaProxy, Direct error
}

func (e *HostRouteError) Error() string {
	// For the event log only; the page names the proxy itself.
	return "system proxy " + e.Proxy + ": " + e.ViaProxy.Error() + " | direct: " + e.Direct.Error()
}

// Unwrap gives the direct failure only: it is what the computer's own network
// did, which the page then names; the proxy is named by Proxy.
func (e *HostRouteError) Unwrap() error { return e.Direct }

func usageSummary(raw string) string {
	parts := []string{}
	for _, field := range strings.Split(raw, ";") {
		kv := strings.SplitN(strings.TrimSpace(field), "=", 2)
		if len(kv) != 2 {
			continue
		}
		if kv[0] != "upload" && kv[0] != "download" && kv[0] != "total" && kv[0] != "expire" {
			continue
		}
		if _, err := strconv.ParseUint(kv[1], 10, 64); err == nil {
			parts = append(parts, kv[0]+"="+kv[1])
		}
	}
	return strings.Join(parts, "; ")
}
func publicIP(ip netip.Addr) bool {
	return ip.Is4() && ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !netip.MustParsePrefix("100.64.0.0/10").Contains(ip) && !netip.MustParsePrefix("198.18.0.0/15").Contains(ip)
}

// MainlandDNSURLs are resolvers in mainland China, for host downloads and the
// node domains of Ferry's relay subscription. 1.1.1.1 answers over the host
// network, but with addresses that often do not work from there: with one
// relay subscription, 29 of its 46 node domains resolved to non-public
// addresses, against 3 or 4 here (2026-12-01).
func MainlandDNSURLs() []string {
	return []string{"https://223.5.5.5/dns-query", "https://223.6.6.6/dns-query", "https://1.12.12.12/dns-query"}
}

// BootstrapDNSURLs is the core's default node resolver. Numeric HTTPS
// endpoints need neither the host resolver nor a working proxy.
// Keep in step with cage.DefaultBootstrapDNS (#470).
func BootstrapDNSURLs() []string {
	return append([]string{"https://1.1.1.1/dns-query"}, MainlandDNSURLs()...)
}

func resolveInfrastructureWith(ctx context.Context, host string, client *http.Client, servers []string) (netip.Addr, error) {
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	q := new(dns.Msg)
	q.SetQuestion(dns.Fqdn(host), dns.TypeA)
	wire, err := q.Pack()
	if err != nil {
		return netip.Addr{}, errInfrastructureName
	}
	type result struct {
		ip  netip.Addr
		err error
	}
	results := make(chan result, len(servers))
	// A blocked resolver must not delay a reachable one. Cancel the remaining
	// HTTPS requests once a usable public answer is available.
	for _, server := range servers {
		go func() {
			ip, err := queryInfrastructureDNS(ctx, client, server, q, wire)
			results <- result{ip, err}
		}()
	}
	for range servers {
		select {
		case <-ctx.Done():
			if err := parent.Err(); err != nil {
				return netip.Addr{}, err
			}
			return netip.Addr{}, infrastructureDNSTimeout{}
		case result := <-results:
			if result.err == nil {
				return result.ip, nil
			}
		}
	}
	return netip.Addr{}, errInfrastructureDNS
}

func queryInfrastructureDNS(ctx context.Context, client *http.Client, server string, q *dns.Msg, wire []byte) (netip.Addr, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", server, bytes.NewReader(wire))
	if err != nil {
		return netip.Addr{}, err
	}
	req.Header.Set("Content-Type", "application/dns-message")
	req.Header.Set("Accept", "application/dns-message")
	resp, err := client.Do(req)
	if err != nil {
		return netip.Addr{}, errors.New("代理基础设施域名解析失败")
	}
	defer resp.Body.Close()
	wire, err = io.ReadAll(io.LimitReader(resp.Body, 65536))
	var answer dns.Msg
	if err != nil || resp.StatusCode != 200 || answer.Unpack(wire) != nil || answer.Id != q.Id ||
		!answer.Response || answer.Truncated || answer.Rcode != dns.RcodeSuccess || len(answer.Question) != 1 ||
		!strings.EqualFold(answer.Question[0].Name, q.Question[0].Name) || answer.Question[0].Qtype != dns.TypeA || answer.Question[0].Qclass != dns.ClassINET {
		return netip.Addr{}, errors.New("代理基础设施 DNS 响应无效")
	}
	for _, rr := range answer.Answer {
		if a, ok := rr.(*dns.A); ok {
			if ip, ok := netip.AddrFromSlice(a.A); ok && publicIP(ip.Unmap()) {
				return ip.Unmap(), nil
			}
		}
	}
	return netip.Addr{}, errors.New("代理基础设施域名没有可用公网 IPv4")
}

// subscriptionUserAgent matches the bundled Mihomo core version without
// exposing any product-specific identifier to subscription providers.
const subscriptionUserAgent = "clash.meta/v1.19.33"

func Fetch(ctx context.Context, client *http.Client, rawURL string) ([]byte, string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return nil, "", errors.New("订阅需要完整的 HTTPS 网址，不支持地址内用户名和密码")
	}
	for attempt := 0; ; attempt++ {
		data, usage, retry, err := fetchSubscription(ctx, client, u.String())
		if err == nil || !retry || attempt == len(subscriptionRetryDelays) {
			return data, usage, err
		}
		timer := time.NewTimer(subscriptionRetryDelays[attempt])
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, "", err
		case <-timer.C:
		}
	}
}

// subscriptionRetryDelays: subscription servers behind busy CDNs sometimes
// answer 5xx, 408 or 429, or drop the connection. Two quick retries ride
// that out.
var subscriptionRetryDelays = []time.Duration{300 * time.Millisecond, 800 * time.Millisecond}

// fetchSubscription makes one download attempt. retry reports a failure that
// another attempt soon after may not repeat; refusals and timeouts are final.
func fetchSubscription(ctx context.Context, client *http.Client, target string) (data []byte, usage string, retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, "GET", target, nil)
	if err != nil {
		return nil, "", false, errors.New("订阅网址无效")
	}
	req.Header.Set("User-Agent", subscriptionUserAgent)
	res, err := client.Do(req)
	if err != nil {
		retry = transient(ctx, err)
		var both *HostRouteError
		if errors.As(err, &both) {
			// Two paths were tried already; a third pass would only wait longer.
			return nil, "", false, withCause("订阅下载失败，请检查下载路径和服务地址", err)
		}
		for _, final := range []error{errSubscriptionRedirect, errPrivateSubscription, errInfrastructureName} {
			if errors.Is(err, final) {
				return nil, "", false, final
			}
		}
		if errors.Is(err, errInfrastructureDNS) {
			return nil, "", retry, errInfrastructureDNS
		}
		return nil, "", retry, withCause("订阅下载失败，请检查下载路径和服务地址", err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		code := res.StatusCode
		if code == http.StatusNotFound && strings.Contains(res.Header.Get("Content-Type"), "json") && bytes.Contains(body, []byte(`"cage_only"`)) {
			return nil, "", false, ErrSubscriptionCageOnly
		}
		return nil, "", code == http.StatusRequestTimeout || code == http.StatusTooManyRequests || code >= 500, errors.New("订阅服务器返回 HTTP " + strconv.Itoa(code))
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, MaxImport+1))
	if err != nil || len(b) > MaxImport {
		return nil, "", len(b) <= MaxImport && transient(ctx, err), withCause("订阅下载中断或超过 8 MiB", err)
	}
	if raw := res.Header.Get("Subscription-Userinfo"); len(raw) < 300 {
		// Keep only known numeric metadata; never echo arbitrary headers.
		usage = usageSummary(raw)
	}
	return b, usage, false, nil
}

// causedError is a message for the page that keeps the transport error
// behind it for the event log (jobs log errors.Unwrap). The page shows only
// the message.
type causedError struct {
	message string
	cause   error
}

func (e *causedError) Error() string { return e.message }
func (e *causedError) Unwrap() error { return e.cause }

// withCause drops the request URL from the cause: it carries the
// subscription token.
func withCause(message string, err error) error {
	var u *url.Error
	if errors.As(err, &u) {
		err = u.Err
	}
	return &causedError{message: message, cause: err}
}

func transient(ctx context.Context, err error) bool {
	var timeout interface{ Timeout() bool }
	return ctx.Err() == nil && !(errors.As(err, &timeout) && timeout.Timeout())
}
