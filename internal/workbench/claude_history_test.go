package workbench

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestDedupeDiscoveredFollowsOneCopy(t *testing.T) {
	ready := strings.Repeat("a", 24)
	list := claudeAccountList{Accounts: []claudeAccount{{ID: ready, Source: "managed", Status: "ready", Email: "a@example.org"}}}
	id := "11111111-1111-4111-8111-111111111111"
	home := "/home/u/.claude"
	account := "/home/u/.local/share/workbench/claude-accounts/" + ready + "/config"
	copies := []terminalConversation{{CLIID: id, Config: home, Title: "default"}, {CLIID: id, Config: account, Title: "account"}}
	other := terminalConversation{CLIID: "22222222-2222-4222-8222-222222222222", Config: home}

	got := dedupeDiscovered(append(append([]terminalConversation{}, copies...), other), nil, list)
	if len(got) != 2 || got[0].Config != account || got[1].CLIID != other.CLIID {
		t.Fatalf("new conversation should follow the account that can run it: %+v", got)
	}
	record := &mobileRecord{GuestConfig: home}
	got = dedupeDiscovered(copies, map[string]*mobileRecord{id: record}, list)
	if len(got) != 1 || got[0].Config != home {
		t.Fatalf("a known conversation keeps its directory: %+v", got)
	}
	running := append([]terminalConversation{}, copies...)
	running[0].Running = true
	if got = dedupeDiscovered(running, map[string]*mobileRecord{id: {GuestConfig: account}}, list); got[0].Config != home {
		t.Fatalf("the running copy wins: %+v", got)
	}
	// Among accounts, the one in rotation is followed, as the allocator would.
	enabled := strings.Repeat("e", 24)
	inRotation := list
	inRotation.Accounts = append([]claudeAccount{}, list.Accounts...)
	inRotation.Accounts = append(inRotation.Accounts, claudeAccount{ID: enabled, Source: "managed", Status: "ready", Email: "e@example.org", Enabled: true})
	both := []terminalConversation{copies[1], {CLIID: id, Config: "/home/u/.local/share/workbench/claude-accounts/" + enabled + "/config"}}
	if got = dedupeDiscovered(both, nil, inRotation); !strings.Contains(got[0].Config, enabled) {
		t.Fatalf("the account in rotation is followed: %+v", got)
	}
	single := []terminalConversation{other}
	if got = dedupeDiscovered(single, nil, list); len(got) != 1 {
		t.Fatal(got)
	}
}

func TestClaudeHistorySwitchAndSync(t *testing.T) {
	s := testServer(t)
	shared, separate, shell := strings.Repeat("a", 24), strings.Repeat("b", 24), strings.Repeat("c", 24)
	list := claudeAccountList{Accounts: []claudeAccount{
		{ID: shared, Source: "managed", Status: "ready", Email: "a@example.org"},
		{ID: separate, Source: "managed", Status: "ready", Email: "b@example.org", HistoryIsolated: true},
		{ID: shell, Source: "default", Status: "ready", Email: "c@example.org"},
	}}
	if err := s.saveClaudeAccounts(list); err != nil {
		t.Fatal(err)
	}
	var calls []string
	fail := false
	s.claudeAccounts.historyCommand = func(_ context.Context, mode string, guests []string) (map[string]string, error) {
		calls = append(calls, mode+" "+strings.Join(guests, " "))
		result := map[string]string{}
		for _, guest := range guests {
			switch {
			case fail:
				result[guest] = "failed"
			case mode == "history-isolate":
				result[guest] = "isolated"
			default:
				result[guest] = "shared"
			}
		}
		return result, nil
	}
	on, off := true, false
	if err := s.setClaudeHistory(context.Background(), shared, &on); err == nil || !strings.Contains(err.Error(), "请先启动环境") {
		t.Fatalf("switch without a running environment: %v", err)
	}
	s.ready = true
	if err := s.setClaudeHistory(context.Background(), shell, &on); err == nil {
		t.Fatal("the shell login has no folders of its own to keep separate")
	}
	if err := s.setClaudeHistory(context.Background(), shared, &on); err != nil {
		t.Fatal(err)
	}
	fail = true
	if err := s.setClaudeHistory(context.Background(), separate, &off); err == nil || !strings.Contains(err.Error(), "仍在使用") {
		t.Fatalf("a folder still in use: %v", err)
	}
	fail = false
	got, err := s.loadClaudeAccounts()
	if err != nil || !got.find(shared).HistoryIsolated || !got.find(separate).HistoryIsolated {
		t.Fatalf("switch state: %+v %v", got.Accounts, err)
	}
	if err := s.setClaudeHistory(context.Background(), separate, &off); err != nil {
		t.Fatal(err)
	}
	calls = nil
	s.syncSharedHistory()
	if strings.Join(calls, "|") != "history-share "+separate+"|history-isolate "+shared && strings.Join(calls, "|") != "history-isolate "+shared+"|history-share "+separate {
		t.Fatalf("sync calls: %q", calls)
	}
	s.claudeAccounts.historyCommand = func(context.Context, string, []string) (map[string]string, error) {
		return nil, errors.New("unknown operation")
	}
	s.syncSharedHistory() // an older guest component only logs
}
