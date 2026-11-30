package workbench

import (
	"path/filepath"
	"testing"
)

func TestHostDirectoryMapsAConversationBack(t *testing.T) {
	project := filepath.Join(t.TempDir(), "project")
	nested := filepath.Join(project, "lib")
	transfer := filepath.Join(t.TempDir(), "downloads")
	roots := map[string]string{guestPath(project): project, guestPath(nested): nested, guestPath(transfer): transfer}
	for guest, want := range map[string]string{
		guestPath(project):            project,
		guestPath(project) + "/src/a": filepath.Join(project, "src", "a"),
		guestPath(nested) + "/x":      filepath.Join(nested, "x"),
		guestPath(transfer):           transfer,
		"/elsewhere":                  "",
	} {
		if got := hostDirectory(roots, guest); got != want {
			t.Errorf("%s: %q, want %q", guest, got, want)
		}
	}
}
