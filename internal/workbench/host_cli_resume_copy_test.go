package workbench

import (
	"strings"
	"testing"
)

// `cage claude --resume <id>` under the shared history: the one conversation
// shows under ~/.claude and every account, equally recent. The shell copy,
// first in the list, must not decide (2026-11-30: it resumed on the shell,
// which had no login).
func TestResumeCopyUnderSharedHistory(t *testing.T) {
	a, b := strings.Repeat("a", 24), strings.Repeat("b", 24)
	list := claudeAccountList{Accounts: []claudeAccount{
		{ID: a, Source: "managed", Status: "ready", Enabled: true, Email: "a@example.org"},
		{ID: b, Source: "managed", Status: "ready", Enabled: true, Email: "b@example.org"},
	}}
	id := "de33064d-1111-4111-8111-111111111111"
	home := "/home/u/.claude"
	configA := "/home/u/.local/share/workbench/claude-accounts/" + a + "/config"
	configB := "/home/u/.local/share/workbench/claude-accounts/" + b + "/config"
	copies := []terminalConversation{{CLIID: id, Config: home, UpdatedAt: 100}, {CLIID: id, Config: configA, UpdatedAt: 100}, {CLIID: id, Config: configB, UpdatedAt: 100}}

	pick := resumeCopy(copies, copies[0], nil, list)
	if selection, _ := matchDiscoveredAccount(list, pick.Config); selection.ID == "" {
		t.Fatalf("a managed account resumes it, not the shell: %+v", pick)
	}
	// The workbench's record of where it ran decides.
	if pick = resumeCopy(copies, copies[0], &mobileRecord{GuestConfig: configB}, list); pick.Config != configB {
		t.Fatalf("the record's account resumes it: %+v", pick)
	}
	// An account kept apart has its own, newer copy: that one, alone.
	own := terminalConversation{CLIID: id, Config: configB, UpdatedAt: 200}
	if pick = resumeCopy(append(copies[:2:2], own), own, nil, list); pick.Config != configB {
		t.Fatalf("the newest copy: %+v", pick)
	}
	// Only the shell's copy: it stays the shell's (the caller lets the
	// default account take it when the shell has no login).
	if pick = resumeCopy(copies[:1], copies[0], nil, list); pick.Config != home {
		t.Fatalf("a single copy: %+v", pick)
	}
}
