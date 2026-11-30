package workbench

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The guest programs were renamed and new environments only have the current
// names (guest-legacy-cleanup.sh). A call by a former name fails with exit 127
// there: the unused-login cleanup of #1158 did (live test 2026-11-30).
func TestWorkbenchCallsGuestProgramsByCurrentNames(t *testing.T) {
	cleanup, err := os.ReadFile(filepath.Join("..", "cage", "guest-legacy-cleanup.sh"))
	if err != nil {
		t.Fatal(err)
	}
	former := regexp.MustCompile(`(?m)^(/usr/local/\S+) `).FindAllStringSubmatch(string(cleanup), -1)
	if len(former) < 10 {
		t.Fatalf("former program list not found: %d", len(former))
	}
	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range sources {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		text, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, program := range former {
			if regexp.MustCompile(regexp.QuoteMeta(program[1]) + `\b`).Match(text) {
				t.Errorf("%s calls the former guest program %s", name, program[1])
			}
		}
	}
}
