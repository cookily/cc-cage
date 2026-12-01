package workbench

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/Lee-xeo/Claude-Cage/internal/usererror"
)

const sameNodes = `proxies: [{name: qa, type: socks5, server: 192.0.2.1, port: 1}]`

// refreshRecheck is a server whose subscription's nodes did not change, and
// what an update of it did: the core starts and the full checks it ran.
type refreshRecheck struct {
	*Server
	gate           *cage.EgressGate
	starts, checks *int
	running        bool
	check          func() error
}

func newRefreshRecheck(t *testing.T) *refreshRecheck {
	t.Helper()
	s, gate, starts, busy := quietRefreshServer(t, sameNodes)
	checks := 0
	r := &refreshRecheck{Server: s, gate: gate, starts: starts, checks: &checks, running: true}
	proxyCoreRunning = func(context.Context, string, managedproxy.Store) bool { return r.running }
	*busy = false
	r.check = func() error { return errors.New("出口检测失败") }
	check := safetyCheckAfterUpdate
	t.Cleanup(func() { safetyCheckAfterUpdate = check })
	safetyCheckAfterUpdate = func(*Server) error {
		checks++
		return r.check()
	}
	return r
}

// passes is a full check that opens the network, as the real one does.
func (r *refreshRecheck) passes(t *testing.T) func() error {
	return func() error {
		r.publishGate(reopenGate(t, r.gate))
		return nil
	}
}

func (r *refreshRecheck) close(t *testing.T) {
	t.Helper()
	if err := r.revokeNetworkNow("测试：出口检测失败", false); err != nil {
		t.Fatal(err)
	}
}

func (r *refreshRecheck) pause(t *testing.T) {
	t.Helper()
	if err := r.pauseNetworkNow("用户暂停外网"); err != nil {
		t.Fatal(err)
	}
}

// update is an update of the source the user started: by hand, or by
// signing in to Ferry again (ferry.json then names the source).
func (r *refreshRecheck) update(t *testing.T, ferry bool) error {
	t.Helper()
	p, err := managedproxy.Load(r.profile)
	if err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	version := r.safety.pauseVersion
	r.mu.Unlock()
	r.op.Lock()
	defer r.op.Unlock()
	if ferry {
		if err := saveFerryState(r.profile, ferryState{Source: p.Sources[0].ID}); err != nil {
			t.Fatal(err)
		}
		return r.ferrySaveExits(proxyInput{Name: ferrySourceName, URL: p.Sources[0].URL}, &version)
	}
	return r.changeProxy("refresh", proxyInput{ID: p.Sources[0].ID}, &version)
}

func (r *refreshRecheck) saved(t *testing.T) {
	t.Helper()
	p, err := managedproxy.Load(r.profile)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(p.Sources[0].Updated) > time.Minute {
		t.Fatalf("the update was not saved: %v", p.Sources[0].Updated)
	}
}

func eachUserUpdate(t *testing.T, run func(t *testing.T, ferry bool)) {
	t.Run("by hand", func(t *testing.T) { run(t, false) })
	t.Run("Ferry sign-in", func(t *testing.T) { run(t, true) })
}

// The core runs, but a failed check closed the network: an update the user
// started runs the full check again, and only that opens the network.
func TestUserUpdateRechecksAClosedNetwork(t *testing.T) {
	eachUserUpdate(t, func(t *testing.T, ferry bool) {
		r := newRefreshRecheck(t)
		r.close(t)
		passes := r.passes(t)
		r.check = func() error {
			if r.gate.Status().Mode == cage.GateOpen {
				t.Error("the network opened before the full check")
			}
			return passes()
		}
		if err := r.update(t, ferry); err != nil {
			t.Fatal(err)
		}
		if *r.checks != 1 || *r.starts != 0 || r.gate.Status().Mode != cage.GateOpen {
			t.Fatalf("%d full checks, %d core starts, network %s", *r.checks, *r.starts, r.gate.Status().Mode)
		}
		r.saved(t)
	})
}

func TestUserUpdateKeepsTheNetworkClosedWhenTheCheckFails(t *testing.T) {
	r := newRefreshRecheck(t)
	r.close(t)
	err := r.update(t, false)
	if err == nil || !strings.Contains(err.Error(), "代理节点已保存，外网尚未恢复") || !strings.Contains(err.Error(), "出口检测失败") {
		t.Fatal("the failed check was not reported with the saved update:", err)
	}
	if *r.checks != 1 || *r.starts != 0 || r.gate.Status().Mode != cage.GateClosed {
		t.Fatalf("%d full checks, %d core starts, network %s", *r.checks, *r.starts, r.gate.Status().Mode)
	}
	r.saved(t)

	// A failure that names its cause says the check failed, not the update.
	shared := usererror.Because("原因是出口不在允许的地区", "换一个节点", nil)
	r.check = func() error { return shared }
	err = proxyActionFailure("refresh", r.update(t, false))
	if f, ok := usererror.AsFailure(err); !ok || f.Lead != "联网检查未通过" || shared.Lead != "" {
		t.Fatalf("unexpected failure: %v (the check's own: %+v)", err, shared)
	}
}

// Whichever step fails after the update was saved, its job says it was, as
// the interface needs to show the new content.
func TestFailedUserRecheckStillSaysTheUpdateIsSaved(t *testing.T) {
	for name, prepare := range map[string]func(t *testing.T, r *refreshRecheck){
		"check failed": func(*testing.T, *refreshRecheck) {},
		"gate unreachable": func(t *testing.T, r *refreshRecheck) {
			if err := os.Remove(filepath.Join(r.instanceDir(), "cage-gate.json")); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRefreshRecheck(t)
			r.close(t)
			prepare(t, r)
			p, err := managedproxy.Load(r.profile)
			if err != nil {
				t.Fatal(err)
			}
			version := r.safety.pauseVersion
			if _, err := r.submitJob("proxy", func() error {
				return r.changeProxy("refresh", proxyInput{ID: p.Sources[0].ID}, &version)
			}); err != nil {
				t.Fatal(err)
			}
			r.jobs.workers.Wait()
			if job := r.jobs.snapshot(); !job.SettingsSaved || !strings.Contains(job.Error, "代理节点已保存") || *r.starts != 0 {
				t.Fatalf("job %+v, %d core starts", job, *r.starts)
			}
			r.saved(t)
		})
	}
}

// An open network, and every connection through it, stays as it is: no check
// and no restart, even while the core is too slow to answer.
func TestUserUpdateLeavesAnOpenNetworkAlone(t *testing.T) {
	limits := proxyCoreAnswerLimits
	t.Cleanup(func() { proxyCoreAnswerLimits = limits })
	for _, answers := range []bool{true, false} {
		r := newRefreshRecheck(t)
		if !answers {
			proxyCoreAnswerLimits = []time.Duration{time.Millisecond, time.Millisecond}
			proxyCoreRunning = func(ctx context.Context, _ string, _ managedproxy.Store) bool {
				<-ctx.Done()
				return false
			}
			proxyCarriesConnections = func(context.Context, string) bool { return true }
		}
		before := r.gate.Status()
		if err := r.update(t, false); err != nil {
			t.Fatal(err)
		}
		if after := r.gate.Status(); *r.checks != 0 || *r.starts != 0 || after.Mode != cage.GateOpen || after.Epoch != before.Epoch {
			t.Fatalf("core answers = %v: %d full checks, %d core starts, network %+v", answers, *r.checks, *r.starts, after)
		}
		r.saved(t)
	}
}

// A busy computer can miss the quick check; the core still runs.
func TestSlowCoreIsNotRestartedForAnUnchangedUpdate(t *testing.T) {
	limits := proxyCoreAnswerLimits
	t.Cleanup(func() { proxyCoreAnswerLimits = limits })
	proxyCoreAnswerLimits = []time.Duration{time.Millisecond, time.Minute}
	r := newRefreshRecheck(t)
	calls := 0
	proxyCoreRunning = func(ctx context.Context, _ string, _ managedproxy.Store) bool {
		if calls++; calls == 1 {
			<-ctx.Done()
			return false
		}
		return true
	}
	if err := r.update(t, false); err != nil || *r.starts != 0 || calls != 2 {
		t.Fatalf("err=%v, %d core starts, %d checks of the core", err, *r.starts, calls)
	}
}

// A core that stopped is started again for the user, with the ordinary apply
// and its full check (which cannot pass here: no environment answers).
func TestUserUpdateStartsAStoppedCore(t *testing.T) {
	eachUserUpdate(t, func(t *testing.T, ferry bool) {
		r := newRefreshRecheck(t)
		r.close(t)
		r.running = false
		if err := r.update(t, ferry); err == nil {
			t.Fatal("the full check of the apply did not run")
		}
		if *r.starts != 1 || *r.checks != 0 || r.gate.Status().Mode != cage.GateClosed {
			t.Fatalf("%d core starts, %d separate checks, network %s", *r.starts, *r.checks, r.gate.Status().Mode)
		}
		r.saved(t)
	})
}

// A pause stays, whether it was made before the update, during the download or
// during the check, and whatever the update has to do.
func TestUserUpdateNeverEndsAPause(t *testing.T) {
	for _, tc := range []struct {
		name           string
		prepare        func(t *testing.T, r *refreshRecheck)
		starts, checks int
	}{
		{"core runs", func(t *testing.T, r *refreshRecheck) { r.pause(t) }, 0, 0},
		{"core stopped", func(t *testing.T, r *refreshRecheck) {
			r.pause(t)
			r.running = false
		}, 1, 0},
		{"nodes changed", func(t *testing.T, r *refreshRecheck) {
			r.pause(t)
			fetchProxySource = func(context.Context, *http.Client, string) ([]byte, string, error) {
				return []byte(spareNodeAdded), "", nil
			}
		}, 1, 0},
		{"paused during the download", func(t *testing.T, r *refreshRecheck) {
			r.close(t)
			fetchProxySource = func(context.Context, *http.Client, string) ([]byte, string, error) {
				r.pause(t)
				return []byte(sameNodes), "", nil
			}
		}, 0, 0},
		{"paused during the check", func(t *testing.T, r *refreshRecheck) {
			r.close(t)
			r.check = func() error {
				if err := r.gate.BeginCheck(); err != nil {
					return err
				}
				r.pause(t)
				return context.Canceled // the real check's answer to a pause
			}
		}, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachUserUpdate(t, func(t *testing.T, ferry bool) {
				r := newRefreshRecheck(t)
				tc.prepare(t, r)
				if err := r.update(t, ferry); err != nil {
					t.Fatal("a paused network failed the update:", err)
				}
				if *r.starts != tc.starts || *r.checks != tc.checks {
					t.Fatalf("%d core starts, %d full checks", *r.starts, *r.checks)
				}
				reloaded := &Server{profile: r.profile}
				if err := reloaded.restoreNetworkIntent(); err != nil {
					t.Fatal(err)
				}
				if !r.networkPaused || !reloaded.networkPaused || r.gate.Status().Mode != cage.GateClosed {
					t.Fatalf("the pause ended: paused=%v saved=%v network=%s", r.networkPaused, reloaded.networkPaused, r.gate.Status().Mode)
				}
				r.saved(t)
			})
		})
	}
}

// The user's check is also the attempt of the recheck scheduled for this
// closure. When it fails, the next attempt is still due.
func TestFailedUserRecheckKeepsTheScheduledRecovery(t *testing.T) {
	r := newRefreshRecheck(t)
	r.close(t)
	r.scheduleNetworkRecovery(r.gate.Status())
	if r.recovery.RunID == "" {
		t.Fatal("no recovery was scheduled")
	}
	r.check = func() error {
		if err := r.gate.BeginCheck(); err != nil {
			return err
		}
		r.gate.Close("出口检测失败")
		r.publishGate(r.gate.Status())
		return errors.New("出口检测失败")
	}
	if err := r.update(t, false); err == nil {
		t.Fatal("the failed check was not reported")
	}
	if now := r.gate.Status(); r.recovery.Epoch != now.Epoch || r.recovery.Attempts != 1 || now.Mode != cage.GateClosed {
		t.Fatalf("the scheduled recovery was lost: %+v, gate epoch %d", r.recovery, now.Epoch)
	}
	// A closure that is never rechecked by itself (a forbidden exit, say)
	// is not afterwards either.
	r = newRefreshRecheck(t)
	r.close(t)
	if err := r.update(t, false); err == nil || r.recovery.RunID != "" {
		t.Fatalf("err=%v, recovery=%+v", err, r.recovery)
	}
}

// The recovery of a lost uplink binds the core to the new one first.
func TestUserUpdateLeavesALostUplinkToItsRecovery(t *testing.T) {
	r := newRefreshRecheck(t)
	r.close(t)
	r.proxyNetworkLost = true
	if err := r.update(t, false); err != nil || *r.checks != 0 || *r.starts != 0 || !r.proxyNetworkLost {
		t.Fatalf("err=%v, %d full checks, %d core starts", err, *r.checks, *r.starts)
	}
}

// An apply that saved its node but could not tell the gate leaves a gate that
// refuses every check.
func TestUserUpdateTellsTheGateTheAppliedNode(t *testing.T) {
	r := newRefreshRecheck(t)
	r.close(t)
	p, err := managedproxy.Load(r.profile)
	if err != nil {
		t.Fatal(err)
	}
	p.Revision = "applied-since"
	if err := p.Save(r.profile); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(r.configPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ProxyRevision = p.Revision
	if err := writePrivate(r.configPath, cfg); err != nil {
		t.Fatal(err)
	}
	r.check = r.passes(t)
	if err := r.update(t, false); err != nil {
		t.Fatal(err)
	}
	if now := r.gate.Status(); now.Mode != cage.GateOpen || now.Configuration != cfg.Fingerprint() || *r.starts != 0 {
		t.Fatalf("%d core starts, network %+v", *r.starts, now)
	}
}

// Cage's own updates never check the network, and start a core only when
// nothing stopped it on purpose.
func TestScheduledUpdateStartsOnlyACoreThatIsWanted(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T, r *refreshRecheck)
		starts  int
	}{
		{"core runs, network closed", func(t *testing.T, r *refreshRecheck) { r.close(t) }, 0},
		{"core stopped by itself", func(t *testing.T, r *refreshRecheck) { r.running = false }, 1},
		{"core stopped by the user", func(t *testing.T, r *refreshRecheck) {
			r.running = false
			r.coreRestart.stopped = true
		}, 0},
		{"network paused", func(t *testing.T, r *refreshRecheck) {
			r.running = false
			r.pause(t)
		}, 0},
		{"slow core in use", func(t *testing.T, r *refreshRecheck) {
			r.running = false
			proxyCarriesConnections = func(context.Context, string) bool { return true }
		}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRefreshRecheck(t)
			tc.prepare(t, r)
			runScheduledRefresh(t, r.Server)
			if *r.starts != tc.starts || *r.checks != 0 {
				t.Fatalf("%d core starts, %d full checks", *r.starts, *r.checks)
			}
			r.saved(t)
		})
	}
}
