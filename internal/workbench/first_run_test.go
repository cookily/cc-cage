package workbench

import (
	"net/http"
	"testing"
)

// Before any account exists, the trusted window on this computer may set up
// the Ferry first run's network (firstRunRoute) and nothing else; another
// client may not, and once the account exists the usual lock applies.
func TestFerryFirstRunRoutesBeforeTheAccount(t *testing.T) {
	s := testServer(t)
	a, err := loadLocalAccount(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.lock)
	s.account = a

	for _, path := range []string{"/api/proxy", "/api/ferry", "/api/status"} {
		if w := desktopRequestForTest(s, "GET", path, nil); w.Code == http.StatusLocked {
			t.Errorf("first run: %s locked for the trusted window", path)
		}
	}
	if w := desktopRequestForTest(s, "POST", "/api/proxy/delay", []byte(`{"node_ids":[]}`)); w.Code == http.StatusLocked {
		t.Error("first run: measuring the relay was locked")
	}
	// Signing in to Ferry, and signing a computer out when the account's
	// computers are all signed in (the 409 dialog).
	for _, path := range []string{"/api/ferry/login", "/api/ferry/devices/revoke"} {
		if w := desktopRequestForTest(s, "POST", path, []byte(`{}`)); w.Code == http.StatusLocked {
			t.Errorf("first run: %s locked for the trusted window", path)
		}
		if w := request(s, "POST", path, s.origin, `{}`, true); w.Code != http.StatusLocked {
			t.Errorf("first run: an untrusted client reached %s: %d", path, w.Code)
		}
	}
	// Everything else waits for the account.
	for _, path := range []string{"/api/settings", "/api/proxy/route", "/api/start"} {
		method := "POST"
		if path == "/api/settings" {
			method = "GET"
		}
		if w := desktopRequestForTest(s, method, path, []byte(`{}`)); w.Code != http.StatusLocked {
			t.Errorf("first run: %s %s answered %d before the account", method, path, w.Code)
		}
	}
	// Another client (no trusted window) gets nothing.
	if w := request(s, "GET", "/api/proxy", "", "", true); w.Code != http.StatusLocked {
		t.Errorf("first run: an untrusted client read the proxy: %d", w.Code)
	}

	// The account exists and is locked: the usual lock.
	if err := a.create("张三", "ferry-password-1", ""); err != nil {
		t.Fatal(err)
	}
	a.lock()
	if w := desktopRequestForTest(s, "GET", "/api/proxy", nil); w.Code != http.StatusLocked {
		t.Errorf("a locked account's proxy was read: %d", w.Code)
	}
	for _, path := range []string{"/api/ferry/login", "/api/ferry/devices/revoke"} {
		if w := desktopRequestForTest(s, "POST", path, []byte(`{}`)); w.Code != http.StatusLocked {
			t.Errorf("a locked account reached %s: %d", path, w.Code)
		}
	}
}
