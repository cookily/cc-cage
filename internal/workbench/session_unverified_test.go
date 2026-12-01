package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// discoveringGuest answers the guest's control session: a session listing
// gets found, anything else nothing.
type discoveringGuest struct {
	mu    sync.Mutex
	buf   []byte
	conn  *guestSessionConn
	found []map[string]any
}

func (g *discoveringGuest) Close() error { return nil }

func (g *discoveringGuest) Write(p []byte) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.buf = append(g.buf, p...)
	for {
		i := bytes.IndexByte(g.buf, '\n')
		if i < 0 {
			return len(p), nil
		}
		fields := strings.Fields(string(g.buf[:i]))
		if len(fields) < 3 { // A cancellation.
			g.buf = g.buf[i+1:]
			continue
		}
		var id uint64
		var script, input int
		fmt.Sscan(fields[1], &id)
		fmt.Sscan(fields[2], &script)
		if len(fields) > 3 {
			fmt.Sscan(fields[3], &input)
		}
		if len(g.buf) < i+1+script+input {
			return len(p), nil
		}
		text := string(g.buf[i+1 : i+1+script])
		g.buf = g.buf[i+1+script+input:]
		var out []byte
		if strings.Contains(text, "discover") {
			out, _ = json.Marshal(g.found)
		}
		go func() {
			g.conn.mu.Lock()
			reply := g.conn.waiting[id]
			delete(g.conn.waiting, id)
			g.conn.mu.Unlock()
			if reply != nil {
				reply <- guestSessionReply{stdout: out}
			}
		}()
	}
}

func discoverWith(t *testing.T, s *Server) *discoveringGuest {
	t.Helper()
	guest := &discoveringGuest{}
	guest.conn = &guestSessionConn{cancel: func() {}, stdin: guest, waiting: map[uint64]chan guestSessionReply{}, ended: make(chan struct{})}
	s.link().session.conn = guest.conn
	t.Cleanup(func() { close(guest.conn.ended) })
	s.terminals.sessions = nil
	s.ready = true
	s.browserControl = browserClientForTest(t, s, browserTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"tabs":[]}`))}, nil
	}))
	return guest
}

func discovered(cli, config, workspace string, unverified bool) map[string]any {
	return map[string]any{"cli_id": cli, "config": config, "workspace": workspace, "title": "t",
		"updated_at": float64(time.Now().Unix()), "unverified": unverified}
}

// A session that could not be checked may still work in the project, so the
// project stays, and the session is not shown as ended (review R4).
func TestUncheckedSessionKeepsItsProject(t *testing.T) {
	const home = "/home/cage/.claude"
	for name, tc := range map[string]struct {
		prepare    func(*testing.T, *Server, string)
		unverified bool
		status     int
	}{
		"checked":     {nil, false, 200},
		"not checked": {nil, true, 409},
		"not checked, archived in the workbench": {func(t *testing.T, s *Server, id string) {
			record, err := s.mobileCLI.record(s.profile, id)
			if err != nil {
				t.Fatal(err)
			}
			record.Archived = true
			if err := writePrivate(mobileRecordPath(s.profile, id), record); err != nil {
				t.Fatal(err)
			}
		}, true, 409},
	} {
		t.Run(name, func(t *testing.T) {
			s, id, project := metadataFixture(t)
			guest := discoverWith(t, s)
			record, err := s.mobileCLI.record(s.profile, id)
			if err != nil {
				t.Fatal(err)
			}
			if tc.prepare != nil {
				tc.prepare(t, s, id)
			}
			guest.found = []map[string]any{discovered(record.CLIID, home, guestPath(project), tc.unverified)}
			w := desktopRequestForTest(s, "POST", "/api/projects/remove", []byte(fmt.Sprintf(`{"workspace":%q}`, project)))
			paths, err := s.projectPaths()
			if err != nil {
				t.Fatal(err)
			}
			if w.Code != tc.status || slices.Contains(paths, project) != (tc.status == 409) {
				t.Fatalf("status %d, project kept %v: %s", w.Code, slices.Contains(paths, project), w.Body)
			}
			if tc.status == 409 && tc.prepare == nil {
				list, err := s.mobileCLI.summaries(s.profile, map[string]bool{project: true}, false)
				if err != nil || len(list) != 1 || !list[0].Unverified || list[0].Running {
					t.Fatalf("%+v %v", list, err)
				}
			}
		})
	}
}

// The copy that is followed was checked; the conversation can still run as
// the one that was not.
func TestUncheckedCopyIsNotHiddenByAnotherAccounts(t *testing.T) {
	s, id, project := metadataFixture(t)
	guest := discoverWith(t, s)
	record, err := s.mobileCLI.record(s.profile, id)
	if err != nil {
		t.Fatal(err)
	}
	a := "/home/cage/.local/share/workbench/claude-accounts/" + strings.Repeat("a", 24) + "/config"
	guest.found = []map[string]any{
		discovered(record.CLIID, "/home/cage/.claude", guestPath(project), false),
		discovered(record.CLIID, a, guestPath(project), true),
	}
	if _, err := s.mobileCLI.summaries(s.profile, map[string]bool{project: true}, false); err != nil {
		t.Fatal(err)
	}
	if err := s.discoverTerminalConversations(context.Background(), []string{project}); err != nil {
		t.Fatal(err)
	}
	if !s.mobileCLI.unverified[id] || !s.mobileCLI.unchecked[project] {
		t.Fatalf("unverified %v, unchecked %v", s.mobileCLI.unverified, s.mobileCLI.unchecked)
	}
}

// `cage claude --resume` picks no account while a copy could not be checked:
// it may run there, with that account's login and exit (review R5).
func TestResumeStopsWhenACopyCouldNotBeChecked(t *testing.T) {
	a, b := strings.Repeat("a", 24), strings.Repeat("b", 24)
	config := func(id string) string {
		return "/home/cage/.local/share/workbench/claude-accounts/" + id + "/config"
	}
	for _, unverified := range []bool{false, true} {
		t.Run(fmt.Sprintf("unverified %v", unverified), func(t *testing.T) {
			s, _, project := metadataFixture(t)
			guest := discoverWith(t, s)
			if err := s.saveClaudeAccounts(claudeAccountList{Accounts: []claudeAccount{
				{ID: a, Source: "managed", Status: "ready", Enabled: true, Email: "a@example.test", Organization: "org-a"},
				{ID: b, Source: "managed", Status: "ready", Enabled: true, Email: "b@example.test", Organization: "org-b"},
			}}); err != nil {
				t.Fatal(err)
			}
			cli := uuid.NewString()
			guest.found = []map[string]any{
				discovered(cli, config(a), guestPath(project), false),
				discovered(cli, config(b), guestPath(project), unverified),
				// Another conversation of the account matters to nothing here.
				discovered(uuid.NewString(), config(b), guestPath(project), true),
			}
			same := guest.found[0]["updated_at"]
			guest.found[1]["updated_at"] = same
			picked, err := s.hostCLIHistoryAccount(context.Background(), []string{"--resume", cli}, project, guestPath(project))
			if unverified {
				if !errors.Is(err, errResumeUnverified) {
					t.Fatalf("picked %q, %v", picked.ID, err)
				}
			} else if err != nil || picked.ID != a {
				t.Fatalf("picked %q, %v", picked.ID, err)
			}
		})
	}
}

// A deleted account's folder can still hold a login that works, and no
// account says which exit it uses: its sessions don't start (review R9).
func TestConversationOfADeletedAccountDoesNotStart(t *testing.T) {
	s, _, project := metadataFixture(t)
	guest := discoverWith(t, s)
	if err := s.saveClaudeAccounts(claudeAccountList{Accounts: []claudeAccount{
		{ID: strings.Repeat("b", 24), Source: "managed", Status: "ready", Enabled: true, Email: "b@example.test", Organization: "o"},
	}}); err != nil {
		t.Fatal(err)
	}
	gone, shared := uuid.NewString(), uuid.NewString()
	guest.found = []map[string]any{
		discovered(gone, "/home/cage/.local/share/workbench/claude-accounts/"+strings.Repeat("d", 24)+"/config", guestPath(project), false),
		discovered(shared, "/home/cage/.claude", guestPath(project), false),
	}
	if _, err := s.mobileCLI.summaries(s.profile, map[string]bool{project: true}, false); err != nil {
		t.Fatal(err)
	}
	if err := s.discoverTerminalConversations(context.Background(), []string{project}); err != nil {
		t.Fatal(err)
	}
	records, err := s.conversationRecords()
	if err != nil || records[gone] == nil || records[shared] == nil {
		t.Fatal(records, err)
	}
	if script, _, err := s.prepareTerminalConversation(project, records[gone].Account, records[gone].ID, nil); !errors.Is(err, errConversationAccountDeleted) {
		t.Fatalf("%v: %.200s", err, script)
	}
	if _, _, err := s.prepareTerminalConversation(project, records[shared].Account, records[shared].ID, nil); err != nil {
		t.Fatalf("the default folder's session: %v", err)
	}
}

// Whether checks need no network is always said, whatever a login shell in
// the environment sets.
func TestChannelAlwaysSaysWhetherAccountExitsExist(t *testing.T) {
	s := testServer(t)
	want := "env ACCOUNT_EXITS=none "
	if s.accountDesktopsSupported() {
		want = "env ACCOUNT_EXITS=supported "
	}
	if got := s.cliChannelEnvironment(); got != want {
		t.Fatalf("%q, want %q", got, want)
	}
}
