package managedproxy

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
)

// Account exits and their 前置 (user, 2026-12-01).
//
// An account exit is a node a Claude account goes out through instead of
// the environment's route. It used to be the node as imported, so a Ferry
// exit chosen there was dialed directly, which does not work from China.
//   - A node of a source in ViaRelaySources (Ferry's exits) goes through the
//     environment's 前置, the hop before its exit, when the route has one;
//     one that is itself a hop of that route, through the hop before it.
//   - Any other node goes out as imported, unless the account asked for a
//     前置 (「需要前置」): that pair is an AccountVia, with a credential of
//     its own, so two accounts can use one exit with and without a 前置.

// AccountVia is an account exit with the 前置 an account chose for it.
type AccountVia struct {
	Exit string `json:"exit"`
	Via  string `json:"via"`
}

var (
	ErrAccountViaGone       = errors.New("账号的前置节点已移除，请重新选择")
	ErrAccountViaFerry      = errors.New("Ferry 出口不能当前置")
	ErrAccountViaIsExit     = errors.New("更改账号线路失败，原因是出口和前置是同一个节点。解决建议：重新选择前置或出口。")
	ErrAccountViaNotApplied = errors.New("使用账号失败，原因是它的线路还没有应用。解决建议：稍后再试，或在账号设置里点「应用」。")
	errAccountExitGone      = errors.New("账号绑定的代理节点已移除，请重新选择")
)

// AccountRouteID names an account's route: the exit itself without a 前置,
// else an ID of the same form as a node's, so the gate, the exit checks and
// the region records treat the pair like a node.
func AccountRouteID(exit, via string) string {
	if via == "" {
		return exit
	}
	sum := sha256.Sum256([]byte("account-via\x00" + exit + "\x00" + via))
	return hex.EncodeToString(sum[:12])
}

func (s Store) accountVia(id string) (AccountVia, bool) {
	for _, v := range s.AccountVias {
		if AccountRouteID(v.Exit, v.Via) == id {
			return v, true
		}
	}
	return AccountVia{}, false
}

// AccountExit is the node an account route goes out through.
func (s Store) AccountExit(id string) string {
	if v, ok := s.accountVia(id); ok {
		return v.Exit
	}
	return id
}

// HasAccountRoute says the store renders a route for this account route ID:
// a node, or a registered exit and 前置.
func (s Store) HasAccountRoute(id string) bool {
	if _, ok := s.accountVia(id); ok {
		return true
	}
	_, ok := s.Find(id)
	return ok
}

// RelayedNode says the node belongs to a source whose nodes go through the
// environment's 前置 as account exits (Ferry's).
func (s Store) RelayedNode(id string) bool {
	for _, src := range s.Sources {
		if slices.Contains(s.ViaRelaySources, src.ID) && slices.ContainsFunc(src.Nodes, func(n Node) bool { return n.ID == id }) {
			return true
		}
	}
	return false
}

// CheckAccountRoute says whether exit, through via when set, can be an
// account's route in this store.
func (s Store) CheckAccountRoute(exit, via string) error {
	if _, ok := s.Find(exit); !ok {
		return errAccountExitGone
	}
	blocked := s.BlockedNodes()
	if blocked[exit] != "" || s.LocalRelay(exit) {
		return ErrLocalProxyNode
	}
	if via == "" {
		return nil
	}
	if s.RelayedNode(exit) {
		// Ferry's exits always use the environment's 前置.
		return errors.New("Ferry 出口自动经环境的前置，不能另选前置")
	}
	if _, ok := s.Find(via); !ok || via == exit || blocked[via] != "" {
		return ErrAccountViaGone
	}
	if s.RelayedNode(via) {
		return ErrAccountViaFerry
	}
	return nil
}

// EnvironmentVia is the target an account route through the environment's
// 前置 dials through: the hop before the exit (a node, or the auto 前置's
// group), "" for a route of one node. inVia lists the nodes of that 前置,
// which never go through themselves.
func environmentVia(hops []ResolvedHop) (string, map[string]bool) {
	if len(hops) < 2 {
		return "", nil
	}
	inVia := map[string]bool{}
	for _, hop := range hops[:len(hops)-1] {
		if hop.Relay != nil {
			for _, id := range hop.Candidates {
				inVia[id] = true
			}
		} else {
			inVia[hop.NodeID] = true
		}
	}
	return hops[len(hops)-2].targetName(), inVia
}
