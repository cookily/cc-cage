package workbench

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
)

// A scheduled subscription update must not cut off what runs (user,
// 2026-12-01): unchanged nodes keep the core; changed nodes wait until the
// core carries no connection; a closed network takes them at once.
func quietRefreshServer(t *testing.T, subscription string) (*Server, *cage.EgressGate, *int, *bool) {
	t.Helper()
	s, gate := grantedToolUpdateServer(t)
	s.setJobForTest(Job{})
	p, err := managedproxy.Load(s.profile)
	if err != nil {
		t.Fatal(err)
	}
	p.Sources[0].URL = "https://subscription.example/nodes"
	p.Sources[0].Interval = 1
	p.Sources[0].Updated = time.Now().Add(-2 * time.Hour)
	p.Sources[0].Attempted = p.Sources[0].Updated
	if err := p.Save(s.profile); err != nil {
		t.Fatal(err)
	}
	validate, start, fetch, carries, running := validateProxyCore, startProxyCore, fetchProxySource, proxyCarriesConnections, proxyCoreRunning
	t.Cleanup(func() {
		validateProxyCore, startProxyCore, fetchProxySource, proxyCarriesConnections, proxyCoreRunning = validate, start, fetch, carries, running
	})
	proxyCoreRunning = func(context.Context, string, managedproxy.Store) bool { return true }
	validateProxyCore = func(_ context.Context, profile string, candidate managedproxy.Store) error {
		_, err := candidate.Runtime(profile)
		return err
	}
	fetchProxySource = func(context.Context, *http.Client, string) ([]byte, string, error) {
		return []byte(subscription), "upload=1; download=2; total=3", nil
	}
	starts := 0
	startProxyCore = func(context.Context, string, managedproxy.Store) error {
		starts++
		return nil
	}
	busy := true
	proxyCarriesConnections = func(context.Context, string) bool { return busy }
	return s, gate, &starts, &busy
}

// runScheduledRefresh runs one monitor round and waits for the update job it
// starts, if any.
func runScheduledRefresh(t *testing.T, s *Server) {
	t.Helper()
	before := s.jobs.snapshot().ID
	s.op.Lock()
	s.refreshProxySubscriptions()
	s.op.Unlock()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if job := s.jobs.snapshot(); job.ID != before {
			if !job.Running {
				s.op.Lock()
				s.op.Unlock()
				return
			}
		} else if time.Since(deadline.Add(-5*time.Second)) > 300*time.Millisecond {
			return // no job was started
		}
	}
	t.Fatal("the update job did not finish")
}

func TestScheduledRefreshWithSameNodesKeepsTheCore(t *testing.T) {
	s, gate, starts, _ := quietRefreshServer(t, `proxies: [{name: qa, type: socks5, server: 192.0.2.1, port: 1}]`)
	before := gate.Status()
	runScheduledRefresh(t, s)
	if *starts != 0 {
		t.Fatal("an update with the same nodes restarted the core")
	}
	if after := gate.Status(); after.Mode != cage.GateOpen || after.Epoch != before.Epoch {
		t.Fatalf("an update with the same nodes closed the network: %+v", after)
	}
	p, err := managedproxy.Load(s.profile)
	if err != nil {
		t.Fatal(err)
	}
	if p.Revision != "test-revision" || time.Since(p.Sources[0].Updated) > time.Minute || p.Sources[0].Usage == "" {
		t.Fatalf("the update was not recorded: revision %q, updated %v, usage %q", p.Revision, p.Sources[0].Updated, p.Sources[0].Usage)
	}
	if job := s.jobs.snapshot(); job.Error != "" {
		t.Fatal(job.Error)
	}
}

// The route's own node (qa) stays; a node nothing uses comes and goes.
const spareNodeAdded = `proxies: [{name: qa, type: socks5, server: 192.0.2.1, port: 1}, {name: spare, type: socks5, server: 192.0.2.2, port: 1}]`

func TestScheduledRefreshWaitsUntilTheCoreIsIdle(t *testing.T) {
	s, gate, starts, busy := quietRefreshServer(t, spareNodeAdded)
	runScheduledRefresh(t, s)
	if *starts != 0 || gate.Status().Mode != cage.GateOpen {
		t.Fatal("a scheduled update cut off the network in use")
	}
	if s.deferredProxyRefresh == nil {
		t.Fatal("the changed nodes were not kept for later")
	}
	if p, _ := managedproxy.Load(s.profile); p.Revision != "test-revision" {
		t.Fatal("the store changed before the core was idle")
	}
	// Still in use: nothing happens, nothing is downloaded again.
	fetched := 0
	fetch := fetchProxySource
	fetchProxySource = func(ctx context.Context, c *http.Client, u string) ([]byte, string, error) {
		fetched++
		return fetch(ctx, c, u)
	}
	runScheduledRefresh(t, s)
	if *starts != 0 || fetched != 0 {
		t.Fatalf("in use: %d core starts, %d downloads", *starts, fetched)
	}
	*busy = false
	runScheduledRefresh(t, s)
	if *starts != 1 || fetched != 0 {
		t.Fatalf("idle: %d core starts, %d downloads", *starts, fetched)
	}
	if s.deferredProxyRefresh != nil {
		t.Fatal("the applied update stayed pending")
	}
	p, _ := managedproxy.Load(s.profile)
	if p.Revision == "test-revision" || len(p.Sources[0].Nodes) != 2 {
		t.Fatal("the deferred nodes were not applied")
	}
}

// A change to a node in use (here the environment's exit) does not wait: the
// old node may be gone.
func TestScheduledRefreshOfANodeInUseAppliesAtOnce(t *testing.T) {
	s, _, starts, _ := quietRefreshServer(t, `proxies: [{name: qa, type: socks5, server: 192.0.2.1, port: 1, password: rotated-test-value}]`)
	runScheduledRefresh(t, s)
	if *starts != 1 || s.deferredProxyRefresh != nil {
		t.Fatalf("a changed exit waited for the core to be idle: %d core starts", *starts)
	}
}

// An update of the source since the download was put off (by hand, say)
// makes it stale: it is dropped, never applied over the newer nodes.
func TestPutOffUpdateIsDroppedAfterANewerOne(t *testing.T) {
	s, _, starts, busy := quietRefreshServer(t, spareNodeAdded)
	runScheduledRefresh(t, s)
	if s.deferredProxyRefresh == nil {
		t.Fatal("not put off")
	}
	p, _ := managedproxy.Load(s.profile)
	p.Sources[0].Updated = time.Now()
	if err := p.Save(s.profile); err != nil {
		t.Fatal(err)
	}
	*busy = false
	runScheduledRefresh(t, s)
	if *starts != 0 || s.deferredProxyRefresh != nil {
		t.Fatalf("a stale download was applied: %d core starts", *starts)
	}
	if p, _ := managedproxy.Load(s.profile); len(p.Sources[0].Nodes) != 1 {
		t.Fatal("the stale download replaced the newer nodes")
	}
}

func TestScheduledRefreshAppliesAtOnceWhenTheNetworkIsClosed(t *testing.T) {
	s, _, starts, _ := quietRefreshServer(t, `proxies: [{name: qa, type: socks5, server: 192.0.2.1, port: 1, password: rotated-test-value}]`)
	if err := s.revokeNetworkNow("测试：出口检测失败", false); err != nil {
		t.Fatal(err)
	}
	runScheduledRefresh(t, s)
	if *starts != 1 || s.deferredProxyRefresh != nil {
		t.Fatalf("a closed network waited for the update: %d core starts", *starts)
	}
}
