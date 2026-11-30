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
	// The workbench with its test fakes (2026-11-30: three fakes still
	// matched a former name and so no longer stood in for the call), and the
	// guest scripts and Go of internal/cage. Their tests and the cleanup
	// itself name the former programs on purpose, as migration inputs.
	var sources []string
	for _, pattern := range []string{"*.go", "*.sh", "*.py", "../cage/*.go", "../cage/*.sh", "../cage/*.py"} {
		found, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		sources = append(sources, found...)
	}
	for _, name := range sources {
		if name == "guest_program_names_test.go" || strings.HasPrefix(name, ".."+string(filepath.Separator)) &&
			(strings.HasSuffix(name, "_test.go") || filepath.Base(name) == "guest-legacy-cleanup.sh") {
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
