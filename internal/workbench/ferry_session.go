package workbench

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/Lee-xeo/Claude-Cage/internal/usererror"
	"github.com/Lee-xeo/Claude-Cage/internal/version"
)

// Ferry sign-in is the employee's identity in Cage, not only a way to fetch
// the exits (user, 2026-11-29). A sign-in with this computer's ID gets a
// session from Ferry; Cage reports to Ferry with it every few minutes, so the
// Ferry console shows the computer online, its Cage version and its exit.
// Ferry ends a session when an administrator signs the computer out, resets
// the employee's password, or after 30 days without a report; the card then
// says 「Ferry 登录已失效」. The exits do not depend on the session (Ferry
// checks only the account: on, not expired, traffic left), so an ended
// session, or Ferry out of reach, never stops the proxy. The Cage password
// is Cage's own and Ferry's is separate (2026-11-30): nothing syncs them.
// Everything goes through the relay hop (ferryClientFor): Ferry cannot be
// reached directly from China.

// ferryDeviceRaw gives the system's machine ID. Tests replace it.
var ferryDeviceRaw = machineID

// ferryDevice is this computer's ID for Ferry: 16 hex digits of a hash of the
// machine ID, the same after reinstalling Cage, from which Ferry cannot read
// the machine ID back. Without a machine ID, a random one kept in ferry.json.
func (s *Server) ferryDevice() string {
	raw := ferryDeviceRaw()
	if raw == "" {
		state, err := s.ferryUpdateState(func(state *ferryState) bool {
			if state.DeviceSeed != "" {
				return false
			}
			seed := make([]byte, 16)
			_, _ = rand.Read(seed)
			state.DeviceSeed = hex.EncodeToString(seed)
			return true
		})
		if err != nil {
			diagnostics.Log("warn", "ferry", "Ferry device ID not saved: "+err.Error())
		}
		raw = "seed:" + state.DeviceSeed
	}
	sum := sha256.Sum256([]byte("cage ferry device\x00" + raw))
	return hex.EncodeToString(sum[:8])
}

// ferryHeartbeatEvery is how often Cage reports to Ferry; Ferry counts a
// computer online for 10 minutes after a report. Tests replace it.
var ferryHeartbeatEvery = 5 * time.Minute

// ferryHeartbeatSlack is how early a watcher round may come and still report.
const ferryHeartbeatSlack = 30 * time.Second

// ferryBeatState is what the next report says about the Ferry exit: the
// exit watcher (ferryWatchOnce) notes each probe here.
type ferryBeatState struct {
	mu      sync.Mutex
	last    time.Time
	exit    string
	ok      bool
	checked time.Time
}

func (s *Server) ferryNoteExit(exit string, ok bool) {
	b := &s.ferryBeat
	b.mu.Lock()
	b.exit, b.ok, b.checked = exit, ok, time.Now()
	b.mu.Unlock()
}

// ferryReportIfDue reports to Ferry when a report is due and there is a
// session. It runs on the exit watcher's goroutine, after its probe. Only a
// report sent counts: without a session or a route (not signed in yet) the
// next round tries again. The watcher's rounds are as long as
// ferryHeartbeatEvery, so a round that comes a few seconds early still
// reports (ferryHeartbeatSlack): Ferry counts a computer online for 10
// minutes after a report, and a skipped round would leave 10 minutes.
// Reaching Ferry is never required to keep using Cage: a report that does
// not get through changes nothing here.
func (s *Server) ferryReportIfDue() {
	b := &s.ferryBeat
	due := func() bool { return time.Since(b.last) >= ferryHeartbeatEvery-ferryHeartbeatSlack }
	b.mu.Lock()
	ready := due()
	b.mu.Unlock()
	if !ready {
		return
	}
	state := loadFerryState(s.profile)
	if state.Session == "" || state.Server == "" {
		return
	}
	endpoint, err := ferryEndpoint(state.Server, "cage/v1/heartbeat")
	if err != nil {
		return
	}
	client, err := ferryClientFor(s)
	if err != nil {
		return // No route yet: nothing reaches Ferry.
	}
	b.mu.Lock()
	if !due() {
		b.mu.Unlock()
		return // Another report went out meanwhile.
	}
	b.last = time.Now()
	exit, ok, checked := b.exit, b.ok, b.checked
	b.mu.Unlock()
	sent := state.Session
	checkedAt := int64(0)
	if !checked.IsZero() {
		checkedAt = checked.Unix()
	}
	body, _ := json.Marshal(map[string]any{"version": version.CurrentBuild().Version, "exit": exit, "exit_ok": ok, "checked_at": checkedAt})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	status, raw, err := ferryRequest(ctx, client, endpoint, state.Session, body)
	if err != nil {
		return // Offline through the relay: Ferry shows the computer offline.
	}
	var answer ferryReport
	_ = json.Unmarshal(raw, &answer)
	accountOff := status == http.StatusForbidden && (answer.Error == "disabled" || answer.Error == "expired")
	if status != http.StatusOK && status != http.StatusUnauthorized && !accountOff {
		diagnostics.Log("warn", "ferry", fmt.Sprintf("Ferry heartbeat: HTTP %d", status))
		return
	}
	// The answer is about the session this report used. A sign-in or a
	// sign-out while it was on its way replaced that session, and Ferry ends
	// the old session at a new sign-in of the same computer: its 401 must
	// not end the new one (ferryTakeReport). 401 revoked: this computer was
	// signed out of a limited account (ferryRevoked).
	s.ferryTakeReport(sent, status, answer, false)
}

// ferryLogout is POST /api/ferry/logout: Ferry ends this computer's session,
// and Cage forgets it. Without a limit of computers the exits are the
// account's and stay, with the route; the sign-out is best effort (an
// offline computer's session ends after 30 days anyway). With a limit Ferry
// stops this computer's exits and frees its place, so Cage cleans up as
// when signed out from elsewhere (ferryRevoked), and only once Ferry has
// answered: a sign-out that did not reach Ferry would leave the place taken
// and the exits working, with nothing here to show for them.
func (s *Server) ferryLogout(w http.ResponseWriter, r *http.Request) {
	state := loadFerryState(s.profile)
	limited := state.MaxDevices > 0 && state.Session != ""
	reached := false
	// The long poll stops first: Ferry wakes it with the session's end at
	// once, and that news is this very sign-out.
	s.ferryEventsStop()
	if state.Session != "" && state.Server != "" {
		if endpoint, err := ferryEndpoint(state.Server, "cage/v1/logout"); err == nil {
			if client, err := ferryClientFor(s); err == nil {
				ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
				status, _, err := ferryRequest(ctx, client, endpoint, state.Session, []byte("{}"))
				cancel()
				// Ferry answers 200, or 401 for a session it ended already.
				reached = err == nil && (status == http.StatusOK || status == http.StatusUnauthorized)
			}
		}
	}
	if limited {
		if !reached {
			s.ferryEventsSync() // Still signed in: listening again.
			http.Error(w, "无法连接 Ferry，未退出", http.StatusBadGateway)
			return
		}
		s.ferryRevokedAs(state.Session, false, true)
		s.ferryStatus(w, r)
		return
	}
	if _, err := s.ferryUpdateState(func(st *ferryState) bool {
		// Signed in again meanwhile: that session stays. One a report heard
		// had ended (this sign-out) is signed out as well, not 「失效」.
		if st.Session != state.Session && st.Session != "" {
			return false
		}
		st.Session, st.SessionEnded, st.AccountOff, st.Events = "", false, "", ""
		return true
	}); err != nil {
		requestError(w, err)
		return
	}
	s.ferryEventsSync()
	s.ferryStatus(w, r)
}

// ferryFailureTools: a failure of the route itself (usererror.Failure.Route:
// the exit probe, the terminal channel) while the route ends at a Ferry exit
// is first offered 「恢复 Ferry 代理链」, which tries the relay and exit
// pairs already imported (a VLESS exit behind an airport relay fails REALITY
// authentication while its Shadowsocks exit works, 2026-11-29). Reapplying the
// same chain would not help, so the suggestion says so. Other failures (a
// subscription, an install download, the IP rule) keep their own advice.
func (s *Server) ferryFailureTools(f *usererror.Failure) {
	if !f.Route || f.Level == usererror.LevelInfo || slices.Contains(f.Tools, usererror.ToolFerryRestore) || !s.ferryRouteInUse() {
		return
	}
	f.Next = "恢复 Ferry 代理链"
	f.Tools = append([]string{usererror.ToolFerryRestore}, f.Tools...)
}

// ferryRouteInUse: the selected exit is one of the Ferry source's nodes, and
// Ferry still lets this computer use them: not after it was signed out of a
// limited account (ferryRevoked), nor on shared exits Ferry no longer serves,
// nor while the account is disabled or expired (Ferry's report, or the
// subscription's expiry): no relay and exit pair works then, and the card
// says why (ferry-import.jsx canRestore leaves these out the same way).
func (s *Server) ferryRouteInUse() bool {
	p, err := managedproxy.Load(s.profile)
	if err != nil {
		return false
	}
	state := loadFerryState(s.profile)
	if state.Cleanup || state.SubscriptionOff || state.AccountOff != "" {
		return false
	}
	index := ferrySourceIndex(p, state)
	return index >= 0 && sourceHasNode(p.Sources[index], p.Selected) && !usageExpired(p.Sources[index].Usage, time.Now())
}

// ferryExitState is the exit watcher's last probe for the card: true or
// false within the last 15 minutes, else nil (not known). A probe of another
// exit says nothing about the one in use: after a restore moved the route to
// another exit, the old exit's failure must not show until the watcher has
// probed the new one.
func (s *Server) ferryExitState() any {
	b := &s.ferryBeat
	b.mu.Lock()
	exit, ok, checked := b.exit, b.ok, b.checked
	b.mu.Unlock()
	if checked.IsZero() || time.Since(checked) > 15*time.Minute || exit == "" || exit != s.ferryExitInUse() {
		return nil
	}
	return ok
}

// ferryExitInUse is the name of the selected exit when it is the Ferry
// source's, else "".
func (s *Server) ferryExitInUse() string {
	p, err := managedproxy.Load(s.profile)
	if err != nil {
		return ""
	}
	index := ferrySourceIndex(p, loadFerryState(s.profile))
	if index < 0 || !sourceHasNode(p.Sources[index], p.Selected) {
		return ""
	}
	if n, ok := p.Find(p.Selected); ok {
		return n.Name
	}
	return ""
}

// ferryRequest posts body with the session as a Bearer token.
func ferryRequest(ctx context.Context, client *http.Client, endpoint, session string, body []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if session != "" {
		req.Header.Set("Authorization", "Bearer "+session)
	}
	res, err := client.Do(req)
	if err != nil {
		return 0, nil, errors.New("无法连接 Ferry")
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, ferryMaxReply+1))
	if err != nil || len(raw) > ferryMaxReply {
		return 0, nil, errors.New("Ferry 的回答中断或过大")
	}
	return res.StatusCode, raw, nil
}
