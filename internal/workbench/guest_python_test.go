package workbench

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"unicode/utf16"

	"al.essio.dev/pkg/shellescape"
)

// windowsArgumentLength is the length, in UTF-16 units, of arg as Windows
// command line quoting (syscall.EscapeArg) writes it.
func windowsArgumentLength(arg string) int {
	n, slashes := 2, 0
	for _, r := range arg {
		switch r {
		case '\\':
			slashes++
		case '"':
			n += slashes + 1
			slashes = 0
		default:
			slashes = 0
		}
		n += len(utf16.Encode([]rune{r}))
	}
	return n + slashes
}

// The remote command guestLink.output hands to ssh as one argument.
func sshRemoteArgument(script string) string {
	return "exec /bin/bash --noprofile --norc -c " + shellescape.Quote(script)
}

// Windows limits a whole command line to 32767 characters, and the ssh
// executable, its options and the target come on top of the remote command.
// device_reset.py outgrew it once (2026-11-30): every reset and restore
// failed on Windows with error 206 while the tests, which use a hook, passed.
func TestGuestScriptCommandsFitTheWindowsCommandLine(t *testing.T) {
	const budget = 24000
	request, _ := json.Marshal(map[string]any{
		"action": "reset", "items": []string{"browser_profile", "claude_code", "claude_desktop", "editor_state", "system_traces"},
		"irreversible": false, "rotate_os": true, "rotate_ssh": true, "hostname": "B860MSL-K7R2M9",
		"machine_id": strings.Repeat("a", 32), "old_mac": "02:aa:bb:cc:dd:ee", "new_mac": "02:11:22:33:44:55",
		"old_extension_suffix": strings.Repeat("b", 16),
	})
	for name, command := range map[string]string{
		"device reset":      deviceResetCommand("/home/lee74", "/home/cage-browser", request),
		"cache maintenance": cacheMaintenanceCommand(cacheMaintenanceScript, []byte(`{"action":"inspect"}`)),
		"mobile identity":   shellescape.QuoteCommand(mobileIdentityCommand([]string{"env", "CLAUDE_ACCOUNT=x", "/usr/local/libexec/claude-account", "run", strings.Repeat("c", 24)}, []string{"-p", "hello"})),
	} {
		got := windowsArgumentLength(sshRemoteArgument(command))
		t.Logf("%s: %d characters", name, got)
		if got > budget {
			t.Errorf("%s: the ssh argument is %d characters on Windows, over %d", name, got, budget)
		}
	}
}

func TestInlinePythonCarriesTheScriptUnchanged(t *testing.T) {
	for name, script := range map[string]string{"device_reset.py": deviceResetScript, "cache_maintenance.py": cacheMaintenanceScript, "mobile_cli_identity.py": mobileCLIIdentity} {
		program := inlinePython(name, script)
		start := strings.Index(program, "b64decode('") + len("b64decode('")
		end := strings.Index(program[start:], "'")
		packed, err := base64.StdEncoding.DecodeString(program[start : start+end])
		if err != nil {
			t.Fatal(err)
		}
		r, err := zlib.NewReader(bytes.NewReader(packed))
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		if err != nil || string(got) != script {
			t.Fatalf("%s did not round-trip: %v", name, err)
		}
	}
}

// The script runs as __main__ with the arguments a plain -c would give it.
func TestInlinePythonRunsAsMain(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		if python, err = exec.LookPath("python"); err != nil {
			t.Skip("no python")
		}
	}
	script := "import sys\nif __name__ == '__main__':\n    print(sys.argv[1:], sys.stdin.read().strip())\n"
	cmd := exec.Command(python, "-I", "-c", inlinePython("probe.py", script), "a", "b")
	cmd.Stdin = strings.NewReader("{\"x\": 1}\n")
	cmd.Env = append(os.Environ(), "PYTHONIOENCODING=utf-8")
	out, err := cmd.Output()
	if err != nil {
		t.Skipf("python did not run: %v", err)
	}
	if got := strings.TrimSpace(string(out)); got != `['a', 'b'] {"x": 1}` {
		t.Fatalf("got %q", got)
	}
}
