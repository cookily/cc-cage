package cage

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
)

func TestResourceLimitsUseExistingHostShare(t *testing.T) {
	oldMem, oldCPU := host.MemGiB, host.CPUs
	t.Cleanup(func() { host.MemGiB, host.CPUs = oldMem, oldCPU })
	for _, tc := range []struct{ memory, cpu, wantMemory, wantCPU int }{{24, 10, 12, 5}, {8, 4, 4, 2}, {4, 2, 2, 1}, {0, 0, 4, 2}} {
		host.MemGiB = func() int { return tc.memory }
		host.CPUs = func() int { return tc.cpu }
		t.Setenv("AGENT_VM_HOST_SHARE", "2")
		tc.wantMemory = max(tc.wantMemory, automaticFloorGiB(runtime.GOOS))
		memory, cpus := ResourceLimits()
		if memory != tc.wantMemory || cpus != tc.wantCPU {
			t.Fatal(tc, memory, cpus)
		}
	}
}

func TestWindowsVMCPUsStayBelowQEMUEventLimit(t *testing.T) {
	for _, tc := range []struct {
		goos       string
		share, cpu int
	}{{"windows", 96, 16}, {"windows", 32, 16}, {"windows", 16, 16}, {"windows", 4, 4}, {"linux", 96, 96}, {"darwin", 32, 32}} {
		if got := vmCPULimit(tc.goos, tc.share); got != tc.cpu {
			t.Fatalf("%s host with a %d CPU share: %d vCPUs", tc.goos, tc.share, got)
		}
	}
	oldMem, oldCPU := host.MemGiB, host.CPUs
	t.Cleanup(func() { host.MemGiB, host.CPUs = oldMem, oldCPU })
	t.Setenv("AGENT_VM_HOST_SHARE", "2")
	host.MemGiB = func() int { return 64 }
	host.CPUs = func() int { return 192 }
	want := vmCPULimit(runtime.GOOS, 96)
	for _, a := range []ResourceAllocation{{Automatic: true}, {MemoryGiB: 8, CPUs: want}} {
		if _, cpus, err := a.Limits(0); err != nil || cpus != want {
			t.Fatalf("%+v on a 192-thread host: %d %v", a, cpus, err)
		}
	}
	// A larger value saved earlier never reaches the VM, and still starts it.
	if _, cpus, err := (ResourceAllocation{MemoryGiB: 8, CPUs: want + 1}).Limits(0); err != nil || cpus != want {
		t.Fatalf("a saved %d vCPUs gave %d %v, want the host's %d", want+1, cpus, err, want)
	}
}

func TestResourceFailuresKeepDiagnosticCausePrivate(t *testing.T) {
	profile := t.TempDir()
	previous := diagnostics.Default()
	diagnostics.SetDefault(diagnostics.New(profile))
	t.Cleanup(func() { diagnostics.SetDefault(previous) })
	dir := t.TempDir()
	var attempts int
	stop := StartResourceManager(context.Background(), dir, 4<<30, 2, false, func(context.Context, string) ([]byte, error) {
		attempts++
		if attempts <= 2 {
			return nil, errors.New("resource probe execution failed: exit status 255; stderr=getsockname failed: Not a socket; token=private-probe-token")
		}
		return []byte("invalid metrics"), nil
	}, func(context.Context, uint64) error { t.Error("failed sample changed memory target"); return nil })
	defer stop()
	deadline := time.Now().Add(9 * time.Second)
	var log []byte
	for time.Now().Before(deadline) {
		log, _ = os.ReadFile(filepath.Join(profile, "logs", "events.jsonl"))
		if strings.Contains(string(log), "incomplete guest resource observation") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !strings.Contains(string(log), "Not a socket") || !strings.Contains(string(log), "incomplete guest resource observation") {
		t.Fatalf("failure causes missing from diagnostics: %s", log)
	}
	if strings.Contains(string(log), "private-probe-token") || strings.Count(string(log), "Not a socket") != 1 {
		t.Fatalf("secret leaked or repeated failure flooded log: %s", log)
	}
	status, err := ReadResourceStatus(dir)
	if err != nil || !strings.Contains(status.Error, "自动回收内存已暂停") || strings.Contains(status.Error, "Not a socket") || strings.Contains(status.Error, "private-probe-token") {
		t.Fatalf("technical detail escaped to resource status: %+v %v", status, err)
	}
}

func TestMemoryPolicyBurstIdleAndHostPressure(t *testing.T) {
	now := time.Now()
	gib := uint64(1 << 30)
	p := memoryPolicy{maximum: 12 * gib, target: 4 * gib}
	busy := ResourceSample{Total: 4*gib - 128<<20, Available: 128 << 20}
	if got := p.next(now, busy, false); got != 12*gib {
		t.Fatalf("burst gets %d", got)
	}
	if got := p.next(now, busy, true); got != 4*gib {
		t.Fatalf("host pressure grows to %d", got)
	}
	p.target = p.maximum
	idle := ResourceSample{Total: 12*gib - 128<<20, Available: 10 * gib}
	if got := p.next(now, idle, false); got != p.maximum {
		t.Fatal("immediate shrink", got)
	}
	if got := p.next(now.Add(29*time.Second), idle, false); got != p.maximum {
		t.Fatal("premature shrink", got)
	}
	next := p.next(now.Add(31*time.Second), idle, false)
	if next >= p.maximum-256<<20 || next < 2*gib {
		t.Fatalf("reclamation step %d", next)
	}
	p.target = next
	if got := p.next(now.Add(33*time.Second), idle, false); got != next {
		t.Fatal("repeated shrink before guest acknowledgement", got)
	}
	idle.Total -= p.maximum - next
	idle.Available -= p.maximum - next
	idle.Balloon = p.maximum - next
	if got := p.next(now.Add(35*time.Second), idle, false); got >= next {
		t.Fatal("no reclamation after acknowledgement", got)
	}
	// Repeated active workloads must reset the idle interval.
	p.next(now.Add(36*time.Second), busy, false)
	if got := p.next(now.Add(37*time.Second), idle, false); got != p.target {
		t.Fatal("shrunk after burst", got)
	}
}

func TestResourcesRejectIncompleteOrImpossibleObservation(t *testing.T) {
	valid := "MemTotal: 4000000\nMemAvailable: 2000000\nSwapTotal: 1000\nSwapFree: 500\noom_kill 3\nsome avg10=0.50 avg60=0.0 total=2\ncpu 10 0 5 20 2 0 0 0 0 0\nboot 12345678-1234-1234-1234-123456789012\n"
	s, err := parseResources([]byte(valid))
	if err != nil || s.Available != 2000000<<10 || s.OOMKills != 3 || s.Stall != .5 {
		t.Fatal(s, err)
	}
	balloon, err := parseResources([]byte(valid + "balloon_inflate 131072\nballoon_deflate 65536\npage_size 4096\n"))
	if err != nil || balloon.Balloon != 256<<20 {
		t.Fatal("balloon acknowledgement lost", balloon, err)
	}
	for _, invalid := range []string{strings.Replace(valid, "MemAvailable: 2000000", "MemAvailable: 5000000", 1), strings.Replace(valid, "MemAvailable: 2000000\n", "", 1), strings.Replace(valid, "oom_kill 3\n", "", 1), strings.Replace(valid, "SwapFree: 500", "SwapFree: 1001", 1)} {
		if _, err := parseResources([]byte(invalid)); err == nil {
			t.Fatal("accepted invalid sample")
		}
	}
}

func TestResourcesNameTheProgramsUsingMemory(t *testing.T) {
	valid := "MemTotal: 4000000\nMemAvailable: 2000000\nSwapTotal: 1000\nSwapFree: 500\noom_kill 3\nAnonPages: 1048576\nShmem: 2048\n" +
		"some avg10=0.50 avg60=0.0 total=2\ncpu 10 0 5 20 2 0 0 0 0 0\n" +
		"program 2202009 chromium 14 102400 921600\nprogram 307200 node 3 0 204800\n" +
		"program 1 two words 1 0 1\nprogram 1 --flag=/home/user 1 0 1\nprogram x sh 1 0 1\nprogram 1 sh 1 0\n" +
		"boot 12345678-1234-1234-1234-123456789012\n"
	s, err := parseResources([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	want := []memoryProgram{{"chromium", 14, 2202009 << 10, 102400 << 10, 921600 << 10}, {"node", 3, 307200 << 10, 0, 204800 << 10}}
	if !slices.Equal(s.programs, want) || s.parts["AnonPages"] != 1<<30 || s.parts["Shmem"] != 2<<20 {
		t.Fatalf("%+v %+v", s.programs, s.parts)
	}
	// Only the log has them, not the status file or the API.
	if data, err := json.Marshal(s); err != nil || strings.Contains(string(data), "chromium") {
		t.Fatalf("%s %v", data, err)
	}
	line := (&memoryUseLog{boot: s.Boot, first: time.Now().Add(-time.Hour)}).line(time.Now(), s)
	if line != "memory use (MiB) used=1953 swap=0 AnonPages=1024 Shmem=2; programs, with swap: chromium x14=2150 (swap 100, largest 900) node x3=300 (swap 0, largest 200)" {
		t.Fatal(line)
	}
	s.programs = nil
	line = (&memoryUseLog{boot: s.Boot, first: time.Now().Add(-time.Hour)}).line(time.Now(), s)
	if line != "memory use (MiB) used=1953 swap=0 AnonPages=1024 Shmem=2; programs unknown" {
		t.Fatal(line)
	}
}

// Steady growth is logged each time it adds up to 256 MiB; a busy environment
// that goes up and down writes at most one line in ten minutes.
func TestMemoryUseIsLoggedWhenItGrows(t *testing.T) {
	start := time.Now()
	sample := func(usedMiB uint64) ResourceSample {
		return ResourceSample{Total: 8 << 30, Available: 8<<30 - usedMiB<<20, Boot: "a"}
	}
	var l memoryUseLog
	at := func(minutes float64, usedMiB uint64) bool {
		return l.line(start.Add(time.Duration(minutes*float64(time.Minute))), sample(usedMiB)) != ""
	}
	for _, tc := range []struct {
		minutes float64
		used    uint64
		want    bool
	}{
		{0, 900, false}, {4.9, 1500, false}, {5, 1500, true}, // settled after the start
		{6, 1755, false}, {14.9, 1800, false}, {15, 1800, true}, // not within ten minutes
		{45, 2055, false}, {46, 2056, true}, // the next 256 MiB
		{50, 1400, false}, {56, 1655, false}, {57, 1656, true}, // from the low since
	} {
		if got := at(tc.minutes, tc.used); got != tc.want {
			t.Fatalf("at %v min, %d MiB used: logged=%t", tc.minutes, tc.used, got)
		}
	}
	// A restarted environment settles again.
	restarted := sample(3000)
	restarted.Boot = "b"
	if l.line(start.Add(2*time.Hour), restarted) != "" || l.line(start.Add(2*time.Hour+5*time.Minute), restarted) == "" {
		t.Fatal("a new boot did not start over")
	}
}

// shellPath is path as a POSIX shell names it, also Git's on Windows.
func shellPath(path string) string {
	if runtime.GOOS != "windows" {
		return path
	}
	path = filepath.ToSlash(path)
	return "/" + strings.ToLower(path[:1]) + path[2:]
}

// probeShell runs script after setup as the hostagent does, quoted the same
// way (resourceProbeLoop): in one shell, once for each request line, each
// answer ended by a marker. It returns a function that asks and waits for an
// answer. dash is the guest's sh.
func probeShell(t *testing.T, setup, script string) func(limit time.Duration) (string, error) {
	t.Helper()
	shell := "dash"
	sh, err := exec.LookPath(shell)
	if err != nil {
		shell = "sh"
		if sh, err = exec.LookPath(shell); err != nil {
			t.Skip("no POSIX shell")
		}
	}
	file := filepath.Join(t.TempDir(), "probe.sh")
	inner := "while IFS= read -r _; do\n" + script + "\nprintf '\\036\\n'\ndone"
	loop := "exec " + shell + " -c '" + strings.ReplaceAll(inner, "'", `'\''`) + "'"
	if err := os.WriteFile(file, []byte(setup+"\n"+loop+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(sh, shellPath(file))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	answers := make(chan string, 1)
	go func() {
		defer close(answers)
		var answer strings.Builder
		for output := bufio.NewReader(stdout); ; {
			line, err := output.ReadString('\n')
			if err != nil {
				return
			}
			if line != "\x1e\n" {
				answer.WriteString(line)
				continue
			}
			answers <- answer.String()
			answer.Reset()
		}
	}()
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	})
	return func(limit time.Duration) (string, error) {
		if _, err := io.WriteString(stdin, "\n"); err != nil {
			return "", err
		}
		select {
		case answer, ok := <-answers:
			if !ok {
				return "", errors.New("the shell ended")
			}
			return answer, nil
		case <-time.After(limit):
			return "", fmt.Errorf("no answer in %s", limit)
		}
	}
}

// standInGuest is a guest in a folder of its own: a /proc, and stand-ins for
// programs, by name. It returns that folder, what a probe shell does first to
// be in that guest, and script as it reads that /proc.
func standInGuest(t *testing.T, script string, programs map[string]string) (dir, setup, standIn string) {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("needs the programs of a Linux guest")
	}
	dir = t.TempDir()
	write := func(name, text string, mode os.FileMode) {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("proc/meminfo", "MemTotal: 8000000 kB\nMemAvailable: 3000000 kB\nSwapTotal: 4000000 kB\nSwapFree: 3500000 kB\nAnonPages: 2000000 kB\n", 0o600)
	write("proc/vmstat", "oom_kill 2\nballoon_inflate 0\nballoon_deflate 0\n", 0o600)
	write("proc/pressure/memory", "some avg10=1.25 avg60=0.50 avg300=0.10 total=1000\n", 0o600)
	write("proc/stat", "cpu  100 5 50 800 20 0 3 0 0 0\n", 0o600)
	write("proc/sys/kernel/random/boot_id", "12345678-1234-1234-1234-123456789012\n", 0o600)
	for pid, process := range map[string]struct {
		name       string
		anon, swap int
	}{
		"1": {"systemd", 5000, 100}, "20": {"chromium", 900000, 2000}, "21": {"chromium", 300000, 3000},
		"30": {"node", 200000, 0}, "50": {"my prog;$(id)/etc", 70000, 0},
	} {
		write("proc/"+pid+"/status", fmt.Sprintf("Name:\t%s\nUmask:\t0022\nRssAnon:\t %d kB\nVmSwap:\t %d kB\n", process.name, process.anon, process.swap), 0o600)
		write("proc/"+pid+"/cmdline", "/home/private/"+process.name+"\x00--token=private\x00", 0o600)
	}
	for name, body := range map[string]string{
		"getconf": "echo 4096",
		"df":      "printf 'Size Used Avail\\n100000 40000 55000\\n'",
	} {
		if _, ok := programs[name]; !ok {
			write("bin/"+name, "#!/bin/sh\n"+body+"\n", 0o700)
		}
	}
	for name, body := range programs {
		write("bin/"+name, "#!/bin/sh\n"+body+"\n", 0o700)
	}
	setup = "cd '" + shellPath(dir) + "' || exit; PATH=\"$PWD/bin:/usr/bin:/bin\"; export PATH"
	return dir, setup, strings.ReplaceAll(script, "/proc/", "proc/")
}

// replaceOnce changes the one place in script that reads from.
func replaceOnce(t *testing.T, script, from, to string) string {
	t.Helper()
	if strings.Count(script, from) != 1 {
		t.Fatalf("%q is not once in the probe", from)
	}
	return strings.Replace(script, from, to, 1)
}

// The probe repeats in one shell. What the scan finds comes with a later run.
func TestResourceProbeRunsInOneShell(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads Linux /proc")
	}
	probe := probeShell(t, "", resourceProbe)
	disk, programs := false, false
	for run := 1; !disk || !programs; run++ {
		data, err := probe(3 * time.Second)
		if err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		s, err := parseResources([]byte(data))
		if err != nil || s.parts["AnonPages"] == 0 || s.cpuTotal == 0 {
			t.Fatalf("run %d: %v %+v\n%s", run, err, s, data)
		}
		disk, programs = disk || s.DiskTotal > 0, programs || len(s.programs) > 0
		if run == 200 {
			t.Fatalf("after %d runs: disk %t, programs %t", run, disk, programs)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A scan slower than the manager waits (3 s) delays no answer, and is not
// started again and again: its programs still come, without their arguments
// and paths. The disk does not wait for them.
func TestSlowResourceScanDelaysNoAnswer(t *testing.T) {
	_, setup, script := standInGuest(t, resourceProbe, map[string]string{"sort": "sleep 4\nexec /usr/bin/sort \"$@\""})
	probe := probeShell(t, setup, script)
	started, diskRun := time.Now(), 0
	for run := 1; ; run++ {
		data, err := probe(3 * time.Second)
		if err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		s, err := parseResources([]byte(data))
		if err != nil || s.Available != 3000000<<10 || s.OOMKills != 2 || s.Stall != 1.25 || s.cpuTotal == 0 {
			t.Fatalf("run %d: %v %+v\n%s", run, err, s, data)
		}
		if strings.Contains(data, "private") || strings.Contains(data, "/etc") {
			t.Fatalf("run %d holds arguments or a path:\n%s", run, data)
		}
		if diskRun == 0 && s.DiskTotal == 100000 && s.DiskUsed == 40000 && s.DiskAvail == 55000 {
			diskRun = run
		}
		if len(s.programs) > 0 {
			want := []memoryProgram{
				{"chromium", 2, 1205000 << 10, 5000 << 10, 900000 << 10}, {"node", 1, 200000 << 10, 0, 200000 << 10},
				{"my_prog___id__etc", 1, 70000 << 10, 0, 70000 << 10}, {"systemd", 1, 5100 << 10, 100 << 10, 5000 << 10},
			}
			if !slices.Equal(s.programs, want) {
				t.Fatalf("%+v", s.programs)
			}
			if took := time.Since(started); took < 4*time.Second || diskRun == 0 || diskRun >= run {
				t.Fatalf("programs after %s in run %d, the disk in run %d", took, run, diskRun)
			}
			return
		}
		if time.Since(started) > 15*time.Second {
			t.Fatal("the programs never came")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A scan that never ends is ended with the programs it started. No other
// runs beside it, and the next one comes after it.
func TestHungResourceScanIsEndedAndStaysAlone(t *testing.T) {
	// The minute and the limit are shorter here.
	script := replaceOnce(t, resourceProbe, "probes % 30", "probes % 5")
	script = replaceOnce(t, script, "timeout -k 2 20 ", "timeout -k 2 2 ")
	dir, setup, script := standInGuest(t, script, map[string]string{
		"sort": "trap 'echo ended >> scans; exit 1' TERM\necho started >> scans\nsleep 30 &\nwait",
	})
	probe := probeShell(t, setup, script)
	first := 0
	for begun, run := time.Now(), 1; ; run++ {
		data, err := probe(3 * time.Second)
		if err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		if s, err := parseResources([]byte(data)); err != nil || len(s.programs) != 0 {
			t.Fatalf("run %d: %v %+v", run, err, s.programs)
		}
		log, _ := os.ReadFile(filepath.Join(dir, "scans"))
		started, ended := strings.Count(string(log), "started"), strings.Count(string(log), "ended")
		if started > ended+1 {
			t.Fatalf("run %d: a scan began beside another:\n%s", run, log)
		}
		if first == 0 && started == 1 {
			first = run
		}
		if started == 2 && first > 0 && run < first+10 {
			t.Fatalf("no scan was due while the first ran: runs %d to %d", first, run)
		}
		// Nothing is left running for the cleanup.
		if ended >= 2 {
			return
		}
		if time.Since(begun) > 30*time.Second {
			t.Fatalf("after %d runs:\n%s", run, log)
		}
	}
}

// The samples between two scans keep what the last one found, for this boot
// and for a while.
func TestResourceScansFillTheSamplesBetween(t *testing.T) {
	start := time.Now()
	program := []memoryProgram{{name: "chromium", count: 1, total: 1 << 30}}
	other := []memoryProgram{{name: "node", count: 2, total: 2 << 30}}
	var l resourceScans
	for _, tc := range []struct {
		name            string
		after           time.Duration
		boot            string
		disk, wantDisk  uint64
		found, programs []memoryProgram
	}{
		{"before any", 0, "a", 0, 0, nil, nil},
		{"the disk first", 6 * time.Second, "a", 100, 100, nil, nil},
		{"then the programs", 8 * time.Second, "a", 0, 100, program, program},
		{"between scans", time.Minute, "a", 0, 100, nil, program},
		{"the next scan", 2 * time.Minute, "a", 200, 200, other, other},
		{"a scan that ended early", 4 * time.Minute, "a", 300, 300, nil, other},
		{"no programs for too long", 5 * time.Minute, "a", 0, 300, nil, nil},
		{"nothing for too long", 7 * time.Minute, "a", 0, 0, nil, nil},
		{"again", 8 * time.Minute, "a", 400, 400, program, program},
		{"another boot", 8*time.Minute + 2*time.Second, "b", 0, 0, nil, nil},
	} {
		s := ResourceSample{Boot: tc.boot, DiskTotal: tc.disk, DiskUsed: tc.disk / 2, DiskAvail: tc.disk / 4, programs: tc.found}
		l.fill(start.Add(tc.after), &s)
		if s.DiskTotal != tc.wantDisk || s.DiskUsed != tc.wantDisk/2 || s.DiskAvail != tc.wantDisk/4 || !slices.Equal(s.programs, tc.programs) {
			t.Fatalf("%s: %+v", tc.name, s)
		}
	}
}

func TestResourceManagerKeepsTheLastScan(t *testing.T) {
	dir, reads := t.TempDir(), 0
	sample := "MemTotal: 4000000\nMemAvailable: 2000000\nSwapTotal: 0\nSwapFree: 0\noom_kill 0\ncpu 10 0 5 20 2 0 0 0 0 0\nboot 12345678-1234-1234-1234-123456789012\n"
	stop := StartResourceManager(context.Background(), dir, 8<<30, 2, true, func(context.Context, string) ([]byte, error) {
		if reads++; reads == 1 {
			return []byte("disk_root 1000 400 500\n" + sample), nil
		}
		return []byte(sample), nil
	}, func(context.Context, uint64) error { t.Error("memory target changed"); return nil })
	defer stop()
	var first time.Time
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
		status, err := ReadResourceStatus(dir)
		if err != nil || status.Guest == nil {
			continue
		}
		if status.Guest.DiskTotal != 1000 || status.Guest.DiskUsed != 400 || status.Guest.DiskAvail != 500 {
			t.Fatalf("%+v", status.Guest)
		}
		if first.IsZero() {
			first = status.ObservedAt
		} else if status.ObservedAt.After(first) {
			return
		}
	}
	t.Fatal("no second sample")
}

func TestResourceManagerCancellationAndFreshness(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stop := StartResourceManager(ctx, t.TempDir(), 4<<30, 2, false, func(context.Context, string) ([]byte, error) {
		t.Error("read after cancellation")
		return nil, fmt.Errorf("unused")
	}, func(context.Context, uint64) error { t.Error("change after cancellation"); return nil })
	done := make(chan struct{})
	go func() { stop(); stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stop did not join")
	}
	dir := t.TempDir()
	for _, age := range []time.Duration{0, 11 * time.Second} {
		if err := writeResourceStatus(dir, ResourceStatus{Version: 1, UpdatedAt: time.Now().Add(-age)}); err != nil {
			t.Fatal(err)
		}
		_, err := ReadResourceStatus(dir)
		if (err != nil) != (age > 0) {
			t.Fatal(age, err)
		}
	}
}

func TestAutomaticAllocationIsCappedButManualKeepsHostShare(t *testing.T) {
	oldMem, oldCPU := host.MemGiB, host.CPUs
	t.Cleanup(func() { host.MemGiB, host.CPUs = oldMem, oldCPU })
	t.Setenv("AGENT_VM_HOST_SHARE", "2")
	host.CPUs = func() int { return 10 }
	for _, tc := range []struct{ host, automatic, share int }{{64, 8, 32}, {24, 8, 12}, {16, 8, 8}, {8, 4, 4}, {7, 3, 3}, {4, 2, 2}} {
		host.MemGiB = func() int { return tc.host }
		// On Windows the automatic minimum is 4 GiB, and it can be set by hand.
		tc.automatic = max(tc.automatic, automaticFloorGiB(runtime.GOOS))
		tc.share = max(tc.share, automaticFloorGiB(runtime.GOOS))
		memory, _, err := ResourceAllocation{Automatic: true}.Limits(0)
		if err != nil || memory != tc.automatic {
			t.Fatalf("automatic on %d GiB host: %d %v", tc.host, memory, err)
		}
		if share, _ := ResourceLimits(); share != tc.share {
			t.Fatalf("share on %d GiB host: %d", tc.host, share)
		}
		memory, _, err = ResourceAllocation{MemoryGiB: tc.share, CPUs: 2}.Limits(0)
		if err != nil || memory != tc.share {
			t.Fatalf("manual allocation up to the host share rejected: %d %v", memory, err)
		}
	}
}

func TestWindowsStartMemoryAt16VCPUs(t *testing.T) {
	oldMem, oldCPU, oldAvailable := host.MemGiB, host.CPUs, host.WindowsAvailableMemory
	t.Cleanup(func() { host.MemGiB, host.CPUs, host.WindowsAvailableMemory = oldMem, oldCPU, oldAvailable })
	t.Setenv("AGENT_VM_HOST_SHARE", "2")
	host.MemGiB = func() int { return 15 }
	host.CPUs = func() int { return 32 }
	var available uint64
	host.WindowsAvailableMemory = func() uint64 { return available }
	auto := ResourceAllocation{Automatic: true}
	for _, tc := range []struct {
		available uint64
		want      int
	}{
		{10 << 30, 7}, {6042 << 20, 4}, {3 << 30, 2}, {0, 7},
	} {
		available = tc.available
		tc.want = max(tc.want, automaticFloorGiB(runtime.GOOS))
		if mem, cpu, err := auto.StartLimits(); err != nil || mem != tc.want || cpu != 16 {
			t.Fatalf("available %d: got %d GiB / %d vCPU, %v", available, mem, cpu, err)
		}
	}
	available = 3<<30 - 1
	if _, _, err := auto.StartLimits(); err == nil || err.Error() != WindowsStartupMemoryLow {
		t.Fatalf("minimum allocation would consume the reserve, got %v", err)
	}
	if mem, cpu, err := (ResourceAllocation{MemoryGiB: 7, CPUs: 16}).StartLimits(); err != nil || mem != 7 || cpu != 16 {
		t.Fatalf("manual allocation changed: %d GiB / %d vCPU, %v", mem, cpu, err)
	}
}

func TestWindowsAutomaticMemoryIsAtLeast4GiB(t *testing.T) {
	if automaticFloorGiB("windows") != 4 || automaticFloorGiB("darwin") != 0 || automaticFloorGiB("linux") != 0 {
		t.Fatal("automatic memory floor")
	}
	if runtime.GOOS != "windows" {
		return
	}
	// min(half the computer, 8 GiB, free - 1 GiB), at least 4 GiB.
	for _, tc := range []struct {
		share     int
		available uint64
		want      int
	}{{15, 16 << 30, 8}, {15, 8<<30 + 1, 7}, {15, 5 << 30, 4}, {15, 3 << 30, 4}, {3, 0, 4}} {
		if got := AutomaticMemoryGiB(tc.share, tc.available); got != tc.want {
			t.Errorf("share %d, available %d: %d GiB, want %d", tc.share, tc.available, got, tc.want)
		}
	}
}

// 启动时分配全部内存 (user, 2026-12-01): a start that cannot take all of its
// memory and leave the host its reserve does not happen.
func TestPreallocatedStartNeedsAllItsMemoryFree(t *testing.T) {
	oldMem, oldCPU, oldAvailable := host.MemGiB, host.CPUs, host.WindowsAvailableMemory
	t.Cleanup(func() { host.MemGiB, host.CPUs, host.WindowsAvailableMemory = oldMem, oldCPU, oldAvailable })
	t.Setenv("AGENT_VM_HOST_SHARE", "2")
	host.MemGiB = func() int { return 31 }
	host.CPUs = func() int { return 8 }
	var available uint64
	host.WindowsAvailableMemory = func() uint64 { return available }
	for _, tc := range []struct {
		name       string
		allocation ResourceAllocation
		available  uint64
		want       int
		err        string
	}{
		{"fits", ResourceAllocation{MemoryGiB: 8, CPUs: 2, Preallocate: true}, 9 << 30, 8, ""},
		{"short", ResourceAllocation{MemoryGiB: 8, CPUs: 2, Preallocate: true}, 9<<30 - 1, 0, "无法为启动环境预留足够的内存（需要 9 GiB，可用 8.9 GiB）"},
		{"short, but taken as used", ResourceAllocation{MemoryGiB: 8, CPUs: 2}, 2 << 30, 8, ""},
		{"automatic leaves the reserve", ResourceAllocation{Automatic: true, Preallocate: true}, 7 << 30, 6, ""},
		{"too low for any start", ResourceAllocation{Automatic: true, Preallocate: true}, 3<<30 - 1, 0, WindowsStartupMemoryLow},
		{"unknown free memory", ResourceAllocation{MemoryGiB: 8, CPUs: 2, Preallocate: true}, 0, 8, ""},
	} {
		available = tc.available
		memory, _, err := tc.allocation.StartLimits()
		if memory != tc.want || (tc.err == "") != (err == nil) || err != nil && err.Error() != tc.err {
			t.Errorf("%s: %d GiB, %v", tc.name, memory, err)
		}
	}
	if runtime.GOOS == "windows" {
		// Between 3 and 5 GiB free, the 4 GiB minimum cannot be taken at once.
		available = 4 << 30
		if _, _, err := (ResourceAllocation{Automatic: true, Preallocate: true}).StartLimits(); err == nil || err.Error() != "无法为启动环境预留足够的内存（需要 5 GiB，可用 4.0 GiB）" {
			t.Errorf("automatic minimum: %v", err)
		}
		if memory, _, err := (ResourceAllocation{Automatic: true}).StartLimits(); err != nil || memory != 4 {
			t.Errorf("automatic minimum taken as used: %d %v", memory, err)
		}
	}
}

func TestPreallocatedMemoryIsNeverReclaimed(t *testing.T) {
	now := time.Now()
	gib := uint64(1 << 30)
	p := memoryPolicy{maximum: 8 * gib, target: 8 * gib, keep: true}
	idle := ResourceSample{Total: 8*gib - 128<<20, Available: 7 * gib}
	for _, after := range []time.Duration{0, time.Minute, time.Hour} {
		for _, pressure := range []bool{false, true} {
			if got := p.next(now.Add(after), idle, pressure); got != p.maximum {
				t.Fatalf("after %s: %d", after, got)
			}
		}
	}
}

func TestMemoryPolicyGrowsGraduallyAndReclaimsQuickly(t *testing.T) {
	now := time.Now()
	gib := uint64(1 << 30)
	maximum := 32 * gib
	p := memoryPolicy{maximum: maximum, target: 3 * gib}
	// A short stall is not an out-of-memory emergency: it must not buy the whole budget.
	brief := ResourceSample{Total: 3*gib - 128<<20, Available: 600 << 20, Stall: 1.5}
	if got := p.next(now, brief, false); got <= p.target || got >= maximum/2 {
		t.Fatalf("brief stall changed the target to %d", got)
	}
	// Sustained pressure still reaches the maximum within a few probes.
	probes := 0
	for p.target < maximum && probes < 20 {
		p.target = p.next(now, ResourceSample{Total: p.target - 128<<20, Available: 600 << 20, Stall: 1.5}, false)
		probes++
	}
	if p.target != maximum || probes > 8 {
		t.Fatalf("sustained pressure reached %d after %d probes", p.target, probes)
	}
	// An idle guest that booted at the maximum returns its memory within about a minute
	// (30 s idle window plus 2 s probes), assuming the guest acknowledges each step.
	balloon, elapsed := uint64(0), 0
	for ; elapsed <= 120 && p.target > 3*gib; elapsed += 2 {
		total := maximum - balloon
		target := p.next(now.Add(time.Duration(elapsed)*time.Second), ResourceSample{Total: total, Available: total - gib, Balloon: balloon}, false)
		p.target, balloon = target, maximum-target
	}
	if p.target > 3*gib || elapsed > 90 {
		t.Fatalf("idle reclamation left %d after %d seconds", p.target, elapsed)
	}
}
