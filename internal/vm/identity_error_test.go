package vm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestMissingIdentityKeepsFilesystemCause(t *testing.T) {
	home := t.TempDir()
	t.Setenv("LIMA_HOME", home)
	t.Setenv(logicalLimaHomeEnv, "")
	l, err := NewLima(home, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, err = l.CurrentIdentity(context.Background(), "missing")
	if !errors.Is(err, ErrNotFound) || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing instance lost its filesystem cause: %v", err)
	}
	var pathErr *os.PathError
	if !errors.As(err, &pathErr) || pathErr.Path != filepath.Join(home, "missing", "lima.yaml") {
		t.Fatalf("missing instance lost the failing path: %v", err)
	}
}
