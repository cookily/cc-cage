package workbench

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"
)

// fastChangeConfirm removes the pause between the two reads that confirm an
// account change, and restores it after the test.
func fastChangeConfirm(t *testing.T) {
	t.Helper()
	previous := claudeChangeConfirmDelay
	claudeChangeConfirmDelay = 0
	t.Cleanup(func() { claudeChangeConfirmDelay = previous })
}

func misreadAccount(t *testing.T, s *Server, id string) claudeAccount {
	t.Helper()
	s.claudeAccounts.mu.Lock()
	defer s.claudeAccounts.mu.Unlock()
	list, err := s.loadClaudeAccounts()
	if err != nil {
		t.Fatal(err)
	}
	a := list.find(id)
	if a == nil {
		t.Fatalf("account %s missing", id)
	}
	return *a
}

// The customer's account left allocation after one usage check read no
// identity (2026-11-30). Only two complete reads of another account change it.
func TestUsageMisreadsKeepTheAccountReady(t *testing.T) {
	fastChangeConfirm(t)
	s, list := usageServer(t, 1)
	id := list.Accounts[0].ID
	email := id + "@example.org"
	var usage atomic.Value
	s.claudeAccounts.usageProbe = func(context.Context, string, string) (claudeGuestSnapshot, error) {
		return usage.Load().(claudeGuestSnapshot), nil
	}
	var second atomic.Value
	second.Store(claudeGuestSnapshot{LoggedIn: true, Email: email})
	s.claudeAccounts.probe = func(context.Context, string) (claudeGuestSnapshot, error) {
		return second.Load().(claudeGuestSnapshot), nil
	}
	refresh := func() claudeAccount {
		t.Helper()
		w := request(s, "POST", "/api/claude-accounts", s.origin, `{"action":"refresh","id":"`+id+`"}`, true)
		s.activities.Wait()
		if w.Code != 200 {
			t.Fatalf("refresh %d: %s", w.Code, w.Body)
		}
		return misreadAccount(t, s, id)
	}
	for _, c := range []struct {
		name           string
		reading        claudeGuestSnapshot
		recheck        claudeGuestSnapshot
		status, reason string
		account        string
	}{
		{"signed out before the query", claudeGuestSnapshot{UsageStatus: "unverified", Reason: "not_logged_in", Stage: "before"}, claudeGuestSnapshot{LoggedIn: true, Email: email}, "unverified", "not_logged_in", "ready"},
		{"usage without an email", claudeGuestSnapshot{UsageStatus: "reported", LoggedIn: true}, claudeGuestSnapshot{LoggedIn: true, Email: email}, "unverified", "missing_email", "ready"},
		// An older guest component reports every failed read as a change.
		{"legacy change, recheck names the account", claudeGuestSnapshot{UsageStatus: "identity_changed"}, claudeGuestSnapshot{LoggedIn: true, Email: email}, "unverified", "unconfirmed", "ready"},
		{"change, recheck signed out", claudeGuestSnapshot{UsageStatus: "identity_changed", Reason: "other_account"}, claudeGuestSnapshot{}, "unverified", "not_logged_in", "ready"},
		{"change confirmed by a second read", claudeGuestSnapshot{UsageStatus: "identity_changed", Reason: "other_account", Stage: "after"}, claudeGuestSnapshot{LoggedIn: true, Email: "other@example.org"}, "identity_changed", "other_account", "changed"},
	} {
		usage.Store(c.reading)
		second.Store(c.recheck)
		a := refresh()
		if a.UsageStatus != c.status || a.UsageReason != c.reason || a.Status != c.account {
			t.Fatalf("%s: usage %q reason %q status %q, want %q %q %q", c.name, a.UsageStatus, a.UsageReason, a.Status, c.status, c.reason, c.account)
		}
	}
}

// The refresh that observes an account confirms a sign-out or another
// account with a second read before taking it out of allocation.
func TestRefreshMisreadIsRecheckedBeforeDemotion(t *testing.T) {
	fastChangeConfirm(t)
	s, list := usageServer(t, 1)
	id := list.Accounts[0].ID
	email := id + "@example.org"
	var reads atomic.Int32
	var signedOut atomic.Int32 // reads that come back signed out
	s.claudeAccounts.probe = func(context.Context, string) (claudeGuestSnapshot, error) {
		if reads.Add(1) <= signedOut.Load() {
			return claudeGuestSnapshot{}, nil
		}
		return claudeGuestSnapshot{LoggedIn: true, Email: email}, nil
	}
	signedOut.Store(1)
	if err := s.refreshClaudeAccount(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if a := misreadAccount(t, s, id); a.Status != "ready" || reads.Load() != 2 {
		t.Fatalf("one misread demoted the account: %q after %d reads", a.Status, reads.Load())
	}
	reads.Store(0)
	signedOut.Store(2)
	if err := s.refreshClaudeAccount(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if a := misreadAccount(t, s, id); a.Status != "signed_out" {
		t.Fatalf("two sign-out reads left %q", a.Status)
	}
}

// Accounts outside allocation are rechecked in the background when a read
// took them out, without the account panel open.
func TestBackgroundRecheckRestoresAMisreadAccount(t *testing.T) {
	s, list := usageServer(t, 2)
	list.Accounts[0].Enabled, list.Accounts[0].Status = false, "changed"
	list.Accounts[1].Enabled = false // ready and not allocated: not read
	if err := s.saveClaudeAccounts(list); err != nil {
		t.Fatal(err)
	}
	var reads atomic.Int32
	probe := s.claudeAccounts.probe
	s.claudeAccounts.probe = func(ctx context.Context, id string) (claudeGuestSnapshot, error) {
		reads.Add(1)
		if id == list.Accounts[1].ID {
			t.Error("a ready account outside allocation was read")
		}
		return probe(ctx, id)
	}
	s.recheckClaudeAccounts()
	s.activities.Wait()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if misreadAccount(t, s, list.Accounts[0].ID).Status == "ready" {
			break
		}
	}
	if a := misreadAccount(t, s, list.Accounts[0].ID); a.Status != "ready" || reads.Load() != 1 {
		t.Fatalf("background recheck: %q after %d reads", a.Status, reads.Load())
	}
	var view claudePanel
	w := request(s, "GET", "/api/claude-accounts", s.origin, "", true)
	if json.Unmarshal(w.Body.Bytes(), &view) != nil || len(view.Accounts) != 2 {
		t.Fatalf("panel: %s", w.Body)
	}
}

func TestClaudePollIntervals(t *testing.T) {
	for _, c := range []struct {
		name       string
		account    claudeAccount
		background bool
		interval   time.Duration
		polled     bool
	}{
		{"panel, ready in allocation", claudeAccount{Status: "ready", Enabled: true, Source: "managed"}, false, time.Minute, true},
		{"background, ready in allocation", claudeAccount{Status: "ready", Enabled: true, Source: "managed"}, true, claudeBackgroundReadyRecheck, true},
		{"ready outside allocation", claudeAccount{Status: "ready", Source: "managed"}, true, 0, false},
		{"panel, changed outside allocation", claudeAccount{Status: "changed", Source: "managed"}, false, claudeIdleRecheck, true},
		{"background, changed", claudeAccount{Status: "changed", Enabled: true, Source: "managed"}, true, claudeBackgroundRecheck, true},
		{"background, signed-out shell login", claudeAccount{Status: "signed_out", Source: "default"}, true, claudeBackgroundRecheck, true},
		{"panel, ready shell login", claudeAccount{Status: "ready", Enabled: true, Source: "default"}, false, 0, false},
		{"Desktop only", claudeAccount{Status: "signed_out", CodeUnlinked: true}, true, 0, false},
	} {
		interval, polled := claudePollInterval(c.account, c.background)
		if interval != c.interval || polled != c.polled {
			t.Errorf("%s: %v %t, want %v %t", c.name, interval, polled, c.interval, c.polled)
		}
	}
}

// A ready shell login read once as signed out is read again first.
func TestShellLoginMisreadIsRechecked(t *testing.T) {
	fastChangeConfirm(t)
	s, _ := usageServer(t, 0)
	person := claudeGuestSnapshot{LoggedIn: true, Email: "shell@example.org", Organization: "home"}
	var reads atomic.Int32
	var signedOut atomic.Int32
	s.claudeAccounts.probe = func(context.Context, string) (claudeGuestSnapshot, error) {
		if reads.Add(1) <= signedOut.Load() {
			return claudeGuestSnapshot{}, nil
		}
		return person, nil
	}
	if _, _, err := s.inspectClaudeDefault(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	reads.Store(0)
	signedOut.Store(1)
	if _, _, err := s.inspectClaudeDefault(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	list, err := s.loadClaudeAccounts()
	if err != nil || len(list.Accounts) != 1 || list.Accounts[0].Status != "ready" || reads.Load() != 2 {
		t.Fatalf("one misread changed the shell login: %+v %v after %d reads", list.Accounts, err, reads.Load())
	}
}
