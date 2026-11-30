package managedproxy

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"go.yaml.in/yaml/v3"
)

// The core accepts a local connection before it dials the node, so whatever
// stops it from reaching the node looks the same to the caller: a connection
// that closes or stays silent. The reason is only in the core's log. Each
// failed dial is classified by the step it stopped at, in the order the core
// takes them.
const (
	// Leaving this machine through the network interface the core is bound to.
	DialStageBind = "bind"
	// Finding the node's address.
	DialStageResolve = "resolve"
	// Reaching the node's port.
	DialStageConnect = "connect"
	// Being accepted by the node: TLS, REALITY or the protocol's own sign-in.
	DialStageHandshake = "handshake"
)

// The hop of the applied route a failure belongs to.
const (
	RouteHopSingle = "single"
	RouteHopRelay  = "relay"
	RouteHopExit   = "exit"
)

// DialFailure is why the core could not reach a node. Stage and Cause are
// fixed words, never text from the log; Hop is empty when the log does not
// name exactly one hop of the applied route.
type DialFailure struct {
	Stage string
	Cause string
	Hop   string
}

// DialFailureMarker prefixes the proxy log record that carries a classified
// failure. Only fixed words follow it, so it survives diagnostic redaction
// while node names and addresses do not.
const DialFailureMarker = "cage-dial-failure="

func (f DialFailure) marker() string {
	marker := DialFailureMarker + f.Stage + "/" + f.Cause
	if f.Hop != "" {
		marker += " hop=" + f.Hop
	}
	return marker
}

// ParseDialFailure reads a record written by CoreLogStream.
func ParseDialFailure(message string) (DialFailure, bool) {
	rest, ok := strings.CutPrefix(message, DialFailureMarker)
	if !ok {
		return DialFailure{}, false
	}
	kind, hop, _ := strings.Cut(rest, " hop=")
	stage, cause, ok := strings.Cut(kind, "/")
	return DialFailure{Stage: stage, Cause: cause, Hop: hop}, ok
}

const realityFailure = `reality\b[\s:]*(?:authentication|auth|verification)\s+failed`

var (
	// "[TCP] dial <group> (match <rule>) <source> --> <target> error: <cause>".
	dialFailureLine = regexp.MustCompile(`\[(?:TCP|UDP)\] dial .*? error: (.*)$`)
	// Mihomo's outbounds wrap dial failures as "<server:port> connect error:
	// <cause>"; through dialer-proxy the relay's endpoint is the innermost one.
	dialFailureEndpoint = regexp.MustCompile(`(\S+) connect error:\s*`)
	realityFailureLine  = regexp.MustCompile(`(?i)\b` + realityFailure)
)

// The first rule that matches the cause decides. The operating system's own
// words differ between platforms, and Windows gives them in the system's
// language when it has no English ones, so the frequent failures are listed
// in both and the system call that failed ("bind:") decides where it can.
var dialFailureRules = []struct {
	pattern      *regexp.Regexp
	stage, cause string
}{
	{realityFailureLine, DialStageHandshake, "reality"},
	// Go's TLS: "EncryptedClientHelloConfigList contains no valid configs",
	// "server rejected ECH" and other ECH failures.
	{regexp.MustCompile(`EncryptedClientHello|\bECH\b`), DialStageHandshake, "ech"},

	{regexp.MustCompile(`(?i)couldn't find ip|no such host`), DialStageResolve, "not-found"},
	{regexp.MustCompile(`(?i)dns resolve failed|all DNS requests failed`), DialStageResolve, "unavailable"},

	{regexp.MustCompile(`(?i)no such device|interface not found|no such network interface|addr not found`), DialStageBind, "interface-missing"},
	// With the interface chosen but no source address the system can use,
	// Windows answers 10049 to connect rather than to bind (issue 1106).
	{regexp.MustCompile(`(?i)can(?:no|')t assign requested address|requested address is not valid in its context|在其上下文中，该请求的地址无效`), DialStageBind, "address-unavailable"},
	{regexp.MustCompile(`\bbind: `), DialStageBind, "refused"},

	{regexp.MustCompile(`(?i)connection refused|actively refused|积极拒绝`), DialStageConnect, "refused"},
	{regexp.MustCompile(`(?i)network is unreachable|no route to host|unreachable network|unreachable host|无法连接的网络|无法连接的主机`), DialStageConnect, "unreachable"},
	{regexp.MustCompile(`(?i)i/o timeout|operation timed out|did not properly respond|没有正确答复`), DialStageConnect, "timeout"},
	{regexp.MustCompile(`(?i)connection reset|forcibly closed|强迫关闭`), DialStageConnect, "reset"},

	{regexp.MustCompile(`(?i)x509: |failed to verify certificate|bad certificate`), DialStageHandshake, "certificate"},
	{regexp.MustCompile(`(?i)first record does not look like a TLS handshake`), DialStageHandshake, "not-tls"},
	{regexp.MustCompile(`(?i)authentication failed|auth failed|unauthorized`), DialStageHandshake, "rejected"},
	{regexp.MustCompile(`(?i)\btls: |remote error: `), DialStageHandshake, "tls"},
	// The port answered, or the protocol has no connection to open first, and
	// the handshake then got no reply in time.
	{regexp.MustCompile(`(?i)context deadline exceeded`), DialStageHandshake, "timeout"},
	{regexp.MustCompile(`\bEOF\b`), DialStageHandshake, "closed"},
}

// ClassifyDialFailure reads one line of the core's log. It reports false for
// lines that are not a failed dial and for causes it does not know.
func ClassifyDialFailure(line string) (DialFailure, bool) {
	cause := ""
	if match := dialFailureLine.FindStringSubmatch(line); match != nil {
		cause = match[1]
		if nested := dialFailureEndpoint.FindAllStringIndex(cause, -1); nested != nil {
			cause = cause[nested[len(nested)-1][1]:]
		}
	} else if !realityFailureLine.MatchString(line) {
		// A REALITY failure is also recognized on its own, as older cores and
		// redacted records write it.
		return DialFailure{}, false
	} else {
		cause = line
	}
	for _, rule := range dialFailureRules {
		if rule.pattern.MatchString(cause) {
			return DialFailure{Stage: rule.stage, Cause: rule.cause}, true
		}
	}
	return DialFailure{}, false
}

// CoreLogStream records the core's output under the "proxy" source. Before
// redaction it classifies each failed dial and maps the failed endpoint to
// its role in the applied route, so a later probe can name the step and the
// hop without the address.
func CoreLogStream(store *diagnostics.Store, profile, level string) *diagnostics.Stream {
	runtimePath := filepath.Join(Dir(profile), "config.yaml")
	return diagnostics.NewStreamWithConsumer(store, "proxy", level, nil, func(line string) bool {
		if failure, ok := ClassifyDialFailure(line); ok {
			failure.Hop = failedHop(line, runtimePath)
			_ = store.Record("warn", "proxy", failure.marker())
		}
		return false
	})
}

// failedHop returns "" unless the failed endpoint belongs to exactly one hop
// of the selected route.
func failedHop(line, runtimePath string) string {
	endpoints := dialFailureEndpoint.FindAllStringSubmatch(line, -1)
	if endpoints == nil {
		return ""
	}
	endpoint := endpoints[len(endpoints)-1][1]
	route := runtimeRouteEndpoints(runtimePath)
	failed, found := -1, 0
	for i, hop := range route {
		if strings.EqualFold(hop, endpoint) {
			failed, found = i, found+1
		}
	}
	switch {
	case found != 1:
		return ""
	case len(route) == 1:
		return RouteHopSingle
	case failed == len(route)-1:
		return RouteHopExit
	default:
		return RouteHopRelay
	}
}

// runtimeRouteEndpoints lists the server endpoints from entry to exit of the
// group's selected node, following dialer-proxy as the core does. An auto
// relay group (CAGE-RELAY-*) is one hop whose endpoint is left empty: the core
// picks its node at run time, and its candidates are probed by health checks
// whose failures do not mean the route failed. The route goes on through the
// dialer its candidates share.
func runtimeRouteEndpoints(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var config struct {
		Proxies []struct {
			Name   string `yaml:"name"`
			Server string `yaml:"server"`
			Port   any    `yaml:"port"`
			Dialer string `yaml:"dialer-proxy"`
		} `yaml:"proxies"`
		Groups []struct {
			Name    string   `yaml:"name"`
			Proxies []string `yaml:"proxies"`
		} `yaml:"proxy-groups"`
	}
	if yaml.Unmarshal(data, &config) != nil {
		return nil
	}
	selected := ""
	relayGroups := map[string][]string{}
	for _, group := range config.Groups {
		if group.Name == Group && len(group.Proxies) == 1 {
			selected = group.Proxies[0]
		}
		if strings.HasPrefix(group.Name, relayGroupPrefix) {
			relayGroups[group.Name] = group.Proxies
		}
	}
	dialerOf := func(name string) (string, bool) {
		for _, proxy := range config.Proxies {
			if proxy.Name == name {
				return proxy.Dialer, true
			}
		}
		return "", false
	}
	var reversed []string
	seen := map[string]bool{}
	for name := selected; name != "" && !seen[name]; {
		seen[name] = true
		next := ""
		if candidates, group := relayGroups[name]; group {
			reversed = append(reversed, "")
			for _, candidate := range candidates {
				if dialer, found := dialerOf(candidate); found {
					next = dialer
					break
				}
			}
			name = next
			continue
		}
		for _, proxy := range config.Proxies {
			if proxy.Name == name {
				reversed = append(reversed, net.JoinHostPort(strings.Trim(proxy.Server, "[]"), fmt.Sprint(proxy.Port)))
				next = proxy.Dialer
				break
			}
		}
		name = next
	}
	route := make([]string, len(reversed))
	for i, endpoint := range reversed {
		route[len(reversed)-1-i] = endpoint
	}
	return route
}
