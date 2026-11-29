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

	"github.com/sylvinus/agent-vm/internal/diagnostics"
	"github.com/sylvinus/agent-vm/internal/managedproxy"
	"github.com/sylvinus/agent-vm/internal/usererror"
	"github.com/sylvinus/agent-vm/internal/version"
)

// Ferry sign-in is the employee's identity in Cage, not only a way to fetch
// the exits (user, 2026-11-29). A sign-in with this computer's ID gets a
// session from Ferry; Cage reports to Ferry with it every few minutes, so the
// Ferry console shows the computer online, its Cage version and its exit.
// Ferry ends a session when an administrator signs the computer out, resets
// the employee's password, or after 30 days without a report; the card then
// says 「Ferry 登录已失效」. Everything goes through the relay hop
// (ferryClientFor): Ferry cannot be reached directly from China.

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
	var answer struct {
		Error    string `json:"error"`
		ExitsRev string `json:"exits_rev"`
	}
	_ = json.Unmarshal(raw, &answer)
	accountOff := status == http.StatusForbidden && (answer.Error == "disabled" || answer.Error == "expired")
	if status != http.StatusOK && status != http.StatusUnauthorized && !accountOff {
		diagnostics.Log("warn", "ferry", fmt.Sprintf("Ferry heartbeat: HTTP %d", status))
		return
	}
	// The answer is about the session this report used. A sign-in or a
	// sign-out while it was on its way replaced that session, and Ferry ends
	// the old session at a new sign-in of the same computer: its 401 must
	// not end the new one.
	changed, current := false, true
	state, err = s.ferryUpdateState(func(state *ferryState) bool {
		if state.Session != sent {
			current = false
			return false
		}
		switch {
		case status == http.StatusOK:
			changed = state.ExitsRev != "" && answer.ExitsRev != "" && answer.ExitsRev != state.ExitsRev
			state.ExitsRev, state.AccountOff, state.SessionEnded = answer.ExitsRev, "", false
		case status == http.StatusUnauthorized:
			state.Session, state.SessionEnded = "", true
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
		return
	}
	if status == http.StatusUnauthorized {
		diagnostics.Log("warn", "ferry", "Ferry session ended")
	}
	// Ferry's exits changed (an administrator added, renamed or removed
	// one): update the Ferry source now instead of at its 12-hour update.
	if changed {
		if p, err := managedproxy.Load(s.profile); err == nil {
			if index := ferrySourceIndex(p, state); index >= 0 && !s.busy() {
				ferryUpdateNow(s, p.Sources[index].ID)
			}
		}
	}
}

// ferryLogout is POST /api/ferry/logout: Ferry ends this computer's session
// (best effort: an offline computer's session ends after 30 days anyway), and
// Cage forgets it. The exits and the route stay as they are.
func (s *Server) ferryLogout(w http.ResponseWriter, r *http.Request) {
	state := loadFerryState(s.profile)
	if state.Session != "" && state.Server != "" {
		if endpoint, err := ferryEndpoint(state.Server, "cage/v1/logout"); err == nil {
			if client, err := ferryClientFor(s); err == nil {
				ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
				_, _, _ = ferryRequest(ctx, client, endpoint, state.Session, []byte("{}"))
				cancel()
			}
		}
	}
	if _, err := s.ferryUpdateState(func(st *ferryState) bool {
		if st.Session != state.Session {
			return false // Signed in again meanwhile: that session stays.
		}
		st.Session, st.SessionEnded, st.AccountOff = "", false, ""
		return true
	}); err != nil {
		requestError(w, err)
		return
	}
	s.ferryStatus(w, r)
}

// ferryChangePassword changes the employee's password in Ferry first when
// this computer is signed in to Ferry, so the Ferry console always shows the
// password the employee uses in Cage. Keeping the session keeps this
// computer signed in; Ferry ends the employee's other computers. Offline,
// the password is not changed.
func (s *Server) ferryChangePassword(ctx context.Context, oldPassword, newPassword string) error {
	state := loadFerryState(s.profile)
	if state.Session == "" || state.Server == "" || state.User == "" {
		return nil
	}
	endpoint, err := ferryEndpoint(state.Server, "cage/v1/password")
	if err != nil {
		return err
	}
	client, err := ferryClientFor(s)
	if err != nil {
		return errFerryPasswordOffline
	}
	body, _ := json.Marshal(map[string]string{"username": state.User, "password": oldPassword, "new_password": newPassword})
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	status, raw, err := ferryRequest(ctx, client, endpoint, state.Session, body)
	if err != nil {
		return errFerryPasswordOffline
	}
	if status == http.StatusOK {
		return nil
	}
	var answer struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(raw, &answer)
	switch {
	case answer.Error == "bad_user_password":
		return errors.New("新密码不符合 Ferry 的要求，需要至少 8 个字符")
	case status == http.StatusUnauthorized:
		return errors.New("Ferry 不接受当前密码，Cage 密码和 Ferry 密码不一致")
	case answer.Error == "disabled":
		return errors.New("Ferry 账号已停用，暂时不能修改密码")
	case answer.Error == "expired":
		return errors.New("Ferry 账号已过期，暂时不能修改密码")
	case status == http.StatusTooManyRequests:
		return errors.New("Ferry 尝试次数过多，请稍后再试")
	case status == http.StatusConflict:
		return errors.New("Ferry 密码已被管理员修改，请先重新登录 Ferry")
	}
	return ferryStatusError(status, raw)
}

var errFerryPasswordOffline = errors.New("连不上 Ferry，暂时不能修改密码")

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

// ferryRouteInUse: the selected exit is one of the Ferry source's nodes.
func (s *Server) ferryRouteInUse() bool {
	p, err := managedproxy.Load(s.profile)
	if err != nil {
		return false
	}
	index := ferrySourceIndex(p, loadFerryState(s.profile))
	return index >= 0 && sourceHasNode(p.Sources[index], p.Selected)
}

// ferryExitState is the exit watcher's last probe for the card: true or
// false within the last 15 minutes, else nil (not known).
func (s *Server) ferryExitState() any {
	b := &s.ferryBeat
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.checked.IsZero() || time.Since(b.checked) > 15*time.Minute || b.exit == "" {
		return nil
	}
	return b.ok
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
