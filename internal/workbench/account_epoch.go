package workbench

import "net/http"

// accountEpochKey carries the unlock epoch admitted by the HTTP handler.
// Operations must not gain authority from a later unlock while waiting.
type accountEpochKey struct{}

// firstRunRoute: what the Ferry first run does before any account exists
// (2026-11-30), so the account is made with a Ferry password Ferry has just
// accepted: the relay subscription is downloaded, applied and measured, and
// Ferry signed in to through it, its exits imported; when all the computers
// the account may use are signed in, one is signed out (the 409 dialog,
// ferry_revoke.go). Only the trusted window
// on this computer, and only while no account exists (see the gate in
// server.go); there is no user data yet for the account to guard.
func firstRunRoute(r *http.Request) bool {
	switch r.Method + " " + r.URL.Path {
	case "GET /api/status", "GET /api/proxy", "GET /api/ferry",
		"POST /api/proxy/import", "POST /api/proxy/edit", "POST /api/proxy/refresh",
		"POST /api/proxy/select", "POST /api/proxy/delay", "POST /api/ferry/login",
		"POST /api/ferry/devices/revoke":
		return true
	}
	return false
}
