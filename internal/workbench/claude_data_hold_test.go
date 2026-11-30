package workbench

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A restore moves ~/.claude and the account folders: nothing may read or
// mount them meanwhile (11-30: account folders came back seconds after a
// reset and the restore skipped them).
func TestHoldClaudeDataKeepsAccountCommandsOff(t *testing.T) {
	s := &Server{}
	m := &s.claudeAccounts
	running := &claudeUsageCall{done: make(chan struct{})}
	m.usageActive = map[string]*claudeUsageCall{"subject": running}

	held := make(chan func())
	go func() { held <- s.holdClaudeData(context.Background()) }()
	select {
	case <-held:
		t.Fatal("the hold began while a quota check was still running")
	case <-time.After(150 * time.Millisecond):
	}
	if err := m.dataMoving(); !errors.Is(err, errClaudeDataMoving) {
		t.Fatalf("an account read during the hold = %v, want it refused", err)
	}
	m.mu.Lock()
	delete(m.usageActive, "subject")
	m.mu.Unlock()
	release := <-held

	synced := make(chan struct{})
	go func() {
		m.historyMu.Lock()
		close(synced)
		m.historyMu.Unlock()
	}()
	select {
	case <-synced:
		t.Fatal("the history sync ran during the hold")
	case <-time.After(50 * time.Millisecond):
	}
	select {
	case m.defaultGate <- struct{}{}:
		t.Fatal("a shell login read could start during the hold")
	default:
	}

	release()
	<-synced
	if err := m.dataMoving(); err != nil {
		t.Fatalf("an account read after the hold = %v", err)
	}
	select {
	case m.defaultGate <- struct{}{}:
		<-m.defaultGate
	default:
		t.Fatal("the shell login gate stayed taken after the hold")
	}
}
