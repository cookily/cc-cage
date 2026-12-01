package workbench

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
)

func TestExitProbeTimeoutKeepsExistingLeaseWithoutRenewing(t *testing.T) {
	s, gate := grantedToolUpdateServer(t)
	s.setJobForTest(Job{})
	s.safety.VerifiedAt = time.Now().Add(-time.Minute)
	before := gate.Status()
	verified := s.safety.VerifiedAt
	for i := 0; i < 2; i++ {
		s.monitorSafetyWithProbe(func(context.Context, cage.Config) (string, error) {
			return "", context.DeadlineExceeded
		})
		after := gate.Status()
		if after.Mode != cage.GateOpen || after.Until != before.Until || !s.safety.VerifiedAt.Equal(verified) {
			t.Fatalf("timeout changed the existing lease: before=%+v after=%+v", before, after)
		}
	}
	client, err := s.gateClient()
	if err != nil {
		t.Fatal(err)
	}
	// Windows can grant and renew within the same wall-clock tick.
	// Advance past the grant tick before requiring a later deadline.
	for !time.Now().Add(cage.GateLease).After(before.Until) {
		time.Sleep(time.Millisecond)
	}
	s.finishSafetyMonitor(context.Background(), client, gate.Status(), "8.8.8.8", "")
	if !gate.Status().Until.After(before.Until) || s.safety.monitorError != "" {
		t.Fatalf("successful observation did not renew and clear the retry notice: before=%+v after=%+v monitorError=%q", before, gate.Status(), s.safety.monitorError)
	}
	s.safety.VerifiedAt = time.Now().Add(-time.Minute)
	gate.Close("检查或监测授权已到期")
	s.monitorSafetyWithProbe(func(context.Context, cage.Config) (string, error) {
		t.Fatal("expired gate must not probe or reopen")
		return "", nil
	})
	if gate.Status().Mode != cage.GateClosed || s.recovery.RunID == "" {
		t.Fatal("expired lease did not remain closed and schedule recovery")
	}
}

func TestMonitorLocationFailureSchedulesRecoveryButViolationDoesNot(t *testing.T) {
	for _, policy := range []cage.ExitPolicy{
		{Mode: "static", IP: "8.8.8.8"},
		{Mode: "dynamic", Scope: "any"},
		{Mode: "dynamic", Scope: "country", CountryCode: "US"},
	} {
		for _, condition := range []string{"location unavailable", "outside country", "mainland location", "mainland range", "user paused"} {
			if condition == "outside country" && (policy.Mode == "static" || policy.Scope == "any") {
				continue
			}
			t.Run(policy.Mode+"/"+policy.Scope+"/"+condition, func(t *testing.T) {
				s := testServer(t)
				proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodConnect {
						t.Error("location bypassed proxy tunnel")
					}
					w.WriteHeader(http.StatusServiceUnavailable)
				}))
				defer proxy.Close()
				cfg, _ := loadConfig(s.configPath)
				cfg.ProxyURL = proxy.URL
				cfg.ExitPolicy = policy
				if err := writePrivate(s.configPath, cfg); err != nil {
					t.Fatal(err)
				}
				gate, err := cage.NewEgressGate(cfg)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(s.instanceDir(), 0700); err != nil {
					t.Fatal(err)
				}
				stop, err := cage.StartGateControl(s.configPath, s.instanceDir(), gate)
				if err != nil {
					t.Fatal(err)
				}
				defer stop()
				if err := gate.BeginCheck(); err != nil {
					t.Fatal(err)
				}
				state := gate.Status()
				report := cage.SafetyReport{Policy: cage.SafetyPolicyVersion, ID: "location-monitor", RunID: state.RunID, CheckID: state.CheckID, Configuration: state.Configuration, CreatedAt: time.Now()}
				for _, id := range []string{"egress_policy", "proxy_transport", "dns_transport", "guest_settings", "browser_settings", "filesystem_boundary", "management_boundary", "fail_closed", "udp_policy", "ipv6_policy", "exit_consistency"} {
					report.Checks = append(report.Checks, cage.SafetyCheck{ID: id, Title: id, Critical: true, State: cage.CheckPassed, Evidence: "isolated fixture", CheckedAt: report.CreatedAt})
				}
				if err := gate.Grant(report); err != nil {
					t.Fatal(err)
				}
				s.ready = true
				s.safety.VerifiedAt = time.Now().Add(-time.Minute)
				if condition == "mainland location" {
					s.locations = map[string]Location{"8.8.8.8": {IP: "8.8.8.8", CountryCode: "CN", CheckedAt: time.Now()}}
				}
				if condition == "outside country" {
					s.locations = map[string]Location{"8.8.8.8": {IP: "8.8.8.8", CountryCode: "JP", CheckedAt: time.Now()}}
				}
				if condition == "user paused" {
					if err := s.pauseNetworkNow("user pause"); err != nil {
						t.Fatal(err)
					}
				}
				s.monitorSafetyWithProbe(func(context.Context, cage.Config) (string, error) {
					if condition == "user paused" {
						t.Fatal("monitor probed while paused")
					}
					if condition == "mainland range" {
						return "223.5.5.5", nil
					}
					return "8.8.8.8", nil
				})
				if gate.Status().Mode != cage.GateClosed {
					t.Fatal("unverified or paused network stayed open")
				}
				if (s.recovery.RunID != "") != (condition == "location unavailable") {
					t.Fatalf("incorrect recovery admission for %s: %+v", condition, s.recovery)
				}
			})
		}
	}
}

func TestNetworkRecoveryAdmissionRequiresObservedPressureToDefer(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name    string
		status  cage.ResourceStatus
		wantJob bool
		// since, when set, is how long pressure has already postponed it.
		since time.Duration
	}{
		{"memory target could not be applied", cage.ResourceStatus{ObservedAt: now, Error: "内存目标未能应用，保持当前配置"}, true, 0},
		{"failed sample retains stale guest pressure", cage.ResourceStatus{ObservedAt: now.Add(-time.Minute), Error: "资源采样暂时不可用，已暂停内存回收", Pressure: true}, true, 0},
		{"current guest pressure", cage.ResourceStatus{ObservedAt: now, Pressure: true}, false, 0},
		{"current host pressure", cage.ResourceStatus{HostPressure: true}, false, 0},
		{"stale host pressure", cage.ResourceStatus{HostPressure: true, UpdatedAt: now.Add(-time.Minute)}, true, 0},
		{"host pressure past the wait limit", cage.ResourceStatus{HostPressure: true}, true, hostPressureMaxWait},
		{"guest pressure past the host wait limit", cage.ResourceStatus{ObservedAt: now, Pressure: true, HostPressure: true}, false, hostPressureMaxWait},
		{"guest pressure just under its wait limit", cage.ResourceStatus{ObservedAt: now, Pressure: true}, false, guestPressureMaxWait - 10*time.Second},
		{"guest pressure past its wait limit", cage.ResourceStatus{ObservedAt: now, Pressure: true}, true, guestPressureMaxWait},
		{"guest and host pressure past the guest wait limit", cage.ResourceStatus{ObservedAt: now, Pressure: true, HostPressure: true}, true, guestPressureMaxWait},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, gate := failedMonitoringServer(t)
			s.recovery.Next = time.Now().Add(-time.Second)
			if tc.since > 0 {
				s.recovery.pressureSince = time.Now().Add(-tc.since)
			}
			tc.status.Version = 1
			if tc.status.UpdatedAt.IsZero() {
				tc.status.UpdatedAt = time.Now()
			}
			if err := writePrivate(filepath.Join(s.instanceDir(), "cage-resources.json"), tc.status); err != nil {
				t.Fatal(err)
			}
			// Inspect actual job admission before allowing the queued worker to run.
			s.op.Lock()
			s.recoverNetwork()
			job := s.jobs.snapshot()
			s.jobs.cancelRunning()
			s.op.Unlock()
			s.jobs.close()
			if (job.Running && job.Kind == "network-recovery") != tc.wantJob || gate.Status().Mode != cage.GateClosed {
				t.Fatalf("job = %+v, want admitted = %v while gate remains closed", job, tc.wantJob)
			}
		})
	}
}

// A check failed and memory is still short: waiting for it runs alongside the
// retry delay. With the environment short the next check comes 5 minutes after
// the failed one, with only the host short 2 minutes after, and never later
// than the longer of that and the retry delay (it was the sum of the two).
func TestMemoryWaitRunsAlongsideTheRetryDelay(t *testing.T) {
	guest := func(now time.Time) cage.ResourceStatus {
		return cage.ResourceStatus{Version: 1, UpdatedAt: now, ObservedAt: now, Pressure: true}
	}
	host := func(now time.Time) cage.ResourceStatus {
		return cage.ResourceStatus{Version: 1, UpdatedAt: now, HostPressure: true}
	}
	for _, tc := range []struct {
		name     string
		pressure func(time.Time) cage.ResourceStatus
		failed   int // attempts that failed, the last one just now
		want     time.Duration
	}{
		{"environment short, first failure", guest, 1, guestPressureMaxWait},
		{"environment short, longest retry delay", guest, 5, guestPressureMaxWait},
		{"host short, first failure", host, 1, hostPressureMaxWait},
		{"host short, longest retry delay", host, 5, 5 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, gate := failedMonitoringServer(t)
			s.recovery.Attempts = tc.failed - 1
			if err := s.runNetworkRecovery(s.recovery, func() error { return errors.New("check failed") }); err == nil || s.recovery.Attempts != tc.failed {
				t.Fatal("the check did not fail", err, s.recovery)
			}
			// Move the record instead of the clock, and see in which round of
			// the monitor the next check is admitted. Rounds far apart keep a
			// slow test computer's own time out of the result.
			const round = 15 * time.Second
			waited := time.Duration(0)
			s.op.Lock()
			for ; !s.jobs.snapshot().Running; waited += round {
				if waited > 15*time.Minute {
					t.Fatal("no check within 15 minutes")
				}
				if waited > 0 {
					s.recovery.Next = s.recovery.Next.Add(-round)
					if !s.recovery.pressureSince.IsZero() {
						s.recovery.pressureSince = s.recovery.pressureSince.Add(-round)
					}
				}
				if err := writePrivate(filepath.Join(s.instanceDir(), "cage-resources.json"), tc.pressure(time.Now())); err != nil {
					t.Fatal(err)
				}
				s.recoverNetwork()
			}
			waited -= round // the round that admitted it
			job := s.jobs.snapshot()
			s.jobs.cancelRunning()
			s.op.Unlock()
			s.jobs.close()
			if job.Kind != "network-recovery" || gate.Status().Mode != cage.GateClosed {
				t.Fatalf("unexpected job %+v", job)
			}
			if waited != tc.want {
				t.Fatalf("the next check came %s after the failed one, want %s", waited, tc.want)
			}
		})
	}
}

func failedMonitoringServer(t *testing.T) (*Server, *cage.EgressGate) {
	s, gate := grantedToolUpdateServer(t)
	s.setJobForTest(Job{})
	client, err := s.gateClient()
	if err != nil {
		t.Fatal(err)
	}
	s.finishSafetyObservation(context.Background(), client, gate.Status(), "", "guest observation timed out", true)
	if gate.Status().Mode != cage.GateClosed || s.recovery.RunID == "" {
		t.Fatal("temporary failure did not revoke and schedule")
	}
	return s, gate
}

func TestNetworkRecoveryDoesNotReusePriorGrant(t *testing.T) {
	s, gate := failedMonitoringServer(t)
	expected := s.recovery
	called := false
	err := s.runNetworkRecovery(expected, func() error {
		called = true
		if gate.Status().Mode != cage.GateClosed {
			t.Fatal("opened before full check")
		}
		return errors.New("new full check failed")
	})
	if !called || err == nil || gate.Status().Mode != cage.GateClosed || s.recovery.Attempts != 1 || !s.recovery.Next.After(time.Now().Add(20*time.Second)) {
		t.Fatal("failed check did not remain closed with backoff", err, s.recovery)
	}
}

func TestNetworkRecoveryHonorsInterveningChanges(t *testing.T) {
	for _, change := range []string{"pause", "configuration", "new-check", "stop"} {
		t.Run(change, func(t *testing.T) {
			s, gate := failedMonitoringServer(t)
			expected := s.recovery
			switch change {
			case "pause":
				if err := s.pauseNetworkNow("user pause"); err != nil {
					t.Fatal(err)
				}
			case "configuration":
				cfg, _ := loadConfig(s.configPath)
				cfg.Timezone = "Asia/Tokyo"
				if err := writePrivate(s.configPath, cfg); err != nil {
					t.Fatal(err)
				}
			case "new-check":
				if err := gate.BeginCheck(); err != nil {
					t.Fatal(err)
				}
			case "stop":
				s.closing = true
			}
			err := s.runNetworkRecovery(expected, func() error { t.Fatal("stale recovery ran"); return nil })
			if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if s.recovery.RunID != "" {
				t.Fatal("stale recovery retained")
			}
		})
	}
}

func TestObsoleteNetworkRecoveryLeavesNewerRetryScheduled(t *testing.T) {
	for _, change := range []string{"reclosed", "resumed"} {
		t.Run(change, func(t *testing.T) {
			s, gate := failedMonitoringServer(t)
			expected := s.recovery
			switch change {
			case "reclosed":
				gate.Close("运行监测未能续期")
			case "resumed":
				s.mu.Lock()
				s.safety.pauseVersion++
				s.mu.Unlock()
			}
			s.scheduleNetworkRecovery(gate.Status())
			newer := s.recovery
			if newer.RunID == "" || newer == expected {
				t.Fatal("newer retry was not scheduled", newer)
			}
			err := s.runNetworkRecovery(expected, func() error { t.Fatal("obsolete recovery ran"); return nil })
			if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if s.recovery != newer {
				t.Fatal("obsolete recovery dropped the newer retry", s.recovery)
			}
		})
	}
}

// reopenGate is another path's passed full check: a manual one, or a node
// switch's.
func reopenGate(t *testing.T, gate *cage.EgressGate) cage.GateStatus {
	t.Helper()
	if err := gate.BeginCheck(); err != nil {
		t.Fatal(err)
	}
	grantTestGate(t, gate)
	return gate.Status()
}

func TestNetworkRecoveryIsOverOnceTheNetworkOpensAgain(t *testing.T) {
	t.Run("published", func(t *testing.T) {
		s, gate := failedMonitoringServer(t)
		s.publishGate(reopenGate(t, gate))
		if s.recovery.RunID != "" {
			t.Fatal("the opened network kept the old recheck", s.recovery)
		}
	})
	// Due, and the last published state still says closed: the gate itself is
	// read before a job stops the running monitor.
	t.Run("not published yet", func(t *testing.T) {
		s, gate := failedMonitoringServer(t)
		s.recovery.Next = time.Now().Add(-time.Second)
		open := reopenGate(t, gate)
		interrupted := false
		s.monitorCancel = func() { interrupted = true }
		s.op.Lock()
		s.recoverNetwork()
		job := s.jobs.snapshot()
		s.jobs.cancelRunning()
		s.op.Unlock()
		s.jobs.close()
		if job.ID != "" || interrupted {
			t.Fatalf("an old recheck queued a job: %+v, monitor interrupted = %v", job, interrupted)
		}
		if s.recovery.RunID != "" {
			t.Fatal("an old recheck stayed scheduled", s.recovery)
		}
		if now := gate.Status(); now.Mode != cage.GateOpen || now.Epoch != open.Epoch {
			t.Fatalf("an old recheck changed the open network: %+v", now)
		}
	})
}

// Every late step of an older closure or grant leaves a newer recheck alone.
func TestNewerNetworkRecoverySurvivesLateOlderSteps(t *testing.T) {
	s, gate := failedMonitoringServer(t)
	older, closed := s.recovery, gate.Status()
	open := reopenGate(t, gate)
	s.publishGate(open)
	s.scheduleNetworkRecovery(closed)
	if s.recovery.RunID != "" {
		t.Fatal("a closure that was over scheduled a recheck", s.recovery)
	}
	gate.Close("运行监测未能续期")
	reclosed := gate.Status()
	s.publishGate(reclosed)
	s.scheduleNetworkRecovery(reclosed)
	newer := s.recovery
	if newer.Epoch != reclosed.Epoch {
		t.Fatal("the new closure scheduled no recheck", newer)
	}
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		t.Fatal(err)
	}
	for name, late := range map[string]func(){
		"grant published":   func() { s.publishGate(open) },
		"closure scheduled": func() { s.scheduleNetworkRecovery(closed) },
		"admission": func() {
			if s.keepRecovery(older, gate.Status(), cfg.Fingerprint()) {
				t.Error("an older recheck was admitted")
			}
		},
	} {
		if late(); s.recovery != newer {
			t.Fatalf("%s: the newer recheck was replaced: %+v", name, s.recovery)
		}
	}
}

// The grant that ends one closure and the recheck of the next can reach the
// workbench in any order, while the monitor decides whether the first
// recheck is still due. The next closure's recheck must remain.
func TestNetworkRecoverySurvivesConcurrentGrantAndClosure(t *testing.T) {
	s, gate := failedMonitoringServer(t)
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		t.Fatal(err)
	}
	closed := gate.Status()
	for range 500 {
		first := closed
		open, next := closed, closed
		open.Mode, open.Epoch = cage.GateOpen, closed.Epoch+2
		next.Epoch = closed.Epoch + 3
		s.mu.Lock()
		expected := s.recovery
		s.mu.Unlock()
		var work sync.WaitGroup
		start := make(chan struct{})
		for _, step := range []func(){
			func() { s.publishGate(open) },
			func() { s.publishGate(next); s.scheduleNetworkRecovery(next) },
			func() { s.scheduleNetworkRecovery(first) },
			func() { s.keepRecovery(expected, open, cfg.Fingerprint()) },
		} {
			work.Go(func() { <-start; step() })
		}
		close(start)
		work.Wait()
		if s.recovery.Epoch != next.Epoch || s.recovery.RunID != next.RunID {
			t.Fatalf("the recheck of closure %d was lost: %+v", next.Epoch, s.recovery)
		}
		closed = next
	}
}

// Without the gate a job could only fail, after stopping the monitor.
func TestNetworkRecoveryWaitsWithoutAJobWhenTheGateIsUnreachable(t *testing.T) {
	s, gate := failedMonitoringServer(t)
	s.recovery.Next = time.Now().Add(-time.Second)
	if err := os.Remove(filepath.Join(s.instanceDir(), "cage-gate.json")); err != nil {
		t.Fatal(err)
	}
	interrupted := false
	s.monitorCancel = func() { interrupted = true }
	s.op.Lock()
	s.recoverNetwork()
	job := s.jobs.snapshot()
	s.jobs.cancelRunning()
	s.op.Unlock()
	s.jobs.close()
	if job.ID != "" || interrupted {
		t.Fatalf("queued a job that could only fail: %+v, monitor interrupted = %v", job, interrupted)
	}
	if s.recovery.Attempts != 1 || !s.recovery.Next.After(time.Now().Add(20*time.Second)) || s.safety.monitorError == "" {
		t.Fatalf("the recheck did not wait for its next attempt: %+v %q", s.recovery, s.safety.monitorError)
	}
	if gate.Status().Mode != cage.GateClosed {
		t.Fatal("the gate opened")
	}
}

func TestNetworkRecoverySuccessfulFullCheckClearsRetry(t *testing.T) {
	s, gate := failedMonitoringServer(t)
	expected := s.recovery
	err := s.runNetworkRecovery(expected, func() error {
		if err := gate.BeginCheck(); err != nil {
			return err
		}
		state := gate.Status()
		report := *state.Report
		report.CheckID = state.CheckID
		report.ID = "fresh-recovery"
		report.CreatedAt = time.Now()
		for i := range report.Checks {
			report.Checks[i].CheckedAt = report.CreatedAt
		}
		return gate.Grant(report)
	})
	if err != nil || gate.Status().Mode != cage.GateOpen || s.recovery.RunID != "" {
		t.Fatal(err, gate.Status().Mode, s.recovery)
	}
}

func TestConfigurationMismatchDoesNotScheduleRecovery(t *testing.T) {
	s, gate := grantedToolUpdateServer(t)
	s.setJobForTest(Job{})
	state := gate.Status()
	cfg, _ := loadConfig(s.configPath)
	cfg.Timezone = "Asia/Tokyo"
	if err := writePrivate(s.configPath, cfg); err != nil {
		t.Fatal(err)
	}
	client, _ := s.gateClient()
	s.finishSafetyObservation(context.Background(), client, state, "", "guest observation timed out", true)
	if s.recovery.RunID != "" || gate.Status().Mode != cage.GateClosed {
		t.Fatal("configuration change got transient recovery")
	}
}

func appliedProxyHealthServer(t *testing.T) (*Server, *cage.EgressGate) {
	t.Helper()
	s, gate := grantedToolUpdateServer(t)
	s.setJobForTest(Job{})
	p, err := managedproxy.Load(s.profile)
	if err != nil {
		t.Fatal(err)
	}
	p.Sources = []managedproxy.Source{{
		ID:   "src-1",
		Name: "Fixture",
		Nodes: []managedproxy.Node{{
			ID:     "node-1",
			Name:   "Exit",
			Type:   "socks5",
			Config: map[string]any{"name": "node-1", "type": "socks5", "server": "203.0.113.10", "port": 1080},
		}},
	}}
	p.Selected = "node-1"
	p.Revision = "rev-1"
	if err := p.Save(s.profile); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ProxyURL = p.Endpoint()
	cfg.ProxyRevision = p.Revision
	if err := writePrivate(s.configPath, cfg); err != nil {
		t.Fatal(err)
	}
	// Replace the gate with one matching the applied proxy configuration.
	newGate, err := cage.NewEgressGate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	stop, err := cage.StartGateControl(s.configPath, s.instanceDir(), newGate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	if err := newGate.BeginCheck(); err != nil {
		t.Fatal(err)
	}
	grantTestGate(t, newGate)
	s.publishGate(newGate.Status())
	_ = gate
	return s, newGate
}

func TestProxyHealthRecoverySchedulesFullRecheckAfterCoreRecovers(t *testing.T) {
	s, gate := appliedProxyHealthServer(t)
	unhealthy := func(context.Context, string, managedproxy.Store) string { return "readiness.configs.timeout" }
	healthy := func(context.Context, string, managedproxy.Store) string { return "" }

	// Step 1: Transient proxy health failure closes the gate without scheduling recovery yet.
	s.checkProxyHealthWith(unhealthy)
	closed := gate.Status()
	if closed.Mode != cage.GateClosed || closed.Reason != proxyNotReadyReason {
		t.Fatalf("expected closed gate with proxy reason, got %+v", closed)
	}
	if s.recovery.RunID != "" {
		t.Fatalf("recovery scheduled while proxy core is still unhealthy: %+v", s.recovery)
	}

	// Step 2: Core recovers -> schedules full recheck (15s wait) while keeping gate closed.
	s.checkProxyHealthWith(healthy)
	if gate.Status().Mode != cage.GateClosed {
		t.Fatalf("healthy proxy reopened gate directly without full recheck: %+v", gate.Status())
	}
	first := s.recovery
	if first.RunID != closed.RunID || first.Epoch != closed.Epoch || first.Configuration != closed.Configuration || first.Attempts != 0 {
		t.Fatalf("unexpected scheduled recovery: %+v (gate=%+v)", first, closed)
	}
	if !first.Next.After(time.Now().Add(10 * time.Second)) {
		t.Fatalf("recovery did not preserve 15s wait: %+v", first)
	}

	// Step 3: Repeated healthy ticks do not overwrite the existing schedule or backoff.
	s.mu.Lock()
	s.recovery.Attempts = 2
	s.recovery.Next = time.Now().Add(45 * time.Second)
	backedOff := s.recovery
	s.mu.Unlock()
	s.checkProxyHealthWith(healthy)
	if s.recovery != backedOff {
		t.Fatalf("repeated healthy tick reset backoff: got %+v, want %+v", s.recovery, backedOff)
	}

	// Step 4: Another proxy failure while waiting cancels pending recovery until healthy again.
	s.checkProxyHealthWith(unhealthy)
	if s.recovery.RunID != "" || gate.Status().Mode != cage.GateClosed {
		t.Fatalf("second proxy failure did not clear pending recovery: recovery=%+v gate=%+v", s.recovery, gate.Status())
	}

	// Step 5: Core recovers again and full check passes -> gate opens and recovery clears.
	s.checkProxyHealthWith(healthy)
	expected := s.recovery
	if expected.RunID == "" || expected.Epoch != gate.Status().Epoch {
		t.Fatalf("recovery not rescheduled for new closed epoch: %+v (gate=%+v)", expected, gate.Status())
	}
	err := s.runNetworkRecovery(expected, func() error {
		if err := gate.BeginCheck(); err != nil {
			return err
		}
		state := gate.Status()
		report := *state.Report
		report.CheckID = state.CheckID
		report.ID = "proxy-health-recovered"
		report.CreatedAt = time.Now()
		for i := range report.Checks {
			report.Checks[i].CheckedAt = report.CreatedAt
		}
		return gate.Grant(report)
	})
	if err != nil || gate.Status().Mode != cage.GateOpen || s.recovery.RunID != "" {
		t.Fatalf("full recovery failed: err=%v gate=%+v recovery=%+v", err, gate.Status(), s.recovery)
	}
}

func TestProxyHealthRecoveryRespectsPauseConfigReportAndReason(t *testing.T) {
	unhealthy := func(context.Context, string, managedproxy.Store) string { return "readiness.configs" }
	healthy := func(context.Context, string, managedproxy.Store) string { return "" }

	for _, tc := range []string{"manual-pause", "config-changed", "other-close-reason", "no-prior-report"} {
		t.Run(tc, func(t *testing.T) {
			s, gate := appliedProxyHealthServer(t)
			switch tc {
			case "manual-pause":
				s.checkProxyHealthWith(unhealthy)
				if err := s.pauseNetworkNow("用户暂停外网"); err != nil {
					t.Fatal(err)
				}
			case "config-changed":
				s.checkProxyHealthWith(unhealthy)
				cfg, _ := loadConfig(s.configPath)
				cfg.Timezone = "Asia/Tokyo"
				if err := writePrivate(s.configPath, cfg); err != nil {
					t.Fatal(err)
				}
			case "other-close-reason":
				gate.Close("出口位于不允许的地区")
				s.publishGate(gate.Status())
			case "no-prior-report":
				cfg, _ := loadConfig(s.configPath)
				freshGate, err := cage.NewEgressGate(cfg)
				if err != nil {
					t.Fatal(err)
				}
				stop, err := cage.StartGateControl(s.configPath, s.instanceDir(), freshGate)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(stop)
				freshGate.Close(proxyNotReadyReason)
				s.publishGate(freshGate.Status())
				gate = freshGate
			}
			s.checkProxyHealthWith(healthy)
			if s.recovery.RunID != "" {
				t.Fatalf("%s unexpectedly scheduled recovery: %+v", tc, s.recovery)
			}
			if gate.Status().Mode != cage.GateClosed {
				t.Fatalf("%s unexpectedly opened gate: %+v", tc, gate.Status())
			}
		})
	}
}
