package workbench

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
)

// Claude Code lists and resumes a conversation only from the directory it
// ran in. With one shared history, the directory is what still separates
// conversations: a customer's sessions from `cage run claude` ran in the
// environment folder and never showed in their project (2026-11-30).

// conversationRoots maps the guest path of every folder a conversation can
// belong to (authorized projects and the environment folder) to its host
// path. The environment folder is reported separately.
func (s *Server) conversationRoots() (map[string]string, string, error) {
	paths, err := s.projectPaths()
	if err != nil {
		return nil, "", err
	}
	roots := make(map[string]string, len(paths)+1)
	for _, path := range paths {
		roots[guestPath(path)] = path
	}
	transfer := s.environmentDir()
	if transfer != "" {
		roots[guestPath(transfer)] = transfer
	}
	return roots, transfer, nil
}

// discoverAllConversations reads every account's history for these roots
// and keeps one entry per conversation.
func (s *Server) discoverAllConversations(ctx context.Context, roots map[string]string) ([]terminalConversation, claudeAccountList, error) {
	s.claudeAccounts.mu.Lock()
	list, err := s.loadClaudeAccounts()
	s.claudeAccounts.mu.Unlock()
	if err != nil {
		return nil, list, err
	}
	accounts := []string{"default"}
	for _, a := range list.Accounts {
		if a.guestID() != "default" {
			accounts = append(accounts, a.guestID())
		}
	}
	var found []terminalConversation
	if err := s.runCLIChannel(ctx, "discover", map[string]any{"accounts": accounts, "workspaces": roots, "fresh": true}, &found); err != nil {
		return nil, list, err
	}
	// The account shown follows the workbench's record of where each ran
	// (2026-11-30: a conversation fake-b made showed as #01's).
	known, err := s.conversationRecords()
	if err != nil {
		return nil, list, err
	}
	return dedupeDiscovered(found, known, list), list, nil
}

// hostDirectory maps a conversation's guest directory back to the host,
// through the deepest root that contains it.
func hostDirectory(roots map[string]string, guest string) string {
	best := ""
	for root := range roots {
		if cliWorkspaceWithin(guest, root) && len(root) > len(best) {
			best = root
		}
	}
	if best == "" {
		return ""
	}
	rest := strings.TrimPrefix(strings.TrimPrefix(guest, best), "/")
	if rest == "" {
		return roots[best]
	}
	return filepath.Join(roots[best], filepath.FromSlash(rest))
}

// locateConversation finds where a conversation ran, for `cage claude
// --resume <id>` started in another directory. Only a folder Cage can open
// (an authorized project or the environment folder) is returned.
func (s *Server) locateConversation(ctx context.Context, id string) (hostDir, guestDir string, inTransfer bool) {
	roots, transfer, err := s.conversationRoots()
	if err != nil {
		return "", "", false
	}
	s.claudeAccounts.mu.Lock()
	list, err := s.loadClaudeAccounts()
	s.claudeAccounts.mu.Unlock()
	if err != nil {
		return "", "", false
	}
	accounts := []string{"default"}
	for _, a := range list.Accounts {
		if a.guestID() != "default" {
			accounts = append(accounts, a.guestID())
		}
	}
	var found struct {
		Workspace string `json:"workspace"`
	}
	if err := s.runCLIChannel(ctx, "locate", map[string]any{"cli_id": id, "accounts": accounts}, &found); err != nil || found.Workspace == "" {
		return "", "", false
	}
	hostDir = hostDirectory(roots, found.Workspace)
	if hostDir == "" {
		return "", "", false
	}
	return hostDir, found.Workspace, transfer != "" && cage.StorageContains(transfer, hostDir)
}

// cliSessionsCommand prints the recent conversations of every folder and
// account (`cage account sessions`), with the command that resumes one.
func (s *Server) cliSessionsCommand(ctx context.Context, c *hostCLIConn) error {
	roots, _, err := s.conversationRoots()
	if err != nil {
		return err
	}
	found, list, err := s.discoverAllConversations(ctx, roots)
	if err != nil {
		return err
	}
	sort.Slice(found, func(i, j int) bool { return found[i].UpdatedAt > found[j].UpdatedAt })
	const shown = 50
	var b strings.Builder
	if len(found) == 0 {
		b.WriteString("没有找到 Claude Code 会话。\n")
	} else {
		table := tabwriter.NewWriter(&b, 0, 4, 2, ' ', 0)
		fmt.Fprintln(table, "更新时间\t会话 ID\t账号\t目录\t标题")
		for i, item := range found {
			if i == shown {
				break
			}
			account := "—"
			if selection, _ := matchDiscoveredAccount(list, item.Config); selection.ID != "" {
				if a := list.find(selection.ID); a != nil {
					account = claudeAccountShownName(*a)
				}
			}
			title := strings.Join(strings.Fields(item.Title), " ")
			if utf8.RuneCountInString(title) > 40 {
				title = string([]rune(title)[:40]) + "…"
			}
			updated := time.Unix(int64(item.UpdatedAt), 0).Format("01-02 15:04")
			fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\n", updated, item.CLIID, account, hostDirectory(roots, item.Workspace), title)
		}
		table.Flush()
		if len(found) > shown {
			fmt.Fprintf(&b, "只列出最近 %d 个，共 %d 个。\n", shown, len(found))
		}
		b.WriteString("接回一个会话：cage claude --resume <会话 ID>\n")
	}
	if _, err := (hostCLIOutput{c, 'o'}).Write([]byte(b.String())); err != nil {
		return err
	}
	return c.event(hostCLIEvent{Type: "exit"})
}
