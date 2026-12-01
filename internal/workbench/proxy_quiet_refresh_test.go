package workbench

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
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
	if len(s.deferredProxyRefreshes) == 0 {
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
	if len(s.deferredProxyRefreshes) != 0 {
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
	if *starts != 1 || len(s.deferredProxyRefreshes) != 0 {
		t.Fatalf("a changed exit waited for the core to be idle: %d core starts", *starts)
	}
}

// An update of the source since the download was put off (by hand, say)
// makes it stale: it is dropped, never applied over the newer nodes.
func TestPutOffUpdateIsDroppedAfterANewerOne(t *testing.T) {
	s, _, starts, busy := quietRefreshServer(t, spareNodeAdded)
	runScheduledRefresh(t, s)
	if len(s.deferredProxyRefreshes) == 0 {
		t.Fatal("not put off")
	}
	p, _ := managedproxy.Load(s.profile)
	p.Sources[0].Updated = time.Now()
	if err := p.Save(s.profile); err != nil {
		t.Fatal(err)
	}
	*busy = false
	runScheduledRefresh(t, s)
	if *starts != 0 || len(s.deferredProxyRefreshes) != 0 {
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
	if *starts != 1 || len(s.deferredProxyRefreshes) != 0 {
		t.Fatalf("a closed network waited for the update: %d core starts", *starts)
	}
}

// The second source of these tests, and its subscription before and after
// the provider adds a node nothing uses.
const (
	otherURL       = "https://second.example/nodes"
	otherNodes     = `proxies: [{name: other, type: socks5, server: 192.0.2.50, port: 1}]`
	otherNodeAdded = `proxies: [{name: other, type: socks5, server: 192.0.2.50, port: 1}, {name: other-spare, type: socks5, server: 192.0.2.51, port: 1}]`
)

// twoSubscriptions is quietRefreshServer with a second source, both due. The
// maps are each subscription's content and downloads, by URL.
func twoSubscriptions(t *testing.T, interval int) (s *Server, starts *int, busy *bool, content map[string]string, fetched map[string]int) {
	t.Helper()
	s, _, starts, busy = quietRefreshServer(t, spareNodeAdded)
	changeStore(t, s, func(p *managedproxy.Store) {
		if err := p.Import("second", otherURL, []byte(otherNodes), "second", interval, ""); err != nil {
			t.Fatal(err)
		}
		p.Sources[1].Updated = time.Now().Add(-100 * time.Hour)
		p.Sources[1].Attempted = p.Sources[1].Updated
	})
	content, fetched = map[string]string{p0URL: spareNodeAdded, otherURL: otherNodeAdded}, map[string]int{}
	fetchProxySource = func(_ context.Context, _ *http.Client, url string) ([]byte, string, error) {
		fetched[url]++
		return []byte(content[url]), "", nil
	}
	return s, starts, busy, content, fetched
}

const p0URL = "https://subscription.example/nodes"

func changeStore(t *testing.T, s *Server, change func(*managedproxy.Store)) managedproxy.Store {
	t.Helper()
	p, err := managedproxy.Load(s.profile)
	if err != nil {
		t.Fatal(err)
	}
	if change != nil {
		change(&p)
		if err := p.Save(s.profile); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

// putOffFirst puts the first source's update off.
func putOffFirst(t *testing.T, s *Server) {
	t.Helper()
	runScheduledRefresh(t, s)
	if s.deferredProxyRefreshes["source"] == nil {
		t.Fatal("the first source's update was not put off")
	}
}

func userRefresh(t *testing.T, s *Server, action string, in proxyInput) error {
	t.Helper()
	s.mu.Lock()
	version := s.safety.pauseVersion
	s.mu.Unlock()
	s.op.Lock()
	defer s.op.Unlock()
	return s.changeProxy(action, in, &version)
}

// An update that waits holds up no other source, and is not downloaded again
// until its source is due again. Each goes in once the core is idle.
func TestPutOffUpdateHoldsUpNoOtherSource(t *testing.T) {
	s, starts, busy, _, fetched := twoSubscriptions(t, 1)
	for range 6 {
		runScheduledRefresh(t, s)
	}
	if fetched[p0URL] != 1 || fetched[otherURL] != 1 || *starts != 0 {
		t.Fatalf("downloads: %v, %d core starts", fetched, *starts)
	}
	if len(s.deferredProxyRefreshes) != 2 {
		t.Fatalf("%d updates put off, want both", len(s.deferredProxyRefreshes))
	}
	// Past its interval one source is due again; the other still waits.
	s.deferredProxyRefreshes["source"].fetched = time.Now().Add(-2 * time.Hour)
	for range 3 {
		runScheduledRefresh(t, s)
	}
	if fetched[p0URL] != 2 || fetched[otherURL] != 1 || len(s.deferredProxyRefreshes) != 2 {
		t.Fatalf("downloads: %v, %d put off", fetched, len(s.deferredProxyRefreshes))
	}
	*busy = false
	// The check after each one passes: a failed one would hold up the next.
	check := safetyCheckAfterApply
	t.Cleanup(func() { safetyCheckAfterApply = check })
	safetyCheckAfterApply = func(*Server) error { return nil }
	for range 3 {
		runScheduledRefresh(t, s)
	}
	p := changeStore(t, s, nil)
	if *starts != 2 || len(p.Sources[0].Nodes) != 2 || len(p.Sources[1].Nodes) != 2 || len(s.deferredProxyRefreshes) != 0 {
		t.Fatalf("%d core starts, %d and %d nodes, %d still put off", *starts, len(p.Sources[0].Nodes), len(p.Sources[1].Nodes), len(s.deferredProxyRefreshes))
	}
	if fetched[p0URL] != 2 || fetched[otherURL] != 1 {
		t.Fatalf("applying downloaded again: %v", fetched)
	}
}

// Ferry's 12-hour update runs while another source's waits, whether its exits
// changed or not.
func TestPutOffUpdateDoesNotHoldUpFerry(t *testing.T) {
	s, _, _, content, fetched := twoSubscriptions(t, ferryRefreshHours)
	if err := saveFerryState(s.profile, ferryState{Source: "second"}); err != nil {
		t.Fatal(err)
	}
	content[otherURL] = otherNodes
	before := changeStore(t, s, nil).Sources[1].Updated
	putOffFirst(t, s)
	runScheduledRefresh(t, s)
	p := changeStore(t, s, nil)
	if fetched[otherURL] != 1 || !p.Sources[1].Updated.After(before) || s.deferredProxyRefreshes["source"] == nil {
		t.Fatalf("downloads %v, Ferry updated %v, put off %d", fetched, p.Sources[1].Updated, len(s.deferredProxyRefreshes))
	}
}

// What a put-off download holds must never replace newer content: its own
// source's, updated by hand since, or another source's.
func TestPutOffUpdateNeverReplacesNewerContent(t *testing.T) {
	const newest = `proxies: [{name: qa, type: socks5, server: 192.0.2.1, port: 1}, {name: newest, type: socks5, server: 192.0.2.9, port: 1}]`
	t.Run("its own", func(t *testing.T) {
		s, _, busy, content, _ := twoSubscriptions(t, 0)
		putOffFirst(t, s)
		content[p0URL] = newest
		_ = userRefresh(t, s, "refresh", proxyInput{ID: "source"})
		if len(s.deferredProxyRefreshes) != 0 {
			t.Fatal("the older download was kept")
		}
		*busy = false
		for range 3 {
			runScheduledRefresh(t, s)
		}
		if p := changeStore(t, s, nil); p.Sources[0].Nodes[1].Name != "newest" {
			t.Fatalf("the older download replaced the newer nodes: %v", p.Sources[0].Nodes)
		}
	})
	t.Run("another source's", func(t *testing.T) {
		s, _, busy, _, _ := twoSubscriptions(t, 0)
		putOffFirst(t, s)
		_ = userRefresh(t, s, "refresh", proxyInput{ID: "second"})
		*busy = false
		for range 3 {
			runScheduledRefresh(t, s)
		}
		p := changeStore(t, s, nil)
		if len(p.Sources[0].Nodes) != 2 || len(p.Sources[1].Nodes) != 2 {
			t.Fatalf("nodes: %v and %v", p.Sources[0].Nodes, p.Sources[1].Nodes)
		}
	})
	// The job finds out itself: the source was updated after the monitor
	// chose the download, before the job ran.
	t.Run("updated before the job ran", func(t *testing.T) {
		s, starts, _, _, _ := twoSubscriptions(t, 0)
		putOffFirst(t, s)
		d := s.deferredProxyRefreshes["source"]
		changeStore(t, s, func(p *managedproxy.Store) { p.Sources[0].Updated = time.Now() })
		s.op.Lock()
		err := s.changeProxy("refresh", proxyInput{ID: "source", deferred: d}, nil)
		s.op.Unlock()
		if p := changeStore(t, s, nil); err == nil || *starts != 0 || len(p.Sources[0].Nodes) != 1 || len(s.deferredProxyRefreshes) != 0 {
			t.Fatalf("err=%v, %d core starts, %d nodes, %d put off", err, *starts, len(p.Sources[0].Nodes), len(s.deferredProxyRefreshes))
		}
	})
	// A newer download that could not be imported is newer all the same.
	t.Run("newer download refused", func(t *testing.T) {
		s, _, busy, content, _ := twoSubscriptions(t, 0)
		putOffFirst(t, s)
		content[p0URL] = otherNodes // without the exit in use
		if err := userRefresh(t, s, "refresh", proxyInput{ID: "source"}); err == nil {
			t.Fatal("an update without the exit in use was accepted")
		}
		*busy = false
		runScheduledRefresh(t, s)
		if p := changeStore(t, s, nil); len(s.deferredProxyRefreshes) != 0 || len(p.Sources[0].Nodes) != 1 {
			t.Fatalf("%d put off, %d nodes", len(s.deferredProxyRefreshes), len(p.Sources[0].Nodes))
		}
	})
	// A download the user may still confirm is older than one put off since.
	t.Run("waiting for confirmation", func(t *testing.T) {
		s, _, _, content, _ := twoSubscriptions(t, 0)
		content[p0URL] = otherNodes
		if err := userRefresh(t, s, "refresh", proxyInput{ID: "source"}); err == nil || s.pendingProxyRefresh == nil {
			t.Fatalf("err=%v, nothing waits for confirmation", err)
		}
		changeStore(t, s, func(p *managedproxy.Store) { p.Sources[0].Attempted = p.Sources[0].Updated })
		content[p0URL] = spareNodeAdded
		putOffFirst(t, s)
		if s.pendingProxyRefresh != nil {
			t.Fatal("an older download can still be confirmed")
		}
	})
}

// Subscription content is kept only while it can still be applied, and only
// in memory.
func TestPutOffUpdateIsFreedOnceItCannotBeApplied(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, s *Server){
		"source deleted": func(t *testing.T, s *Server) {
			// The full check after it cannot pass: no environment answers.
			_ = userRefresh(t, s, "delete", proxyInput{ID: "second"})
			if p := changeStore(t, s, nil); len(p.Sources) != 1 {
				t.Fatalf("%d sources left", len(p.Sources))
			}
		},
		"link changed": func(t *testing.T, s *Server) {
			if err := userRefresh(t, s, "edit", proxyInput{ID: "second", Name: "second", URL: otherURL + "/new", Interval: 1}); err != nil {
				t.Fatal(err)
			}
		},
		"timed updates off": func(t *testing.T, s *Server) {
			if err := userRefresh(t, s, "edit", proxyInput{ID: "second", Name: "second"}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, _, _, _, _ := twoSubscriptions(t, 1)
			putOffFirst(t, s)
			runScheduledRefresh(t, s)
			if s.deferredProxyRefreshes["second"] == nil {
				t.Fatal("the second source's update was not put off")
			}
			err := filepath.WalkDir(s.profile, func(path string, entry fs.DirEntry, err error) error {
				if err != nil || !entry.Type().IsRegular() {
					return err
				}
				data, err := os.ReadFile(path)
				if err == nil && (bytes.Contains(data, []byte("other-spare")) || bytes.Contains(data, []byte("192.0.2.51"))) {
					t.Errorf("subscription content was written to %s", filepath.Base(path))
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			change(t, s)
			if s.deferredProxyRefreshes["second"] != nil || s.deferredProxyRefreshes["source"] == nil {
				t.Fatalf("still kept: %v", slices.Collect(maps.Keys(s.deferredProxyRefreshes)))
			}
		})
	}
}

// An update whose apply fails is not downloaded, or applied, again at once.
func TestFailedScheduledUpdateWaitsBeforeTheNextDownload(t *testing.T) {
	for _, putOff := range []bool{true, false} {
		s, starts, busy, _, fetched := twoSubscriptions(t, 0)
		if putOff {
			putOffFirst(t, s)
		}
		*busy = false
		startProxyCore = func(context.Context, string, managedproxy.Store) error {
			*starts++
			return errors.New("core did not start")
		}
		for range 4 {
			runScheduledRefresh(t, s)
		}
		if *starts != 1 || fetched[p0URL] != 1 || len(s.deferredProxyRefreshes) != 0 {
			t.Fatalf("put off = %v: %d core starts, %d downloads, %d put off", putOff, *starts, fetched[p0URL], len(s.deferredProxyRefreshes))
		}
		if p := changeStore(t, s, nil); len(p.Sources[0].Nodes) != 1 || time.Since(p.Sources[0].Attempted) > time.Minute {
			t.Fatalf("put off = %v: %d nodes, attempted %v", putOff, len(p.Sources[0].Nodes), p.Sources[0].Attempted)
		}
	}
}

// The core was idle when the monitor looked and is in use when the job runs:
// nothing is cut off, and the next job waits, since each one stops the
// running network monitor.
func TestPutOffUpdateChecksForUseAgainInItsJob(t *testing.T) {
	s, starts, _, _, fetched := twoSubscriptions(t, 0)
	putOffFirst(t, s)
	d := s.deferredProxyRefreshes["source"]
	looks := 0
	proxyCarriesConnections = func(context.Context, string) bool {
		looks++
		return looks > 1
	}
	runScheduledRefresh(t, s)
	if looks != 2 || *starts != 0 || s.deferredProxyRefreshes["source"] != d {
		t.Fatalf("%d looks, %d core starts, kept = %v", looks, *starts, s.deferredProxyRefreshes["source"] == d)
	}
	before := s.jobs.snapshot().ID
	proxyCarriesConnections = func(context.Context, string) bool { return false }
	runScheduledRefresh(t, s)
	if s.jobs.snapshot().ID != before || *starts != 0 {
		t.Fatal("the next job did not wait")
	}
	d.retry = time.Now().Add(-time.Second)
	runScheduledRefresh(t, s)
	if *starts != 1 || fetched[p0URL] != 1 || len(s.deferredProxyRefreshes) != 0 {
		t.Fatalf("%d core starts, %d downloads, %d put off", *starts, fetched[p0URL], len(s.deferredProxyRefreshes))
	}
}

// A cancelled job changed nothing: the download goes in later, without
// another download.
func TestCancelledApplyKeepsThePutOffUpdate(t *testing.T) {
	s, starts, busy, _, fetched := twoSubscriptions(t, 0)
	putOffFirst(t, s)
	*busy = false
	validate := validateProxyCore
	validateProxyCore = func(ctx context.Context, profile string, p managedproxy.Store) error {
		s.jobs.cancelRunning()
		return ctx.Err()
	}
	runScheduledRefresh(t, s)
	if job := s.jobs.snapshot(); !job.Canceled || *starts != 0 || s.deferredProxyRefreshes["source"] == nil {
		t.Fatalf("job %+v, %d core starts, %d put off", job, *starts, len(s.deferredProxyRefreshes))
	}
	validateProxyCore = validate
	runScheduledRefresh(t, s)
	if *starts != 1 || fetched[p0URL] != 1 || len(s.deferredProxyRefreshes) != 0 {
		t.Fatalf("%d core starts, %d downloads, %d put off", *starts, fetched[p0URL], len(s.deferredProxyRefreshes))
	}
}
