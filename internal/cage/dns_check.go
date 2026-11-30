package cage

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/usererror"
	"github.com/miekg/dns"
)

// DNSCheckHost is the name the first installation resolves before anything
// else: APT's default Debian source.
const DNSCheckHost = "deb.debian.org"

// DNSEndpointCheck is one encrypted DNS endpoint's answer for a name, queried
// through the selected proxy as guest DNS is (#815).
type DNSEndpointCheck struct {
	Endpoint string `json:"endpoint"`
	// Result is "ok"; "connection" when no HTTPS exchange completed, such as
	// a TLS failure through the proxy; "response" for an HTTP or DNS error
	// answer; or "no_address" for a valid answer without an IPv4 address.
	Result  string `json:"result"`
	Address string `json:"address,omitempty"`
	Detail  string `json:"detail,omitempty"`
	// Interface marks a "connection" result whose TLS handshake was cut off
	// while the core logged Windows refusing its own connection to the node
	// (#1106): the endpoint was never reached, so it is not at fault.
	Interface bool `json:"interface,omitempty"`
}

// CheckDNSEndpoints queries each configured encrypted DNS endpoint once for
// host's IPv4 address, in order, through the same proxy-only transport as
// guest DNS. It never uses the host resolver.
func (e *Egress) CheckDNSEndpoints(ctx context.Context, host string) []DNSEndpointCheck {
	checks := make([]DNSEndpointCheck, 0, len(e.dnsURLs))
	for _, endpoint := range e.dnsURLs {
		attempt, cancel := context.WithTimeout(ctx, 10*time.Second)
		checks = append(checks, e.checkDNSEndpoint(attempt, endpoint, host))
		cancel()
	}
	return checks
}

func (e *Egress) checkDNSEndpoint(ctx context.Context, endpoint, host string) DNSEndpointCheck {
	check := DNSEndpointCheck{Endpoint: endpoint}
	q := new(dns.Msg)
	q.SetQuestion(dns.Fqdn(host), dns.TypeA)
	wire, err := q.Pack()
	if err != nil {
		check.Result, check.Detail = "response", err.Error()
		return check
	}
	// The core log is shared with concurrent requests: its refusal explains
	// only this request's own interrupted handshake (upstream 899c2b85).
	started := time.Now()
	var tlsStarted, tlsDone atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		TLSHandshakeStart: func() { tlsStarted.Store(true) },
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			if err == nil {
				tlsDone.Store(true)
			}
		},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(wire))
	if err != nil {
		check.Result, check.Detail = "connection", err.Error()
		return check
	}
	req.Header.Set("Content-Type", "application/dns-message")
	req.Header.Set("Accept", "application/dns-message")
	resp, err := e.client.Do(req)
	if err != nil {
		// The URL is shown beside the result; keep only the cause.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		check.Result, check.Detail = "connection", err.Error()
		check.Interface = tlsStarted.Load() && !tlsDone.Load() && connectionInterrupted(err) && coreInterfaceDialRefused(started)
		return check
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		check.Result, check.Detail = "response", fmt.Sprintf("HTTP %d", resp.StatusCode)
		return check
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 65536))
	if err != nil {
		check.Result, check.Detail = "connection", err.Error()
		return check
	}
	answer := new(dns.Msg)
	if err = answer.Unpack(body); err != nil || !answer.Response || answer.Id != q.Id {
		check.Result, check.Detail = "response", "invalid DNS response"
		return check
	}
	if answer.Rcode != dns.RcodeSuccess {
		check.Result, check.Detail = "response", strings.ToUpper(dns.RcodeToString[answer.Rcode])
		return check
	}
	for _, record := range answer.Answer {
		if a, ok := record.(*dns.A); ok {
			check.Result, check.Address = "ok", a.A.String()
			return check
		}
	}
	check.Result = "no_address"
	return check
}

// DNSNodeFailure: no endpoint answered, and the core logged since the check
// started that it could not reach the node. Every endpoint then failed for
// that reason, whatever each appears to say (upstream #1189): the failure
// says so above the list instead of sending people to change endpoints.
// The queries go through the core's applied route, so only failures at its
// hops count: a speed test meanwhile dials dead nodes too (cage-4d).
func DNSNodeFailure(since time.Time, checks []DNSEndpointCheck) *usererror.Failure {
	for _, check := range checks {
		if check.Result == "ok" {
			return nil
		}
	}
	failure, _ := coreDialFailure(since, true)
	if failure.Stage == "" {
		return nil
	}
	f := probeDialFailure(failure)
	f.Lead = usererror.LeadOf("检查加密 DNS")
	f.Tools = nil
	return f
}

// CheckDNS runs CheckDNSEndpoints for a configuration's endpoints and proxy.
func CheckDNS(ctx context.Context, c Config, host string) ([]DNSEndpointCheck, error) {
	e, err := NewEgress(c)
	if err != nil {
		return nil, err
	}
	defer e.client.CloseIdleConnections()
	return e.CheckDNSEndpoints(ctx, host), nil
}
