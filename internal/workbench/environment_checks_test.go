package workbench

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/usererror"
	"github.com/Lee-xeo/Claude-Cage/internal/vm"
)

// healthyHost makes the computer look fine to the checks after a failure;
// each test then breaks one thing.
func healthyHost(t *testing.T) {
	t.Helper()
	free, mem, hv, vol := hostFreeGiB, hostFreeMemory, hostHypervisorReady, hostVolume
	t.Cleanup(func() { hostFreeGiB, hostFreeMemory, hostHypervisorReady, hostVolume = free, mem, hv, vol })
	hostFreeGiB = func(string) (int, bool) { return 100, true }
	hostFreeMemory = func() uint64 { return 32 << 30 }
	hostHypervisorReady = func() error { return nil }
	hostVolume = func(string) string { return "" }
}

// After a start the output does not explain, the computer is checked in
// order (failure-text-audit B1–B7); the first finding names the cause.
func TestUnexplainedStartChecksTheComputer(t *testing.T) {
	cause := errors.New("exit status 1")
	output := "starting\nexit status 1"
	for _, tc := range []struct {
		name   string
		breaks func()
		facts  failureFacts
		reason string
		tools  []string
	}{
		{"nothing found", func() {}, failureFacts{dir: `C:\env`, memoryGiB: 8}, "原因未识别", []string{"start", "log", "diagnostics"}},
		{"disk", func() { hostFreeGiB = func(string) (int, bool) { return 1, true } }, failureFacts{dir: `C:\env`},
			"原因是环境所在磁盘空间不足（剩余 1 GiB）", []string{"start", "settings:project"}},
		{"memory", func() { hostFreeMemory = func() uint64 { return 5 << 30 } }, failureFacts{dir: `C:\env`, memoryGiB: 8},
			"原因是电脑可用内存不足（需要 8 GiB，可用 5.0 GiB）", []string{"settings:resources", "start"}},
		{"memory setting unknown", func() { hostFreeMemory = func() uint64 { return 1 << 30 } }, failureFacts{dir: `C:\env`},
			"原因未识别", []string{"start", "log", "diagnostics"}},
		{"left-over virtual machine", func() {}, failureFacts{dir: `C:\env`, orphaned: func() bool { return true }},
			"原因是上次的虚拟机仍在运行，没能停止", []string{"restart", "diagnostics"}},
		{"virtualization", func() { hostHypervisorReady = func() error { return errors.New(host.HypervisorNotReady) } }, failureFacts{dir: `C:\env`},
			"原因是 Windows 虚拟化未就绪", []string{"start"}},
		{"exFAT", func() { hostVolume = func(string) string { return "exFAT" } }, failureFacts{dir: `E:\env`},
			"原因是环境目录所在磁盘不支持（exFAT）", []string{"settings:project"}},
		{"network drive", func() { hostVolume = func(string) string { return host.VolumeNetwork } }, failureFacts{dir: `Z:\env`},
			"原因是环境目录所在磁盘不支持（网络驱动器）", []string{"settings:project"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			healthyHost(t)
			tc.breaks()
			f := environmentFailure("up", "启动环境", cause, output, tc.facts)
			if f == nil || f.Reason != tc.reason || !reflect.DeepEqual(f.Tools, tc.tools) {
				t.Fatalf("%+v, want %q %v", f, tc.reason, tc.tools)
			}
		})
	}
	// A stop is not checked like a start.
	healthyHost(t)
	hostFreeGiB = func(string) (int, bool) { return 1, true }
	if f := environmentFailure("stop", "停止环境", cause, output, failureFacts{dir: `C:\env`}); !f.Unknown {
		t.Fatalf("stop: %+v", f)
	}
}

// The start stops a virtual machine left running without Lima itself; only
// when that stop fails does the start fail, with one button to stop and
// start again (A15).
func TestLeftOverVirtualMachineThatWouldNotStop(t *testing.T) {
	healthyHost(t)
	output := "Warning: VM 'claude-cage-x' was left running without Lima's host agent, cut off: stopping it.\nError: could not stop VM 'claude-cage-x'. See 'agent-vm list'."
	f := environmentFailure("up", "启动环境", errors.New("exit status 1"), output, failureFacts{})
	if f == nil || f.Reason != "原因是上次的虚拟机仍在运行，没能停止" || f.Next != "重启环境" || f.Tools[0] != usererror.ToolRestart {
		t.Fatalf("%+v", f)
	}
}

// A refusal names what was refused: QEMU, or the environment folder (B5).
func TestAccessDeniedNamesWhatWasRefused(t *testing.T) {
	healthyHost(t)
	cause := errors.New("exit status 1")
	for output, want := range map[string]string{
		`Error: fork/exec C:\Program Files\Cage lite\qemu\qemu-system-x86_64.exe: Access is denied.`: "原因是系统拒绝运行 QEMU（qemu-system-x86_64.exe）",
		`Error: open C:\CageData\lima\claude-cage-x\diffdisk: Access is denied.`:                     `原因是系统拒绝写入环境目录（C:\CageData\lima）`,
		`Error: open somewhere: permission denied`:                                                   "原因是系统拒绝访问环境所需的文件或程序",
	} {
		f := environmentFailure("up", "启动环境", cause, output, failureFacts{dir: `C:\CageData\lima`})
		if f == nil || f.Reason != want {
			t.Errorf("%q: %+v, want %q", output, f, want)
		}
	}
}

// QEMU's own memory error now says how much the environment needs (B2).
func TestQEMUMemoryErrorSaysWhatIsNeeded(t *testing.T) {
	healthyHost(t)
	hostFreeMemory = func() uint64 { return 3 << 29 }
	f := environmentFailure("up", "启动环境", errors.New("exit status 1"), "Error: QEMU 启动失败：qemu-system-x86_64: cannot set up guest memory 'pc.ram': Cannot allocate memory", failureFacts{memoryGiB: 4})
	if f == nil || f.Reason != "原因是电脑可用内存不足（需要 4 GiB，可用 1.5 GiB）" {
		t.Fatalf("%+v", f)
	}
}

// 「No space left on device」 blames the computer's disk only when it is low;
// otherwise the environment's virtual disk is full.
func TestNoSpaceTellsTheComputerFromTheVirtualDisk(t *testing.T) {
	healthyHost(t)
	output := "qemu[stderr]: write failed: No space left on device"
	for _, tc := range []struct {
		free   int
		reason string
		tools  []string
	}{
		{1, "原因是环境所在磁盘空间不足（剩余 1 GiB）", []string{"start", "settings:project"}},
		{120, "原因是环境的虚拟磁盘已满", []string{"settings:resources", "start"}},
	} {
		hostFreeGiB = func(string) (int, bool) { return tc.free, true }
		f := environmentFailure("up", "启动环境", errors.New("exit status 1"), output, failureFacts{dir: `C:\env`})
		if f == nil || f.Reason != tc.reason || !reflect.DeepEqual(f.Tools, tc.tools) {
			t.Fatalf("free %d GiB: %+v", tc.free, f)
		}
	}
}

// A start that automatic memory refused before QEMU names what it needs
// (#1115).
func TestLowMemoryBeforeQEMUSaysWhatIsNeeded(t *testing.T) {
	healthyHost(t)
	hostFreeMemory = func() uint64 { return 2 << 30 }
	f := environmentFailure("up", "启动环境", errors.New("exit status 1"), "Error: "+cage.WindowsStartupMemoryLow, failureFacts{memoryGiB: 2})
	if f == nil || f.Reason != "原因是电脑可用内存不足（需要 3 GiB，可用 2.0 GiB）" || !reflect.DeepEqual(f.Tools, []string{"settings:resources", "start"}) {
		t.Fatalf("%+v", f)
	}
}

// The memory free by now can be enough again: then the numbers would
// contradict the cause, which the start itself found.
func TestLowMemoryLeavesOutNumbersThatReadAsEnough(t *testing.T) {
	healthyHost(t)
	for free, reason := range map[uint64]string{
		3<<30 - 1:  "原因是电脑可用内存不足（需要 3 GiB，可用 2.9 GiB）",
		3 << 30:    "原因是电脑可用内存不足",
		3584 << 20: "原因是电脑可用内存不足",
	} {
		hostFreeMemory = func() uint64 { return free }
		f := environmentFailure("up", "启动环境", errors.New("exit status 1"), "Error: "+cage.WindowsStartupMemoryLow, failureFacts{memoryGiB: 4, automatic: true})
		if f == nil || f.Reason != reason {
			t.Fatalf("%d bytes free: %+v, want %q", free, f, reason)
		}
	}
}

// A start, or an install step, that nothing explains blames memory only when
// its own rule did not hold: automatic memory needs 3 GiB free, whatever its
// ceiling. 启动时分配全部内存 was checked before the start and then took its
// memory, so free memory now says nothing about it.
func TestUnexplainedFailureFollowsTheMemoryRules(t *testing.T) {
	const unknown = "原因未识别"
	for _, tc := range []struct {
		name   string
		free   uint64
		facts  failureFacts
		reason string
	}{
		{"automatic, 3 GiB free", 3 << 30, failureFacts{memoryGiB: 4, automatic: true}, unknown},
		{"automatic, 3.5 GiB free", 3584 << 20, failureFacts{memoryGiB: 4, automatic: true}, unknown},
		{"automatic, just under 3 GiB free", 3<<30 - 1, failureFacts{memoryGiB: 4, automatic: true}, "原因是电脑可用内存不足（需要 3 GiB，可用 2.9 GiB）"},
		{"by hand", 5 << 30, failureFacts{memoryGiB: 8}, "原因是电脑可用内存不足（需要 8 GiB，可用 5.0 GiB）"},
		{"all at start, by hand", 4 << 30, failureFacts{memoryGiB: 7, preallocate: true}, unknown},
		{"all at start, automatic", 1 << 30, failureFacts{memoryGiB: 4, automatic: true, preallocate: true}, unknown},
		{"free memory unknown", 0, failureFacts{memoryGiB: 4, automatic: true}, unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			healthyHost(t)
			hostFreeMemory = func() uint64 { return tc.free }
			start := environmentFailure("up", "启动环境", errors.New("exit status 1"), "guest service failed\nexit status 1", tc.facts)
			if start == nil || start.Reason != tc.reason {
				t.Errorf("start: %+v, want %q", start, tc.reason)
			}
			want := tc.reason
			if want == unknown {
				want = "卡在安装 Claude Code，" + unknown
			}
			install := installFailure("安装 Claude Code", errors.New("exit status 1"), "npm failed\nexit status 1", tc.facts)
			if install == nil || install.Reason != want {
				t.Errorf("install step: %+v, want %q", install, want)
			}
		})
	}
}

// The facts a failure is judged by agree with the start's own check: with
// automatic memory and 3 to 4 GiB free a start is allowed, and its failure is
// not blamed on memory (an 8 GiB computer, whose ceiling is 4 GiB).
func TestAutomaticMemoryFailureAgreesWithTheStartCheck(t *testing.T) {
	healthyHost(t)
	mem, cpus, available := host.MemGiB, host.CPUs, host.WindowsAvailableMemory
	t.Cleanup(func() { host.MemGiB, host.CPUs, host.WindowsAvailableMemory = mem, cpus, available })
	free := uint64(3584) << 20
	host.MemGiB, host.CPUs = func() int { return 7 }, func() int { return 8 }
	host.WindowsAvailableMemory = func() uint64 { return free }
	hostFreeMemory = func() uint64 { return free }
	s := testServer(t)
	if _, _, err := (cage.ResourceAllocation{Automatic: true}).StartLimits(); err != nil {
		t.Fatal("the start was refused:", err)
	}
	facts := s.failureFacts()
	if !facts.automatic || facts.vm() != vmStopped {
		t.Fatalf("facts %+v, vm %v", facts, facts.vm())
	}
	if f := environmentFailure("up", "启动环境", errors.New("exit status 1"), "exit status 1", facts); !f.Unknown {
		t.Fatalf("start: %+v", f)
	}
	if f := installFailure("安装 Node.js 24", errors.New("exit status 1"), "exit status 1", facts); !f.Unknown {
		t.Fatalf("install step: %+v", f)
	}
	free = 2 << 30
	if f := environmentFailure("up", "启动环境", errors.New("exit status 1"), "exit status 1", s.failureFacts()); f.Reason != "原因是电脑可用内存不足（需要 3 GiB，可用 2.0 GiB）" {
		t.Fatalf("2 GiB free: %+v", f)
	}
}

// While a virtual machine runs, memory is never the cause: it holds the memory
// that is missing, and a start's own message is from an earlier try. When it
// is unclear whether one runs, only that message counts.
func TestMemoryIsNotBlamedWhileAVirtualMachineRuns(t *testing.T) {
	healthyHost(t)
	hostFreeMemory = func() uint64 { return 1 << 30 }
	cause := errors.New("exit status 1")
	for _, activity := range []vmActivity{vmStopped, vmUnclear, vmUp} {
		for _, tc := range []struct {
			name, output string
			facts        failureFacts
			blamed       bool // unless one runs
		}{
			{"unexplained, automatic", "exit status 1", failureFacts{memoryGiB: 4, automatic: true}, activity == vmStopped},
			{"unexplained, by hand", "exit status 1", failureFacts{memoryGiB: 8}, activity == vmStopped},
			{"checked before the start", "Error: " + cage.WindowsStartupMemoryLow + "\nexit status 1", failureFacts{memoryGiB: 4, automatic: true}, true},
			{"checked before taking it all", "Error: " + cage.StartupMemoryNotReserved + "（需要 9 GiB，可用 8.9 GiB）\nexit status 1", failureFacts{memoryGiB: 8, preallocate: true}, true},
			{"QEMU", "QEMU 启动失败：cannot set up guest memory 'pc.ram'\nexit status 1", failureFacts{memoryGiB: 4, automatic: true}, true},
			{"QEMU taking it all", "QEMU 启动失败：cannot set up guest memory 'pc.ram'\nexit status 1", failureFacts{memoryGiB: 8, preallocate: true}, true},
		} {
			tc.facts.activity = func() vmActivity { return activity }
			want := tc.blamed && activity != vmUp
			for step, f := range map[string]*usererror.Failure{
				"start":   environmentFailure("up", "启动环境", cause, tc.output, tc.facts),
				"install": installFailure("安装 Claude Code", cause, tc.output, tc.facts),
			} {
				if f == nil || (strings.Contains(f.Reason, "内存") != want) {
					t.Errorf("%s, %s, vm %v: blamed = %v, want %v: %+v", tc.name, step, activity, !want, want, f)
				}
			}
		}
	}
	// One left running without Lima holds its memory too, and can be stopped.
	f := environmentFailure("up", "启动环境", cause, "exit status 1", failureFacts{memoryGiB: 8, orphaned: func() bool { return true }})
	if f == nil || f.Reason != "原因是上次的虚拟机仍在运行，没能停止" {
		t.Fatalf("left-over virtual machine: %+v", f)
	}
}

// The environment's machine and the one an install builds the base in both
// count. A live owner whose machine does not answer as running is unclear.
func TestVMActivityCoversTheInstallMachine(t *testing.T) {
	s := testServer(t)
	inspect := inspectInstance
	t.Cleanup(func() { inspectInstance = inspect })
	status := map[string]vm.Instance{}
	inspectInstance = func(_ context.Context, _ string, _ bool, name string) (*vm.Instance, error) {
		if inst, ok := status[name]; ok {
			return &inst, nil
		}
		return nil, os.ErrNotExist
	}
	if got := s.vmActivity(); got != vmStopped {
		t.Fatalf("nothing runs: %v", got)
	}
	for _, name := range []string{limaBuildName, cage.InstanceName(s.profile, s.environmentDir())} {
		status = map[string]vm.Instance{name: {Status: vm.Running}}
		if got := s.vmActivity(); got != vmUp {
			t.Errorf("%s runs: %v", name, got)
		}
		status = map[string]vm.Instance{name: {Status: vm.Broken, Orphaned: true}}
		if got := s.vmActivity(); got != vmUp {
			t.Errorf("%s runs without Lima: %v", name, got)
		}
		status = map[string]vm.Instance{name: {Status: vm.Stopped}}
		if got := s.vmActivity(); got != vmStopped {
			t.Errorf("%s is stopped: %v", name, got)
		}
		record := filepath.Join(s.profile, "state", "lima", name, "cage-running.json")
		status = map[string]vm.Instance{name: {Status: vm.Broken}}
		if err := writePrivate(record, map[string]int{"pid": os.Getpid()}); err != nil {
			t.Fatal(err)
		}
		if got := s.vmActivity(); got != vmUnclear {
			t.Errorf("%s does not answer: %v", name, got)
		}
		if err := os.Remove(record); err != nil {
			t.Fatal(err)
		}
	}
	record := filepath.Join(s.profile, "state", "lima", limaBuildName, "cage-running.json")
	if err := os.WriteFile(record, []byte(`{"pid":0}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := s.vmActivity(); got != vmUnclear {
		t.Errorf("an owner that cannot be read: %v", got)
	}
}

// 启动时分配全部内存: a start refused for memory says what it needs, however
// it was refused, and offers the switch and the start. A start nothing
// explains is not one, however little memory is free after it.
func TestMemoryNotReservedNamesTheSwitch(t *testing.T) {
	healthyHost(t)
	tools := []string{"settings:resources", "start"}
	for _, tc := range []struct{ name, output, reason string }{
		{"before QEMU", "Error: " + cage.StartupMemoryNotReserved + "（需要 9 GiB，可用 8.9 GiB）", "原因是无法为启动环境预留足够的内存（需要 9 GiB，可用 8.9 GiB）"},
		{"by QEMU", "QEMU 启动失败：cannot set up guest memory 'pc.ram': no space", "原因是无法为启动环境预留足够的内存"},
	} {
		f := environmentFailure("up", "启动环境", errors.New("exit status 1"), tc.output, failureFacts{memoryGiB: 8, preallocate: true})
		if f == nil || f.Reason != tc.reason || !reflect.DeepEqual(f.Tools, tools) {
			t.Fatalf("%s: %+v", tc.name, f)
		}
		if f.Error() != "启动环境失败，"+tc.reason+"。解决建议：关闭「启动时分配全部内存」，或关闭其他程序减少内存占用。" {
			t.Fatalf("%s: %q", tc.name, f.Error())
		}
	}
	hostFreeMemory = func() uint64 { return 2 << 30 }
	f := environmentFailure("up", "启动环境", errors.New("exit status 1"), "starting\nexit status 1", failureFacts{memoryGiB: 8, preallocate: true})
	if f == nil || !f.Unknown || f.Reason != "原因未识别" {
		t.Fatalf("unexplained start: %+v", f)
	}
}

// A browser that never answers after the start says where and how long (A17).
func TestBrowserNotReadySaysWhereAndHowLong(t *testing.T) {
	f := browserNotReady(9 * time.Second)
	if f.Error() != "启动环境失败，卡在启动浏览器，原因是浏览器连接未就绪（9 秒）。解决建议：重试启动。" || !reflect.DeepEqual(f.Tools, []string{"start", "log"}) {
		t.Fatalf("%q %v", f.Error(), f.Tools)
	}
}

// A stop that had to kill QEMU still succeeds, and leaves one line in the
// simple log (C2).
func TestForcedShutdownLeavesOneLogLine(t *testing.T) {
	s := &Server{}
	var lines []string
	m := &s.jobs
	done := make(chan struct{})
	var operation sync.Mutex
	_, err := m.submit(&operation, "stop", 0, nil, nil, func() error {
		defer close(done)
		s.noteForcedShutdown(`{"level":"warning","msg":"QEMU did not exit in 3m0s, forcibly killing QEMU","time":"2026-11-28T10:00:00+08:00"}`)
		s.noteForcedShutdown("Stopping VM… done")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	<-done
	waitFor(t, func() bool { return !m.snapshot().Running })
	for _, entry := range m.logView().Entries {
		if strings.Contains(entry.Message, "强制结束") {
			lines = append(lines, entry.Message)
		}
	}
	if !reflect.DeepEqual(lines, []string{"虚拟机关闭时间超出预期，已强制结束"}) || m.snapshot().Error != "" {
		t.Fatalf("lines %q, error %q", lines, m.snapshot().Error)
	}
}

// The boot subprocess is vm-start since #1090; its failures still go through
// the start rules (named "up"), while other subprocesses keep their names.
func TestBootSubprocessUsesStartRules(t *testing.T) {
	healthyHost(t)
	if failureOperation("vm-start") != "up" || failureOperation("stop") != "stop" || failureOperation("up") != "up" {
		t.Fatal("vm-start must map to up and nothing else change")
	}
	output := "Warning: VM 'claude-cage-x' was left running without Lima's host agent, cut off: stopping it.\nError: could not stop VM 'claude-cage-x'. See 'agent-vm list'."
	f := environmentFailure(failureOperation("vm-start"), "启动环境", errors.New("exit status 1"), output, failureFacts{})
	if f == nil || f.Next != "重启环境" {
		t.Fatalf("vm-start failure missed the start rules: %+v", f)
	}
}
