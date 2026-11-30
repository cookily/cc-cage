package main

import (
	"fmt"
	"os"
	"testing"
)

// TestMain gives every test a home of its own before any runs. A node writes
// an Include line into ~/.ssh/config (os.UserHomeDir), which on Windows reads
// USERPROFILE: tests that set only HOME, or none, wrote into the real
// %USERPROFILE%\.ssh\config of whoever ran them. Tests that need their own
// home still call setTestHome.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "tailnet-test-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("HOME", home)
	os.Setenv("USERPROFILE", home)
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}
