package workbench

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
)

// While this computer has a Ferry session, Cage keeps a long poll open to
// Ferry (GET /cage/v1/events?state=…, through the relay hop like everything
// else): Ferry holds it up to 50 seconds and answers at once when anything of
// the account changes, so a computer signed out from elsewhere stops within
// seconds (ferryRevoked), and a new subscription link (an administrator set
// or lifted the limit of computers, or reset the link) or new exits are taken
// right away. The long poll is not a report: the heartbeat still says the
// computer is online. When it breaks, it is opened again after a few
// seconds; Cage keeps working without it.

// ferryReport is Ferry's answer to a heartbeat or a long poll.
type ferryReport struct {
	Error      string `json:"error"`
	ExitsRev   string `json:"exits_rev"`
	SubURL     string `json:"sub_url"`
	MaxDevices *int   `json:"max_devices"`
	State      string `json:"state"`
}

// ferryTakeReport applies Ferry's answer about the session sent; false when
// that session is not this computer's any more (a sign-in or a sign-out
// replaced it while the answer was on its way, or this answer ended it).
// events: the answer is the long poll's, whose state it keeps.
func (s *Server) ferryTakeReport(sent string, status int, answer ferryReport, events bool) bool {
	// Signed out from elsewhere. Without a limit of computers the exits are
	// the account's and keep working (Ferry ends the session only): that is
	// an ended session, as before limits.
	if status == http.StatusUnauthorized && answer.Error == "revoked" && loadFerryState(s.profile).MaxDevices > 0 {
		s.ferryRevoked(sent, true)
		return false
	}
	accountOff := status == http.StatusForbidden && (answer.Error == "disabled" || answer.Error == "expired")
	if status != http.StatusOK && status != http.StatusUnauthorized && !accountOff {
		return true
	}
	changed, current := false, true
	state, err := s.ferryUpdateState(func(state *ferryState) bool {
		if state.Session != sent {
			current = false
			return false
		}
		switch {
		case status == http.StatusOK:
			changed = state.ExitsRev != "" && answer.ExitsRev != "" && answer.ExitsRev != state.ExitsRev
			state.ExitsRev, state.AccountOff, state.SessionEnded = answer.ExitsRev, "", false
			if answer.MaxDevices != nil {
				state.MaxDevices = max(*answer.MaxDevices, 0)
			}
			if events && answer.State != "" {
				state.Events = answer.State
			}
		case status == http.StatusUnauthorized:
			// session_ended: signed in no more, but the exits stay: a limited
			// account keeps this computer's place and exits too (Ferry).
			state.Session, state.SessionEnded, state.Events = "", true, ""
		case state.AccountOff == answer.Error:
			return false
		default:
			state.AccountOff = answer.Error
		}
		return true
	})
	if err != nil {
		diagnostics.Log("warn", "ferry", "Ferry 状态未能保存："+err.Error())
	}
	if !current {
		return false
	}
	if status == http.StatusUnauthorized {
		diagnostics.Log("warn", "ferry", "Ferry session ended")
		s.ferryEventsSync()
		return false
	}
	if status != http.StatusOK {
		return true
	}
	// A new subscription link is taken in place (it downloads the exits too);
	// else new exits (an administrator added, renamed or removed one) update
	// the Ferry source now instead of at its 12-hour update.
	if s.ferryFollowSubURL(state, answer.SubURL) {
		return true
	}
	if changed {
		if p, err := managedproxy.Load(s.profile); err == nil {
			if index := ferrySourceIndex(p, state); index >= 0 && !s.busy() {
				ferryUpdateNow(s, p.Sources[index].ID)
			}
		}
	}
	return true
}

// ferryFollowSubURL puts a new subscription link from Ferry on the Ferry
// source, in place (its nodes, and so the route, stay), and updates it
// through the relay. False when the link is the same, not one, there is no
// Ferry source, or a job runs (the next answer tries again). The link is a
// credential: it is never logged.
func (s *Server) ferryFollowSubURL(state ferryState, sub string) bool {
	if sub == "" || !subscriptionURL(sub) {
		return false
	}
	p, err := managedproxy.Load(s.profile)
	if err != nil {
		return false
	}
	index := ferrySourceIndex(p, state)
	if index < 0 || p.Sources[index].URL == "" || p.Sources[index].URL == sub || s.busy() {
		return false
	}
	if !ferrySubURLUpdate(s, p.Sources[index], sub) {
		return false
	}
	diagnostics.Log("info", "ferry", "Ferry 的订阅链接已更换，已原地更新 Ferry 来源")
	return true
}

// ferrySubURLUpdate starts the job that puts the link on the source and
// updates it. Tests replace it.
var ferrySubURLUpdate = func(s *Server, src managedproxy.Source, sub string) bool {
	_, err := s.submitJob("proxy-update", func() error {
		if err := s.changeProxy("edit", proxyInput{ID: src.ID, Name: src.Name, URL: sub, Interval: src.Interval}, nil); err != nil {
			return err
		}
		return s.changeProxy("refresh", proxyInput{ID: src.ID, viaFerry: true}, nil)
	})
	return err == nil
}

// ferryEventsState is the long poll running, for the session it runs for.
type ferryEventsState struct {
	mu      sync.Mutex
	session string
	cancel  context.CancelFunc
}

// How long a long poll may take (Ferry holds it 50 seconds), how soon one
// that broke is opened again (doubling up to ferryEventsRetryMax), and how
// long to wait on a Ferry without long polls. Tests replace them.
var (
	ferryEventsHold        = 75 * time.Second
	ferryEventsRetry       = 5 * time.Second
	ferryEventsRetryMax    = time.Minute
	ferryEventsUnsupported = 10 * time.Minute
	ferryEventsAccountOff  = time.Minute
)

// ferryEventsSync starts the long poll for this computer's session, stops it
// when there is none, and restarts it for a new one. The sign-in, the
// sign-out, an ended session and the network monitor's rounds call it.
func (s *Server) ferryEventsSync() {
	state := loadFerryState(s.profile)
	want := ""
	if state.Server != "" {
		want = state.Session
	}
	e := &s.ferryEvents
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.session == want && (want == "") == (e.cancel == nil) {
		return
	}
	if e.cancel != nil {
		e.cancel()
		e.cancel = nil
	}
	e.session = want
	if want == "" {
		return
	}
	ctx, cancel := context.WithCancel(s.lifetimeContext())
	e.cancel = cancel
	go s.ferryListen(ctx, want)
}

// ferryEventsStop stops the long poll; the next ferryEventsSync starts it
// again while there is a session.
func (s *Server) ferryEventsStop() {
	e := &s.ferryEvents
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cancel != nil {
		e.cancel()
		e.cancel = nil
	}
	e.session = ""
}

// ferryListen polls until the session changes or Cage closes.
func (s *Server) ferryListen(ctx context.Context, session string) {
	failures := 0
	for ctx.Err() == nil {
		state := loadFerryState(s.profile)
		if state.Session != session || state.Server == "" {
			return
		}
		wait, stop := s.ferryListenOnce(ctx, state)
		if stop {
			return
		}
		if wait < 0 {
			wait = ferryEventsRetry << min(failures, 6)
			wait = min(wait, ferryEventsRetryMax)
			failures++
		} else {
			failures = 0
		}
		if wait == 0 {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// ferryListenOnce is one long poll: how long to wait before the next (-1:
// it broke, back off), or stop when the session is no longer this computer's.
func (s *Server) ferryListenOnce(ctx context.Context, state ferryState) (time.Duration, bool) {
	endpoint, err := ferryEndpoint(state.Server, "cage/v1/events")
	if err != nil {
		return 0, true
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return 0, true
	}
	if state.Events != "" {
		u.RawQuery = url.Values{"state": {state.Events}}.Encode()
	}
	base, err := ferryClientFor(s)
	if err != nil {
		return -1, false // No route yet.
	}
	client := *base
	client.Timeout = ferryEventsHold
	ctx, cancel := context.WithTimeout(ctx, ferryEventsHold)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return 0, true
	}
	req.Header.Set("Authorization", "Bearer "+state.Session)
	started := time.Now()
	res, err := client.Do(req)
	if err != nil {
		return -1, false
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, ferryMaxReply+1))
	if err != nil || len(raw) > ferryMaxReply {
		return -1, false
	}
	var answer ferryReport
	_ = json.Unmarshal(raw, &answer)
	switch res.StatusCode {
	case http.StatusOK:
		if !s.ferryTakeReport(state.Session, res.StatusCode, answer, true) {
			return 0, true
		}
		// Nothing new, yet at once: not faster than every few seconds.
		if answer.State == state.Events && time.Since(started) < time.Second {
			return ferryEventsRetry, false
		}
		return 0, false
	case http.StatusUnauthorized:
		s.ferryTakeReport(state.Session, res.StatusCode, answer, true)
		return 0, true
	case http.StatusForbidden:
		if !s.ferryTakeReport(state.Session, res.StatusCode, answer, true) {
			return 0, true
		}
		return ferryEventsAccountOff, false
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		return ferryEventsUnsupported, false // A Ferry from before long polls.
	}
	return -1, false
}
