package managedproxy

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"slices"
)

func nodeUser(id string) string { return "node-" + id }

func (s Store) nodePassword(id string) string {
	mac := hmac.New(sha256.New, []byte(s.Auth))
	mac.Write([]byte(nodeUser(id)))
	return hex.EncodeToString(mac.Sum(nil))
}

// NodeEndpoint uses the same private core as the environment. Each credential
// matches one outbound node, and cannot select the global proxy group.
// An account route through a chosen 前置 (AccountRouteID) has one too.
func (s Store) NodeEndpoint(id string) (string, error) {
	if v, ok := s.accountVia(id); ok {
		if err := s.CheckAccountRoute(v.Exit, v.Via); err != nil {
			return "", err
		}
		return fmt.Sprintf("socks5://%s@127.0.0.1:%d", url.UserPassword(nodeUser(id), s.nodePassword(id)), s.Port), nil
	}
	if _, ok := s.Find(id); !ok {
		return "", errAccountExitGone
	}
	// An account always exits through a remote node, never a local relay.
	if s.BlockedNodes()[id] != "" || s.LocalRelay(id) {
		return "", ErrLocalProxyNode
	}
	return fmt.Sprintf("socks5://%s@127.0.0.1:%d", url.UserPassword(nodeUser(id), s.nodePassword(id)), s.Port), nil
}

// RelayEndpoint is the core endpoint of the route without its exit: the
// credentials of the hop before the exit (its 前置). For an auto 前置 there
// that is the node it uses now (active names it from the core's group), or
// its first candidate while the core does not say. ok is false for a route
// of one node, which has no 前置.
func (s Store) RelayEndpoint(active func(group string) string) (endpoint string, ok bool, err error) {
	if len(s.RouteHops) >= 2 {
		hops, err := s.ResolveRoute()
		if err != nil {
			return "", false, err
		}
		hop := hops[len(hops)-2]
		id := hop.NodeID
		if hop.Relay != nil {
			id = hop.Candidates[0] // ResolveRoute leaves a group one at least
			if now := active(hop.GroupName); slices.Contains(hop.Candidates, now) {
				id = now
			}
		}
		endpoint, err = s.NodeEndpoint(id)
		return endpoint, err == nil, err
	}
	if len(s.Chain) < 2 {
		return "", false, nil
	}
	endpoint, err = s.NodeEndpoint(s.Chain[len(s.Chain)-2])
	return endpoint, err == nil, err
}

// ActiveMember names the node a group of the running core uses now, or ""
// when the core does not answer.
func ActiveMember(ctx context.Context, profile, group string) string {
	var pg struct {
		Now string `json:"now"`
	}
	if err := API(ctx, profile, "GET", "/proxies/"+url.PathEscape(group), nil, &pg); err != nil {
		return ""
	}
	return pg.Now
}
