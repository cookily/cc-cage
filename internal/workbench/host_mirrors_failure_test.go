package workbench

import (
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
)

// Every mirror is reached through the selected node: when none answers, the
// dialog says it is the node, not 「连接失败」 three times (2026-11-30).
func TestMirrorFailureNamesTheNode(t *testing.T) {
	s := testServer(t)
	failed := []mirrorSample{{ID: "nju", Error: mirrorConnectFailed}, {ID: "ustc", Error: mirrorConnectFailed}, {ID: "official", Error: mirrorConnectFailed}}
	f := s.mirrorFailure(failed, time.Now())
	if f == nil || f.Lead != "测量软件源速度失败" || !strings.Contains(f.Reason, "所选节点") || f.Next == "" {
		t.Fatalf("all failed: %+v", f)
	}
	if !strings.Contains(f.Error(), "解决建议") {
		t.Fatalf("message: %q", f.Error())
	}
	mixed := append([]mirrorSample{}, failed...)
	mixed[2] = mirrorSample{ID: "official", BytesPerSecond: 900 << 10}
	if f := s.mirrorFailure(mixed, time.Now()); f != nil {
		t.Fatalf("one mirror answered, so the node works: %+v", f)
	}
	http429 := append([]mirrorSample{}, failed...)
	http429[0].Error = "HTTP 429"
	if f := s.mirrorFailure(http429, time.Now()); f != nil {
		t.Fatalf("a mirror's own answer is not the node: %+v", f)
	}
}

// The core's own record of the failed dial gives the reason, as in the
// customer's and the live test's log (cage-dial-failure=connect/refused).
func TestMirrorFailureUsesTheCoreDialRecord(t *testing.T) {
	s := testServer(t)
	store := diagnostics.New(t.TempDir())
	previous := diagnostics.Default()
	diagnostics.SetDefault(store)
	t.Cleanup(func() { diagnostics.SetDefault(previous) })
	since := time.Now().Add(-time.Second)
	for range 3 {
		if err := store.Record("warn", "proxy", "cage-dial-failure=connect/refused hop=single"); err != nil {
			t.Fatal(err)
		}
	}
	failed := []mirrorSample{{ID: "nju", Error: mirrorConnectFailed}, {ID: "official", Error: mirrorConnectFailed}}
	f := s.mirrorFailure(failed, since)
	if f == nil || !strings.Contains(f.Reason, "拒绝了连接") || f.Lead != "测量软件源速度失败" {
		t.Fatalf("core record: %+v", f)
	}
}
