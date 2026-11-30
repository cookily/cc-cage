package workbench

// Upstream #1183: after an unclean exit the profile keeps the dead
// controller's control.json. A launcher polling while the next controller
// starts must not read that record and give up on its 401 (cage-4d's repro).
// It connects only to the port this test's own controller takes.

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestRestartAfterForcedExitIgnoresTheDeadRecord(t *testing.T) {
	profile := t.TempDir()
	config := filepath.Join(profile, "config.json")
	exe, _ := os.Executable()
	start := func() *exec.Cmd {
		cmd := exec.Command(exe, "-test.run=^TestServeShutdownHandoff$", "-test.timeout=30s")
		cmd.Env = append(os.Environ(), "CAGE_TEST_SHUTDOWN_CONFIG="+config)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		return cmd
	}
	poll := func() (*controllerClient, error) {
		// The same loop as startControllerExecutable: stop at the first
		// answer that is not "unavailable".
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			c, err := connectController(profile)
			if !errors.Is(err, errControllerUnavailable) {
				return c, err
			}
			time.Sleep(100 * time.Millisecond)
		}
		return nil, errors.New("timeout")
	}
	cmd := start()
	c, err := poll()
	if err != nil {
		t.Fatalf("first start: %v", err)
	}
	old := c.record
	c.close()
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if _, err := os.Stat(filepath.Join(profile, "control.json")); err != nil {
		t.Fatalf("no stale record: %v", err)
	}
	t.Logf("stale record port %d", old.Port)
	start()
	c, err = poll()
	if err != nil {
		t.Fatalf("restart after a forced exit gave up on the dead record (#1183): %v", err)
	}
	t.Logf("restart ok on port %d", c.record.Port)
	c.close()
}
