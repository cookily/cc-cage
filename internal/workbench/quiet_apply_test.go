package workbench

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
)

// closeForRecovery closes the network as a temporary monitoring failure does:
// it then checks itself again.
func closeForRecovery(t *testing.T, s *Server, gate *cage.EgressGate) {
	t.Helper()
	client, err := s.gateClient()
	if err != nil {
		t.Fatal(err)
	}
	s.finishSafetyObservation(context.Background(), client, gate.Status(), "", "guest observation timed out", true)
	if gate.Status().Mode != cage.GateClosed || s.recovery.RunID == "" {
		t.Fatalf("no recheck scheduled: gate %s", gate.Status().Mode)
	}
}

// waitingAccountRoute saves an account whose route the core lacks, as nobody
// confirmed it, and makes it the only thing due.
func waitingAccountRoute(t *testing.T, s *Server) string {
	t.Helper()
	p := changeStore(t, s, func(p *managedproxy.Store) {
		for i := range p.Sources {
			p.Sources[i].Interval = 0
		}
		if err := p.Import("own", "", []byte(`proxies: [{name: own, type: socks5, server: 192.0.2.30, port: 1}]`), "own", 0, ""); err != nil {
			t.Fatal(err)
		}
	})
	exit, via := p.Sources[len(p.Sources)-1].Nodes[0].ID, p.Selected
	if err := s.saveClaudeAccounts(claudeAccountList{Accounts: []claudeAccount{
		{ID: routeAccountA, Source: "managed", ProxyNodeID: exit, ProxyViaID: via, Enabled: true},
	}}); err != nil {
		t.Fatal(err)
	}
	return managedproxy.AccountRouteID(exit, via)
}

// A closed network carries no connection, but what waits for none must not go
// in while it waits for its own recheck: the changed configuration would end
// that recheck, and nothing would open the network again (review R1).
func TestNothingWaitingEndsTheScheduledRecheck(t *testing.T) {
	for name, wait := range map[string]func(*testing.T, *Server){
		"put-off update": putOffFirst,
		"account route": func(t *testing.T, s *Server) {
			if err := s.accountRouteApplied(waitingAccountRoute(t, s)); !errors.Is(err, managedproxy.ErrAccountViaNotApplied) {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, gate, starts, busy := quietRefreshServer(t, spareNodeAdded)
			wait(t, s)
			closeForRecovery(t, s, gate)
			*busy = false
			before := s.recovery
			runScheduledRefresh(t, s)
			if *starts != 0 || s.recovery != before || gate.Status().Epoch != before.Epoch {
				t.Fatalf("%d core starts, recheck %+v (was %+v)", *starts, s.recovery, before)
			}
			// Once the recheck is over, it goes in as usual.
			s.publishGate(reopenGate(t, gate))
			s.recovery = networkRecovery{}
			runScheduledRefresh(t, s)
			if *starts != 1 {
				t.Fatalf("after the recheck: %d core starts", *starts)
			}
		})
	}
}

// Using an account with a route the core lacks does not apply it at once
// while the network waits for its recheck.
func TestAccountUseDoesNotEndTheScheduledRecheck(t *testing.T) {
	s, gate, starts, busy := quietRefreshServer(t, spareNodeAdded)
	route := waitingAccountRoute(t, s)
	closeForRecovery(t, s, gate)
	*busy = false
	before := s.recovery
	if err := s.accountRouteApplied(route); !errors.Is(err, managedproxy.ErrAccountViaNotApplied) {
		t.Fatal(err)
	}
	s.jobs.workers.Wait()
	if *starts != 0 || s.recovery != before || !s.accountRoutesWaiting.Load() {
		t.Fatalf("%d core starts, recheck %+v, waiting %v", *starts, s.recovery, s.accountRoutesWaiting.Load())
	}
}

// A change Cage makes by itself closes the open network. If the check after
// it then fails for a passing reason, the network is checked again by itself;
// not when a check says no, nor when the user paused it meanwhile.
func TestFailedCheckAfterAnAutomaticChangeIsRepeated(t *testing.T) {
	changed := `proxies: [{name: qa, type: socks5, server: 192.0.2.1, port: 1, password: rotated-test-value}]`
	for name, tc := range map[string]struct {
		close   bool
		state   cage.CheckState
		pause   bool
		recheck bool
	}{
		"open network":                   {recheck: true, state: cage.CheckUnknown},
		"network waiting for its check":  {close: true, recheck: true, state: cage.CheckUnknown},
		"an exit that is not allowed":    {state: cage.CheckFailed},
		"the user paused it in the mean": {pause: true, state: cage.CheckUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			s, gate, starts, _ := quietRefreshServer(t, changed)
			if tc.close {
				closeForRecovery(t, s, gate)
			}
			check := safetyCheckAfterApply
			t.Cleanup(func() { safetyCheckAfterApply = check })
			safetyCheckAfterApply = func(s *Server) error {
				s.publishReport(cage.SafetyReport{Checks: []cage.SafetyCheck{{ID: "exit_consistency", Critical: true, State: tc.state}}})
				if tc.pause {
					if err := s.pauseNetworkNow("test pause"); err != nil {
						t.Error(err)
					}
				}
				return errors.New("出口检测失败")
			}
			runScheduledRefresh(t, s)
			if *starts != 1 || gate.Status().Mode == cage.GateOpen {
				t.Fatalf("%d core starts, gate %s", *starts, gate.Status().Mode)
			}
			now := gate.Status()
			if got := s.recovery.RunID != ""; got != tc.recheck {
				t.Fatalf("recheck scheduled: %v", got)
			}
			if tc.recheck && (s.recovery.Epoch != now.Epoch || s.recovery.Configuration != now.Configuration || time.Until(s.recovery.Next) > 20*time.Second) {
				t.Fatalf("the recheck is for another state: %+v, gate epoch %d", s.recovery, now.Epoch)
			}
		})
	}
}

// A user's own change that fails its check says so and waits for the user.
func TestFailedCheckAfterAUserChangeIsNotRepeated(t *testing.T) {
	s, _, starts, _ := quietRefreshServer(t, `proxies: [{name: qa, type: socks5, server: 192.0.2.1, port: 1, password: rotated-test-value}]`)
	check := safetyCheckAfterApply
	t.Cleanup(func() { safetyCheckAfterApply = check })
	safetyCheckAfterApply = func(*Server) error { return errors.New("出口检测失败") }
	if err := userRefresh(t, s, "refresh", proxyInput{ID: "source"}); err == nil || *starts != 1 || s.recovery.RunID != "" {
		t.Fatalf("err=%v, %d core starts, recheck %+v", err, *starts, s.recovery)
	}
}

// A route nobody confirmed, used while another job runs, still never cuts a
// connection, also one made by the time that job ends (review R2).
func TestUnconfirmedRouteNeverCutsConnectionsAfterAnotherJob(t *testing.T) {
	s, gate, starts, busy := quietRefreshServer(t, spareNodeAdded)
	route := waitingAccountRoute(t, s)
	*busy = false
	s.setJobForTest(Job{ID: "busy", Kind: "start", Running: true})
	if err := s.accountRouteApplied(route); !errors.Is(err, managedproxy.ErrAccountViaNotApplied) {
		t.Fatal(err)
	}
	if s.accountRoutesPending.Load() || !s.accountRoutesWaiting.Load() {
		t.Fatalf("pending %v, waiting %v", s.accountRoutesPending.Load(), s.accountRoutesWaiting.Load())
	}
	s.setJobForTest(Job{})
	*busy = true
	runScheduledRefresh(t, s)
	if *starts != 0 || gate.Status().Mode != cage.GateOpen || !s.accountRoutesWaiting.Load() {
		t.Fatalf("cut connections: %d core starts", *starts)
	}
	*busy = false
	runScheduledRefresh(t, s)
	if *starts != 1 || s.accountRoutesWaiting.Load() {
		t.Fatalf("idle: %d core starts", *starts)
	}
}

// The job checks again: a connection can be made after it was queued.
func TestUnconfirmedRouteJobChecksForUseAgain(t *testing.T) {
	s, gate, starts, _ := quietRefreshServer(t, spareNodeAdded)
	waitingAccountRoute(t, s)
	if err := s.applyAccountRoutes(false); err != nil {
		t.Fatal(err)
	}
	if *starts != 0 || gate.Status().Mode != cage.GateOpen || !s.accountRoutesWaiting.Load() {
		t.Fatalf("cut connections: %d core starts, waiting %v", *starts, s.accountRoutesWaiting.Load())
	}
	// What the user confirmed goes in all the same.
	_ = s.applyAccountRoutes(true)
	if *starts != 1 {
		t.Fatalf("confirmed: %d core starts", *starts)
	}
}

// Cage's own updates never start a core the user stopped, nor one for an
// environment that does not run; the nodes are saved for its next start
// (review R3).
func TestOwnUpdateLeavesAStoppedCoreStopped(t *testing.T) {
	for name, prepare := range map[string]func(*testing.T, *Server){
		"stopped by the user": func(t *testing.T, s *Server) { s.coreRestart.stopped = true },
		"network paused": func(t *testing.T, s *Server) {
			if err := s.pauseNetworkNow("test pause"); err != nil {
				t.Fatal(err)
			}
		},
		"environment not running": func(t *testing.T, s *Server) {
			if err := os.Remove(filepath.Join(s.instanceDir(), "cage-running.json")); err != nil {
				t.Fatal(err)
			}
			if s.vmRunning() {
				t.Fatal("the environment still counts as running")
			}
		},
	} {
		for _, deferred := range []bool{false, true} {
			kind := "scheduled"
			if deferred {
				kind = "put off"
			}
			t.Run(name+"/"+kind, func(t *testing.T) {
				s, _, starts, busy := quietRefreshServer(t, spareNodeAdded)
				if deferred {
					putOffFirst(t, s)
				}
				*busy = false
				proxyCoreRunning = func(context.Context, string, managedproxy.Store) bool { return false }
				prepare(t, s)
				stopped := s.coreRestart.stopped
				runScheduledRefresh(t, s)
				p, err := managedproxy.Load(s.profile)
				if err != nil {
					t.Fatal(err)
				}
				if *starts != 0 || s.coreRestart.stopped != stopped {
					t.Fatalf("%d core starts, stopped %v", *starts, s.coreRestart.stopped)
				}
				if len(p.Sources[0].Nodes) != 2 || p.Revision != "test-revision" || len(s.deferredProxyRefreshes) != 0 {
					t.Fatalf("the nodes were not saved: %d nodes, revision %q, put off %d", len(p.Sources[0].Nodes), p.Revision, len(s.deferredProxyRefreshes))
				}
				if job := s.jobs.snapshot(); job.Error != "" {
					t.Fatal(job.Error)
				}
			})
		}
	}
}

// Starting a core that stopped by itself keeps the network's own recheck too,
// here as the health check does it and as an unchanged update does.
func TestRestartedCoreKeepsTheScheduledRecheck(t *testing.T) {
	for name, restart := range map[string]func(*testing.T, *Server){
		"health check": func(t *testing.T, s *Server) {
			if err := s.restartProxyCore(); err == nil {
				t.Fatal("the failed check was not reported")
			}
		},
		"unchanged update": runScheduledRefresh,
	} {
		t.Run(name, func(t *testing.T) {
			s, gate, starts, busy := quietRefreshServer(t, sameNodes)
			*busy = false
			closeForRecovery(t, s, gate)
			proxyCoreRunning = func(context.Context, string, managedproxy.Store) bool { return false }
			check := safetyCheckAfterApply
			t.Cleanup(func() { safetyCheckAfterApply = check })
			safetyCheckAfterApply = func(*Server) error { return errors.New("出口检测失败") }
			restart(t, s)
			now := gate.Status()
			if *starts != 1 || s.recovery.Epoch != now.Epoch || s.recovery.Configuration != now.Configuration {
				t.Fatalf("%d core starts, recheck %+v, gate epoch %d", *starts, s.recovery, now.Epoch)
			}
		})
	}
}
