package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
)

// Ferry is a sing-box panel an organisation runs for its exits. In the
// "从 Ferry 配置" first run the employee's own subscription is imported and
// applied first, then Ferry is reached through that route only, so a panel
// the host network cannot reach still works:
//
//	POST <server>/cage/v1/login  {"username","password"}
//	  -> {"user","sub_url","exits":[{"name","region"}]}
const (
	ferryMaxReply = 1 << 20
	ferryMaxExits = 300
)

var ferryRegionCode = regexp.MustCompile(`^[A-Z]{2}$`)

// ferryClientFor gives the client Ferry requests use: the relay hop of the
// applied route (see ferryHopClient), never the host network. Tests replace it.
var ferryClientFor = func(s *Server) (*http.Client, error) {
	client, err := s.ferryHopClient()
	if err != nil {
		return nil, err
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return errors.New("Ferry 地址发生跳转，已停止")
	}
	return client, nil
}

// ferryImport saves the exits as a source, as POST /api/proxy/import does.
// Tests replace it.
var ferryImport = func(s *Server, input proxyInput, pauseVersion *uint64) error {
	return s.ferrySaveExits(input, pauseVersion)
}

// ferrySaveExits imports the exits, or on a later sign-in updates the source
// imported before in place: its node IDs, and so the chain, stay.
func (s *Server) ferrySaveExits(input proxyInput, pauseVersion *uint64) error {
	p, err := managedproxy.Load(s.profile)
	if err != nil {
		return err
	}
	if i := ferryKnownSource(p, loadFerryState(s.profile), input); i >= 0 {
		src := p.Sources[i]
		if src.URL != input.URL {
			if err := s.changeProxy("edit", proxyInput{ID: src.ID, Name: src.Name, URL: input.URL, Interval: src.Interval}, pauseVersion); err != nil {
				return err
			}
		}
		err := s.changeProxy("refresh", proxyInput{ID: src.ID, viaFerry: true}, pauseVersion)
		s.ferryRememberSource(src.ID)
		return err
	}
	input.viaFerry = true
	if err := s.changeProxy("import", input, pauseVersion); err != nil {
		return err
	}
	if p, err := managedproxy.Load(s.profile); err == nil {
		for i := len(p.Sources) - 1; i >= 0; i-- {
			if p.Sources[i].Name == input.Name && p.Sources[i].URL == input.URL {
				s.ferryRememberSource(p.Sources[i].ID)
				break
			}
		}
	}
	return nil
}

// ferryKnownSource is the source a sign-in updates in place, or -1: the one
// ferry.json names, else one with Ferry's name and this very subscription. A
// source of the user's that only shares the name keeps its subscription.
func ferryKnownSource(p managedproxy.Store, state ferryState, input proxyInput) int {
	if i := ferrySourceIndex(p, state); i >= 0 && p.Sources[i].URL != "" {
		return i
	}
	for i, src := range p.Sources {
		if src.Name == input.Name && src.URL != "" && src.URL == input.URL {
			return i
		}
	}
	return -1
}

func (s *Server) ferryRememberSource(id string) {
	if _, err := s.ferryUpdateState(func(state *ferryState) bool {
		if state.Source == id {
			return false
		}
		state.Source = id
		return true
	}); err != nil {
		diagnostics.Log("warn", "ferry", "Ferry 状态未能保存："+err.Error())
	}
}

// ferryFollowExit handles an update of the Ferry source that drops the exit
// the route uses: the organisation renamed it or moved the user to another
// exit. Instead of the update being refused while the old exit may stop
// working, the route moves to Ferry's new exit (same region, then same
// protocol, then Ferry's order) and keeps its relay hops, fixed or auto. A
// route whose exit is not Ferry's is the user's choice and is left alone.
func (s *Server) ferryFollowExitOn(action string, p managedproxy.Store, index int, in proxyInput, data []byte, usage string) (managedproxy.Store, bool) {
	if action != "refresh" {
		return p, false
	}
	return s.ferryFollowExit(p, index, in, data, usage)
}

func (s *Server) ferryFollowExit(p managedproxy.Store, index int, in proxyInput, data []byte, usage string) (managedproxy.Store, bool) {
	if index < 0 || p.Selected == "" {
		return p, false
	}
	src := p.Sources[index]
	if state := loadFerryState(s.profile); state.Source == "" || state.Source != src.ID {
		return p, false
	}
	var old managedproxy.Node
	found := false
	for _, n := range src.Nodes {
		if n.ID == p.Selected {
			old, found = n, true
		}
	}
	if !found {
		return p, false
	}
	next := p
	next.Sources = append([]managedproxy.Source(nil), p.Sources...)
	chain := append([]string(nil), p.Chain...)
	hops := copyRouteHops(p.RouteHops)
	next.Selected, next.Chain, next.RouteHops = "", nil, nil
	if err := next.Import(in.Name, in.URL, data, in.ID, in.Interval, usage); err != nil {
		return p, false
	}
	if _, kept := next.Find(old.ID); kept {
		return p, false
	}
	// An auto 前置's chosen nodes lose the ones this update dropped, as a
	// plain update of the source does; the new exit is none of them.
	gone := map[string]bool{}
	for _, n := range src.Nodes {
		gone[n.ID] = true
	}
	for _, n := range next.Sources[index].Nodes {
		delete(gone, n.ID)
	}
	pooled := map[string]bool{}
	for _, hop := range hops {
		if hop.Relay == nil || len(hop.Relay.NodeIDs) == 0 {
			continue
		}
		kept := make([]string, 0, len(hop.Relay.NodeIDs))
		for _, id := range hop.Relay.NodeIDs {
			if !gone[id] {
				kept = append(kept, id)
				pooled[id] = true
			}
		}
		if len(kept) == 0 {
			return p, false
		}
		hop.Relay.NodeIDs = kept
	}
	exit := ferryNearestExit(old, next.Sources[index].Nodes, next.BlockedNodes(), pooled)
	if exit == "" {
		return p, false
	}
	if len(hops) > 0 {
		hops[len(hops)-1].NodeID = exit
		next.Selected, next.RouteHops = exit, hops
	} else {
		if len(chain) > 0 {
			chain[len(chain)-1] = exit
		}
		next.Selected, next.Chain = exit, chain
	}
	if _, err := next.Route(); err != nil {
		return p, false
	}
	diagnostics.Log("info", "ferry", "Ferry 的出口已变更，代理链改用新出口")
	return next, true
}

// ferryNearestExit is Ferry's exit closest to one it dropped: same region,
// then same protocol, then Ferry's order. "" when none is left.
func ferryNearestExit(old managedproxy.Node, nodes []managedproxy.Node, blocked map[string]string, skip map[string]bool) string {
	region := flagRegion(old.Name)
	exit, best := "", -1
	for _, n := range nodes {
		if blocked[n.ID] != "" || skip[n.ID] {
			continue
		}
		score := 0
		if region != "" && flagRegion(n.Name) == region {
			score += 2
		}
		if n.Type == old.Type {
			score++
		}
		if score > best {
			exit, best = n.ID, score
		}
	}
	return exit
}

// ferryFollowAccounts moves the accounts whose exit an update of the Ferry
// source dropped to Ferry's nearest new exit, as ferryFollowExit moves the
// environment's route (user, 2026-12-01). before is the source's nodes
// before the update; the store on disk has them after it, so an update put
// off or not applied changes no account.
func (s *Server) ferryFollowAccounts(sourceID string, before []managedproxy.Node) {
	p, err := managedproxy.Load(s.profile)
	if err != nil {
		return
	}
	index := slices.IndexFunc(p.Sources, func(src managedproxy.Source) bool { return src.ID == sourceID })
	if index < 0 {
		return
	}
	nodes := p.Sources[index].Nodes
	gone := map[string]managedproxy.Node{}
	for _, n := range before {
		if !slices.ContainsFunc(nodes, func(m managedproxy.Node) bool { return m.ID == n.ID }) {
			gone[n.ID] = n
		}
	}
	if len(gone) == 0 {
		return
	}
	blocked := p.BlockedNodes()
	replace := func(id string) (string, bool) {
		old, dropped := gone[id]
		if !dropped {
			return "", false
		}
		next := ferryNearestExit(old, nodes, blocked, nil)
		return next, next != ""
	}
	m := &s.claudeAccounts
	m.mu.Lock()
	defer m.mu.Unlock()
	list, err := s.loadClaudeAccounts()
	if err != nil {
		return
	}
	moved := 0
	for i := range list.Accounts {
		if next, ok := replace(list.Accounts[i].ProxyNodeID); ok {
			list.Accounts[i].ProxyNodeID, list.Accounts[i].ProxyViaID = next, ""
			moved++
		}
	}
	if next, ok := replace(list.PendingProxyNode); ok {
		list.PendingProxyNode, list.PendingProxyVia = next, ""
		moved++
	}
	if moved > 0 && s.saveClaudeAccounts(list) == nil {
		diagnostics.Log("info", "ferry", fmt.Sprintf("Ferry 的出口已变更，%d 个账号改用新出口", moved))
	}
}

// copyRouteHops copies hops deep enough to change a hop's node or a group's
// chosen nodes without touching the store they came from.
func copyRouteHops(hops []managedproxy.RouteHop) []managedproxy.RouteHop {
	out := make([]managedproxy.RouteHop, len(hops))
	for i, h := range hops {
		out[i].NodeID = h.NodeID
		if h.Relay != nil {
			relay := *h.Relay
			relay.NodeIDs = append([]string(nil), h.Relay.NodeIDs...)
			out[i].Relay = &relay
		}
	}
	return out
}

// flagRegion reads the flag a Ferry node name starts with ("🇦🇺 悉尼") as
// its region code.
func flagRegion(name string) string {
	r := []rune(strings.TrimSpace(name))
	const a, z = 0x1F1E6, 0x1F1FF
	if len(r) >= 2 && r[0] >= a && r[0] <= z && r[1] >= a && r[1] <= z {
		return string([]rune{'A' + r[0] - a, 'A' + r[1] - a})
	}
	return ""
}

// ferryState is what the profile keeps of Ferry (ferry.json): the address and
// user last signed in with, their exits, and the source the exits were
// imported as.
type ferryState struct {
	Server string      `json:"server,omitempty"`
	User   string      `json:"user,omitempty"`
	Exits  []ferryExit `json:"exits,omitempty"`
	Source string      `json:"source,omitempty"`
	// Session is this computer's Ferry session (ferry_session.go), a
	// credential: it never leaves the backend. SessionEnded: Ferry ended it.
	Session      string `json:"session,omitempty"`
	SessionEnded bool   `json:"session_ended,omitempty"`
	// AccountOff is Ferry's "disabled" or "expired" from the last report.
	AccountOff string `json:"account_off,omitempty"`
	// ExitsRev is Ferry's version of the exits, from the last report.
	ExitsRev string `json:"exits_rev,omitempty"`
	// DeviceSeed stands in for a machine ID the system does not have.
	DeviceSeed string `json:"device_seed,omitempty"`
	// LastServer and LastUser are what was last typed to sign in, kept even
	// when the sign-in failed or the page was left, so the Ferry pages open
	// with them filled in (user, 2026-11-30). Never the password.
	LastServer string `json:"last_server,omitempty"`
	LastUser   string `json:"last_user,omitempty"`
	// MaxDevices is how many computers the account may be signed in on at
	// once (0: any number), from Ferry's last answer. With a limit each
	// computer has its own subscription, and signing out stops its exits.
	MaxDevices int `json:"max_devices,omitempty"`
	// Events is Ferry's version of the account the long poll waits on
	// (ferry_events.go), opaque.
	Events string `json:"events,omitempty"`
	// Revoked is when this computer was signed out of a limited account
	// (ferry_revoke.go); Cleanup: the Ferry source is still to be removed and
	// the route moved to the relay; Fallback names the node it moved to.
	Revoked  int64  `json:"revoked,omitempty"`
	Cleanup  bool   `json:"cleanup,omitempty"`
	Fallback string `json:"fallback,omitempty"`
	// SubscriptionOff: signed out, still on Ferry's shared exits, and Ferry no
	// longer serves them (the account got a limit of computers, 2026-11-30):
	// signing in again gives this computer its own.
	SubscriptionOff bool `json:"subscription_off,omitempty"`
}

func loadFerryState(profile string) ferryState {
	state, _ := readFerryState(profile)
	return state
}

// readFerryState also says when the state is there but cannot be read now,
// which is not the same as no Ferry.
func readFerryState(profile string) (ferryState, error) {
	var state ferryState
	if profile == "" {
		return state, nil
	}
	raw, err := os.ReadFile(filepath.Join(profile, "ferry.json"))
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err == nil && len(raw) >= 64<<10 {
		err = errors.New("ferry.json is too large")
	}
	if err == nil {
		err = json.Unmarshal(raw, &state)
	}
	return state, err
}

func saveFerryState(profile string, state ferryState) error {
	if profile == "" {
		return nil
	}
	return writePrivate(filepath.Join(profile, "ferry.json"), state)
}

// ferryUpdateState reads ferry.json, lets change edit it, and saves it when
// change says so, all under one lock: the heartbeat, a sign-in, a sign-out
// and the device seed each change fields of the same file.
func (s *Server) ferryUpdateState(change func(*ferryState) bool) (ferryState, error) {
	s.ferryStateMu.Lock()
	defer s.ferryStateMu.Unlock()
	state := loadFerryState(s.profile)
	if !change(&state) {
		return state, nil
	}
	return state, saveFerryState(s.profile, state)
}

// ferryStatus is GET /api/ferry: the address and user to prefill, the exits
// of the last sign-in and the source they were imported as, whether this
// computer is signed in (never the session itself), and its ID for Ferry.
func (s *Server) ferryStatus(w http.ResponseWriter, r *http.Request) {
	state := loadFerryState(s.profile)
	exits := state.Exits
	if exits == nil {
		exits = []ferryExit{}
	}
	lastServer, lastUser := state.LastServer, state.LastUser
	if lastServer == "" {
		lastServer = state.Server
	}
	if lastUser == "" {
		lastUser = state.User
	}
	jsonReply(w, map[string]any{"server": state.Server, "user": state.User, "exits": exits, "source": state.Source,
		"last_server": lastServer, "last_user": lastUser,
		"signed_in": state.Session != "", "session_ended": state.SessionEnded, "account_off": state.AccountOff, "device": s.ferryDevice(),
		"device_name": ferryDeviceName(), "max_devices": state.MaxDevices,
		"revoked": state.Revoked != 0, "cleanup": state.Cleanup, "cleanup_wait": s.ferryCleanupWaits(state), "fallback": state.Fallback, "subscription_off": state.SubscriptionOff,
		"exit_ok": s.ferryExitState()})
}

type ferryExit struct {
	Name   string `json:"name"`
	Region string `json:"region"`
}

type ferryLoginReply struct {
	User   string      `json:"user"`
	SubURL string      `json:"sub_url"`
	Exits  []ferryExit `json:"exits"`
	// Session: this computer's new Ferry session; never sent to the page.
	Session string `json:"session"`
	// MaxDevices: the account's limit of computers, 0 for none. State: what
	// the long poll waits on first.
	MaxDevices int    `json:"max_devices"`
	State      string `json:"state"`
}

// ferryDeviceLimit is Ferry's 409 device_limit: the account is signed in on
// as many computers as it may be, this one not among them. The page lists
// them so one can be signed out (POST /api/ferry/devices/revoke).
type ferryDeviceLimit struct {
	Limit   int           `json:"limit"`
	Devices []ferryDevice `json:"devices"`
}

func (e *ferryDeviceLimit) Error() string { return "已登录的电脑数已达上限" }

// ferryDevice is a computer signed in to the account, as Ferry lists it: a
// random ID of Ferry's (not the hardware ID), the computer's name, when it
// last reported (0: never) and whether Ferry counts it online.
type ferryDevice struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	LastSeen int64  `json:"last_seen"`
	Online   bool   `json:"online"`
}

const ferryMaxDevices = 100

func ferryParseDeviceLimit(raw []byte) (*ferryDeviceLimit, error) {
	var answer ferryDeviceLimit
	if err := json.Unmarshal(raw, &answer); err != nil || answer.Limit < 0 || len(answer.Devices) > ferryMaxDevices {
		return nil, errors.New("Ferry 的回答无法识别")
	}
	for i, d := range answer.Devices {
		if d.ID == "" || len(d.ID) > 64 || !utf8.ValidString(d.ID) || strings.ContainsFunc(d.ID, unicode.IsControl) || d.LastSeen < 0 {
			return nil, errors.New("Ferry 的回答无法识别")
		}
		answer.Devices[i].Name = cleanFerryDeviceName(d.Name)
	}
	if answer.Devices == nil {
		answer.Devices = []ferryDevice{}
	}
	return &answer, nil
}

// ferryHostname gives the computer's name. Tests replace it.
var ferryHostname = os.Hostname

// ferryDeviceName is how the Ferry console names this computer: its
// computer name, as Windows settings show it (user, 2026-11-30). For display
// only: Ferry tells computers apart by ferryDevice.
func ferryDeviceName() string {
	name, err := ferryHostname()
	if err != nil || strings.TrimSpace(name) == "" {
		name = os.Getenv("COMPUTERNAME")
	}
	return cleanFerryDeviceName(name)
}

// cleanFerryDeviceName is a name as Ferry takes it: no control characters,
// trimmed, at most 64 characters.
func cleanFerryDeviceName(name string) string {
	if !utf8.ValidString(name) {
		name = strings.ToValidUTF8(name, "")
	}
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name))
	if r := []rune(name); len(r) > 64 {
		name = strings.TrimSpace(string(r[:64]))
	}
	return name
}

// ferryError is a Ferry answer shown to the user as it is; status is what
// the workbench API answers with.
type ferryError struct {
	status  int
	message string
}

func (e *ferryError) Error() string { return e.message }

// ferryEndpoint joins an API path onto the server address the user entered.
func ferryEndpoint(server, path string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(server))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" || u.Opaque != "" {
		return "", &ferryError{http.StatusBadRequest, "Ferry 地址需要完整的 HTTPS 网址"}
	}
	return u.JoinPath(path).String(), nil
}

func (s *Server) ferryLogin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Server   string `json:"server"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !readJSON(w, r, &in, 64<<10) {
		return
	}
	s.ferryRememberTyped(in.Server, in.Username)
	// The exits are imported by a job: with one running (a cleanup after this
	// computer was signed out, a new link), signing in now would leave a
	// session without its exits.
	if s.busy() {
		http.Error(w, errJobBusy.Error(), http.StatusConflict)
		return
	}
	reply, err := s.ferrySignIn(r.Context(), in.Server, in.Username, in.Password)
	if err != nil {
		var fe *ferryError
		var full *ferryDeviceLimit
		if errors.As(err, &full) {
			// JSON, unlike the other refusals: the page lists the computers.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "device_limit", "message": full.Error(), "limit": full.Limit, "devices": full.Devices})
			return
		}
		if errors.As(err, &fe) {
			http.Error(w, fe.message, fe.status)
			return
		}
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	// Ferry's own subscription is the exits, not a relay: a 前置订阅 that is
	// Ferry's (same host and port as the subscription it sends) is refused.
	if p, err := managedproxy.Load(s.profile); err == nil && ferryRelayIsFerry(p, reply.SubURL) {
		http.Error(w, errFerryRelayIsFerry.Error(), http.StatusConflict)
		return
	}
	// The subscription link is a credential: like every saved source it stays
	// in the backend (proxy status shows only its host). The exits are
	// imported here as a source of their own, through the applied route.
	input := proxyInput{Name: ferrySourceName, URL: reply.SubURL, Interval: ferryRefreshHours}
	if err := checkProxyInput("import", input); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if _, err := proxyCorePath(); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	s.mu.Lock()
	pauseVersion := s.safety.pauseVersion
	s.mu.Unlock()
	job, err := s.submitJobWithInitiator(requestInitiator(r), "proxy", func() error { return ferryImport(s, input, &pauseVersion) })
	switch {
	case errors.Is(err, errJobsClosed):
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	case errors.Is(err, errJobBusy):
		http.Error(w, err.Error(), http.StatusConflict)
		return
	case err != nil:
		requestError(w, err)
		return
	}
	jsonReply(w, map[string]any{"job": job, "user": reply.User, "source": ferrySourceName, "exits": reply.Exits})
}

// ferryRememberTyped keeps the address and user name of a sign-in before it
// is tried (LastServer, LastUser): what a sane form would send, nothing else.
func (s *Server) ferryRememberTyped(server, username string) {
	server, username = strings.TrimSpace(server), strings.TrimSpace(username)
	if _, err := ferryEndpoint(server, "cage/v1/login"); err != nil || username == "" || utf8.RuneCountInString(username) > 40 {
		return
	}
	if _, err := s.ferryUpdateState(func(state *ferryState) bool {
		if state.LastServer == server && state.LastUser == username {
			return false
		}
		state.LastServer, state.LastUser = server, username
		return true
	}); err != nil {
		diagnostics.Log("warn", "ferry", "Ferry 状态未能保存："+err.Error())
	}
}

const ferryRelaySourceName = managedproxy.RelaySourceName

var errFerryRelayIsFerry = errors.New("前置订阅不能用 Ferry 的订阅链接")

// ferryRelayIsFerry: the relay subscription is served from the host and port
// Ferry sends its own subscription from.
func ferryRelayIsFerry(p managedproxy.Store, subURL string) bool {
	sub, err := url.Parse(subURL)
	if err != nil || sub.Host == "" {
		return false
	}
	for _, src := range p.Sources {
		if !src.IsRelaySubscription() {
			continue
		}
		if relay, err := url.Parse(src.URL); err == nil && strings.EqualFold(relay.Host, sub.Host) {
			return true
		}
	}
	return false
}

// The source the exits are imported as, and how often it is refreshed
// (Ferry answers with Profile-Update-Interval: 12).
const (
	ferrySourceName   = "Ferry"
	ferryRefreshHours = 12
)

// ferrySignIn signs in and remembers the address, the user and their exits.
func (s *Server) ferrySignIn(ctx context.Context, server, username, password string) (ferryLoginReply, error) {
	login, err := ferryEndpoint(server, "cage/v1/login")
	if err != nil {
		return ferryLoginReply{}, err
	}
	username = strings.TrimSpace(username)
	if username == "" || password == "" {
		return ferryLoginReply{}, &ferryError{http.StatusBadRequest, "请填写 Ferry 用户名和密码"}
	}
	client, err := ferryClientFor(s)
	if err != nil {
		return ferryLoginReply{}, &ferryError{http.StatusConflict, err.Error()}
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	state := loadFerryState(s.profile)
	reply, err := ferryPostLogin(ctx, client, login, username, password, state.Session, s.ferryDevice(), ferryDeviceName())
	if err != nil {
		// An answer Cage cannot use still took a place: give it back (best
		// effort; signing in again here gets the same place anyway).
		if reply.Session != "" {
			if logout, e := ferryEndpoint(server, "cage/v1/logout"); e == nil {
				_, _, _ = ferryRequest(ctx, client, logout, reply.Session, []byte("{}"))
			}
		}
		return ferryLoginReply{}, err
	}
	if _, err := s.ferryUpdateState(func(state *ferryState) bool {
		state.Server, state.User, state.Exits = strings.TrimSpace(server), username, reply.Exits
		// A Ferry without sessions answers none: this computer is then not
		// signed in, as before.
		state.Session, state.SessionEnded, state.AccountOff, state.ExitsRev = reply.Session, false, "", ""
		state.MaxDevices, state.Events = max(reply.MaxDevices, 0), reply.State
		// Signed in again after being signed out: the exits are this
		// computer's again and the Ferry source, if still there, is updated
		// in place instead of removed.
		state.Revoked, state.Cleanup, state.Fallback, state.SubscriptionOff = 0, false, "", false
		return true
	}); err != nil {
		diagnostics.Log("warn", "ferry", "Ferry 状态未能保存："+err.Error())
	}
	s.ferryRevokedAt.Store(0) // A page opened from now on has nothing to say.
	s.ferryEventsSync()
	return reply, nil
}

// ferryPostLogin signs in with this computer's ID, its name for the Ferry
// console and its previous session (empty on a first sign-in): Ferry replaces
// that session with a new one, so signing in again does not count the
// computer twice.
func ferryPostLogin(ctx context.Context, client *http.Client, endpoint, username, password, session, device, deviceName string) (ferryLoginReply, error) {
	body, _ := json.Marshal(map[string]string{"username": username, "password": password, "session": session, "device": device, "device_name": deviceName})
	status, raw, err := ferryPost(ctx, client, endpoint, body)
	if err != nil {
		return ferryLoginReply{}, err
	}
	if status == http.StatusConflict {
		var answer struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &answer) == nil && answer.Error == "device_limit" {
			full, err := ferryParseDeviceLimit(raw)
			if err != nil {
				return ferryLoginReply{}, err
			}
			return ferryLoginReply{}, full
		}
	}
	if status != http.StatusOK {
		return ferryLoginReply{}, ferryStatusError(status, raw)
	}
	var reply ferryLoginReply
	if err := json.Unmarshal(raw, &reply); err != nil {
		return ferryLoginReply{}, errors.New("Ferry 的回答无法识别")
	}
	if err := reply.check(); err != nil {
		// Ferry signed the computer in all the same (a place of a limited
		// account): the session goes back with the error, to be signed out.
		return ferryLoginReply{Session: reply.Session}, err
	}
	return reply, nil
}

func (r ferryLoginReply) check() error {
	if !subscriptionURL(r.SubURL) {
		return errors.New("Ferry 返回的订阅链接无效")
	}
	if len(r.Exits) == 0 {
		return &ferryError{http.StatusConflict, "Ferry 账号没有可用出口"}
	}
	if len(r.Exits) > ferryMaxExits {
		return errors.New("Ferry 返回的出口过多")
	}
	for _, exit := range r.Exits {
		if strings.TrimSpace(exit.Name) == "" || len(exit.Name) > 240 || !utf8.ValidString(exit.Name) || exit.Region != "" && !ferryRegionCode.MatchString(exit.Region) {
			return errors.New("Ferry 返回的出口无效")
		}
	}
	return nil
}

// ferryStatusError turns Ferry's {"error":code} into words.
func ferryStatusError(status int, raw []byte) error {
	var answer struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(raw, &answer)
	switch {
	case status == http.StatusUnauthorized || answer.Error == "bad_login":
		return &ferryError{http.StatusUnprocessableEntity, "Ferry 用户名或密码错误"}
	case answer.Error == "disabled":
		return &ferryError{http.StatusForbidden, "Ferry 账号已停用"}
	case answer.Error == "expired":
		return &ferryError{http.StatusForbidden, "Ferry 账号已过期"}
	case answer.Error == "upgrade_required":
		return &ferryError{http.StatusForbidden, "这个 Ferry 账号需要新版 Cage"}
	case answer.Error == "unknown_device":
		return &ferryError{http.StatusNotFound, "这台电脑已不在 Ferry 的登录列表中"}
	case status == http.StatusTooManyRequests:
		return &ferryError{http.StatusTooManyRequests, "Ferry 登录尝试过多，请稍后再试"}
	}
	return fmt.Errorf("Ferry 返回 HTTP %d", status)
}

func ferryPost(ctx context.Context, client *http.Client, endpoint string, body []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil, errors.New("连接 Ferry 超时")
		}
		return 0, nil, errors.New("无法连接 Ferry")
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, ferryMaxReply+1))
	if err != nil || len(raw) > ferryMaxReply {
		return 0, nil, errors.New("Ferry 的回答中断或过大")
	}
	return res.StatusCode, raw, nil
}

func sourceHasNode(src managedproxy.Source, id string) bool {
	for _, n := range src.Nodes {
		if n.ID == id {
			return true
		}
	}
	return false
}

// ferrySourceIndex is where the Ferry source is in p, or -1.
func ferrySourceIndex(p managedproxy.Store, state ferryState) int {
	if state.Source == "" {
		return -1
	}
	for i, src := range p.Sources {
		if src.ID == state.Source {
			return i
		}
	}
	return -1
}

// Everything Cage says to Ferry — the sign-in and the exits' subscription —
// goes through the relay hop alone: the applied route without
// its exit, the way the first run reached Ferry. An exit that stopped working
// (Ferry withdrew it, or the user's own exit) then cannot cut Cage off from
// Ferry and the replacement it offers. A route of one node is used as it is.
func (s *Server) ferryHopClient() (*http.Client, error) {
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		return nil, err
	}
	p, err := managedproxy.Applied(s.profile, cfg.ProxyURL, cfg.ProxyRevision)
	if err != nil {
		return nil, err
	}
	active := func(group string) string {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		return readRelayGroupActive(ctx, s.profile, group)
	}
	if cfg.ProxyURL, err = ferryHopEndpoint(p, cfg.ProxyURL, active); err != nil {
		return nil, err
	}
	e, err := cage.NewEgress(cfg)
	if err != nil {
		return nil, err
	}
	return &http.Client{Transport: &http.Transport{Proxy: nil, DialContext: e.DialContext}, Timeout: 30 * time.Second, CheckRedirect: managedproxy.SubscriptionRedirect}, nil
}

// ferryHopEndpoint is the core endpoint of the route without its exit
// (managedproxy.RelayEndpoint), or the route's own for one node.
func ferryHopEndpoint(p managedproxy.Store, route string, active func(group string) string) (string, error) {
	endpoint, ok, err := p.RelayEndpoint(active)
	if err != nil || !ok {
		return route, err
	}
	return endpoint, nil
}

// ferrySourceClient is the client for the Ferry source: its import and
// updates at a sign-in (viaFerry) and its later updates. host_download
// (the 「通过主机网络更新」 tool) still uses this computer's network.
func (s *Server) ferrySourceClient(action string, p managedproxy.Store, index int, in proxyInput) (*http.Client, bool) {
	if in.HostDownload {
		return nil, false
	}
	known := action == "refresh" && index >= 0 && ferrySourceIndex(p, loadFerryState(s.profile)) == index
	if !in.viaFerry && !known {
		return nil, false
	}
	client, err := s.ferryHopClient()
	if err != nil {
		return nil, false
	}
	return client, true
}

// The Ferry exit in use is probed through its whole route every few minutes.
// After two failed probes in a row the Ferry source is updated at once
// (through the relay, see ferrySourceClient), so an exit Ferry withdrew — the
// user moved to another department, the node disabled — is replaced within
// minutes instead of at the next 12-hour update. Tests replace these.
var (
	ferryWatchEvery = 5 * time.Minute
	ferryWatchRetry = 30 * time.Second
	// While an expired account's exit still works, the subscription is
	// updated at most this often: Ferry may keep sending the old expiry.
	ferryExpiredUpdateEvery = time.Hour
	ferryProbe              = func(ctx context.Context, profile, nodeID string) error {
		_, _, err := measureProxyDelay(ctx, profile, nodeID)
		return err
	}
	ferryCoreReady = func(ctx context.Context, s *Server, p managedproxy.Store) bool {
		cfg, err := loadConfig(s.configPath)
		if err != nil {
			return false
		}
		if _, err := managedproxy.Applied(s.profile, cfg.ProxyURL, cfg.ProxyRevision); err != nil {
			return false
		}
		return managedproxy.Running(ctx, s.profile, p)
	}
	ferryUpdateNow = func(s *Server, sourceID string) bool {
		_, err := s.submitJob("proxy-update", func() error { return s.changeProxy("refresh", proxyInput{ID: sourceID}, nil) })
		return err == nil
	}
)

type ferryWatchState struct {
	mu       sync.Mutex
	next     time.Time
	failures int
	running  bool
	// The last update for an expired account whose exit worked.
	expiredUpdate time.Time
}

// ferryWatchExit starts a probe when one is due. The network monitor calls
// it every round; the probe runs on its own so the round is not held up.
func (s *Server) ferryWatchExit() {
	// The long poll runs while there is a session (from the start, too), and
	// a cleanup a job held up, or one pending since Cage last ran, goes now.
	s.ferryEventsSync()
	s.ferryCleanupIfDue()
	w := &s.ferryWatch
	w.mu.Lock()
	if w.running || time.Now().Before(w.next) {
		w.mu.Unlock()
		return
	}
	w.running = true
	w.mu.Unlock()
	go func() {
		wait := s.ferryWatchOnce()
		w.mu.Lock()
		w.running, w.next = false, time.Now().Add(wait)
		w.mu.Unlock()
	}()
}

// ferryWatchOnce probes the Ferry exit once and says when to probe again.
// After it, a report to Ferry goes out when one is due (ferryReportIfDue).
func (s *Server) ferryWatchOnce() time.Duration {
	defer s.ferryReportIfDue()
	w := &s.ferryWatch
	failed := func(n int) {
		w.mu.Lock()
		w.failures = n
		w.mu.Unlock()
	}
	p, err := managedproxy.Load(s.profile)
	if err != nil {
		return ferryWatchEvery
	}
	state := loadFerryState(s.profile)
	index := ferrySourceIndex(p, state)
	// Signed out of a limited account, or on shared exits Ferry stopped
	// serving: updating the subscription cannot bring them back.
	if index < 0 || !sourceHasNode(p.Sources[index], p.Selected) || state.Cleanup || state.SubscriptionOff {
		failed(0)
		s.ferryNoteExit("", false)
		return ferryWatchEvery
	}
	exitName := ""
	if n, ok := p.Find(p.Selected); ok {
		exitName = n.Name
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if !ferryCoreReady(ctx, s, p) {
		// Look again soon: the core may be about to start.
		failed(0)
		return ferryWatchRetry
	}
	expired := usageExpired(p.Sources[index].Usage, time.Now())
	probeErr := ferryProbe(ctx, s.profile, p.Selected)
	s.ferryNoteExit(exitName, probeErr == nil)
	if probeErr == nil {
		failed(0)
		// Working again after the account expired: renewed. Update the
		// subscription so its expiry, which the card shows, is current.
		// A disabled user whose node has not cut them off yet keeps the old
		// expiry, so this is not repeated every round.
		w.mu.Lock()
		due := time.Since(w.expiredUpdate) >= ferryExpiredUpdateEvery
		w.mu.Unlock()
		if expired && due && !s.busy() && ferryUpdateNow(s, p.Sources[index].ID) {
			w.mu.Lock()
			w.expiredUpdate = time.Now()
			w.mu.Unlock()
		}
		return ferryWatchEvery
	}
	if expired {
		// Ferry still serves the subscription of an expired or disabled user
		// but its nodes refuse them: updating would change nothing.
		failed(0)
		return ferryWatchEvery
	}
	w.mu.Lock()
	w.failures++
	failures := w.failures
	w.mu.Unlock()
	if failures < 2 || s.busy() || !ferryUpdateNow(s, p.Sources[index].ID) {
		return ferryWatchRetry
	}
	failed(0)
	diagnostics.Log("warn", "ferry", "Ferry 出口连不上，已提前更新 Ferry 订阅")
	return ferryWatchEvery
}

// usageExpired says the subscription's user has expired: its
// Subscription-Userinfo expire is past. Ferry gives a disabled user expire=1.
func usageExpired(usage string, now time.Time) bool {
	for _, field := range strings.Split(usage, ";") {
		key, value, ok := strings.Cut(strings.TrimSpace(field), "=")
		if ok && key == "expire" {
			n, err := strconv.ParseInt(value, 10, 64)
			return err == nil && n > 0 && n <= now.Unix()
		}
	}
	return false
}
