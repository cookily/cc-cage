package cage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/usererror"
)

// ResourceLimits keeps the existing host-share policy while replacing the fixed
// 4 GiB / 2 CPU defaults. Zero hardware observations keep those legacy defaults.
func ResourceLimits() (memoryGiB, cpus int) {
	memoryGiB, cpus = host.MemGiB(), host.CPUs()
	if memoryGiB <= 0 {
		memoryGiB = 4
	}
	if cpus <= 0 {
		cpus = 2
	}
	// The automatic minimum stays within what can be set by hand.
	memoryGiB = max(host.Cap("memory", memoryGiB, io.Discard), automaticFloorGiB(runtime.GOOS))
	return memoryGiB, vmCPULimit(runtime.GOOS, host.Cap("cpus", cpus, io.Discard))
}

// WindowsMaxCPUs bounds every VM on a Windows host, manual allocations
// included. QEMU's Windows event loop waits on all virtio queue notifiers with
// one WaitForMultipleObjects call (at most 64 handles), and the boot disk and
// the cloud-init SCSI controller each get one queue per vCPU: from 31 vCPUs
// QEMU aborts with "aio-win32.c: assertion failed: (count < 64)".
const WindowsMaxCPUs = 16

func vmCPULimit(goos string, cpus int) int {
	if goos == "windows" {
		return min(cpus, WindowsMaxCPUs)
	}
	return cpus
}

// resourceProbe runs every two seconds in one shell that stays open, so its
// variables last. Each run starts a single program (it used to be eight) and
// answers with the memory, pressure and CPU. Once a minute (30 runs) it also
// starts resourceScan, which it does not wait for: what the scan finds comes
// with the answer to a later run (resourceScans). timeout ends the scan with
// every program it started, and no other starts while one still runs. A new
// shell starts its first in the third run, so shells that fail at once do not
// add up scans.
var resourceProbe = `LC_ALL=C; export LC_ALL
probes=$((${probes:-0} + 1))
[ -n "${page_size:-}" ] || page_size=$(getconf PAGESIZE)
awk '
$1 ~ /^(MemTotal|MemAvailable|SwapTotal|SwapFree|AnonPages|Shmem|SUnreclaim|KernelStack|PageTables|Percpu):$/ { print $1, $2 }
$1 ~ /^(oom_kill|balloon_inflate|balloon_deflate)$/ { print $1, $2 }
' /proc/meminfo /proc/vmstat
printf 'page_size %s\n' "$page_size"
if [ -r /proc/pressure/memory ]; then
  while IFS= read -r line; do printf '%s\n' "$line"; done < /proc/pressure/memory
fi
IFS= read -r line < /proc/stat; printf '%s\n' "$line"
IFS= read -r line < /proc/sys/kernel/random/boot_id; printf 'boot %s\n' "$line"
if [ "$((probes % 30))" -eq 3 ]; then
  if [ -z "${scan:-}" ] || ! kill -0 "$scan" 2>/dev/null; then
    timeout -k 2 20 /bin/sh -c '` + strings.ReplaceAll(resourceScan, "'", `'\''`) + `' </dev/null 2>/dev/null &
    scan=$!
  fi
fi`

// resourceScan reads the disk, then the programs using most memory, which
// takes longest. It writes each in one go and only once it is complete, so an
// ended scan leaves nothing partial and never splits a line of an answer. A
// program is named by its comm only: arguments can hold private data.
const resourceScan = `df -B1 --output=size,used,avail / 2>/dev/null | awk 'NR==2 {print "disk_root",$1,$2,$3}'
programs=$(cat /proc/[0-9]*/status 2>/dev/null | awk '
/^Name:/ { sub(/^Name:[ \t]*/, ""); gsub(/[^A-Za-z0-9_.:+-]/, "_"); name = $0; anon = 0 }
/^RssAnon:/ { anon = $2; count[name]++; total[name] += anon; if (anon > most[name]) most[name] = anon }
/^VmSwap:/ { total[name] += $2; swap[name] += $2 }
END { for (name in count) print "program", total[name], name, count[name], swap[name] + 0, most[name] }
' | sort -k 2,2nr | head -n 6)
printf '%s\n' "$programs"`

type ResourceSample struct {
	Total             uint64  `json:"total_bytes"`
	Available         uint64  `json:"available_bytes"`
	SwapTotal         uint64  `json:"swap_total_bytes"`
	SwapFree          uint64  `json:"swap_free_bytes"`
	OOMKills          uint64  `json:"oom_kills"`
	Balloon           uint64  `json:"balloon_bytes"`
	Stall             float64 `json:"memory_stall_percent"`
	DiskTotal         uint64  `json:"disk_total_bytes,omitempty"`
	DiskUsed          uint64  `json:"disk_used_bytes,omitempty"`
	DiskAvail         uint64  `json:"disk_avail_bytes,omitempty"`
	Boot              string  `json:"boot_id"`
	cpuTotal, cpuIdle uint64
	// For the log only (memoryUseLog): parts of the used memory by their
	// /proc/meminfo name, and the programs using most of it.
	parts    map[string]uint64
	programs []memoryProgram
}

// memoryProgram is every process with one comm: their anonymous memory with
// swap, the part that is swapped out, and the largest process (without swap).
type memoryProgram struct {
	name              string
	count             uint64
	total, swap, most uint64
}

var memoryProgramName = regexp.MustCompile(`^[A-Za-z0-9_.:+-]{1,64}$`)

func parseMemoryProgram(f []string) (memoryProgram, bool) {
	if len(f) != 6 || !memoryProgramName.MatchString(f[2]) {
		return memoryProgram{}, false
	}
	var n [4]uint64
	for i, field := range []string{f[1], f[3], f[4], f[5]} {
		v, err := strconv.ParseUint(field, 10, 64)
		if err != nil || v > 1<<40 {
			return memoryProgram{}, false
		}
		n[i] = v
	}
	return memoryProgram{name: f[2], count: n[1], total: n[0] << 10, swap: n[2] << 10, most: n[3] << 10}, true
}

// resourceScans gives every sample what resourceScan last found in this boot.
// What it has not found for resourceScanAge, as in a guest too slow for it, is
// unknown rather than out of date.
type resourceScans struct {
	boot                           string
	diskAt, programsAt             time.Time
	diskTotal, diskUsed, diskAvail uint64
	programs                       []memoryProgram
}

const resourceScanAge = 3 * time.Minute

func (l *resourceScans) fill(now time.Time, s *ResourceSample) {
	if l.boot != s.Boot {
		*l = resourceScans{boot: s.Boot}
	}
	if s.DiskTotal > 0 {
		l.diskAt, l.diskTotal, l.diskUsed, l.diskAvail = now, s.DiskTotal, s.DiskUsed, s.DiskAvail
	} else if now.Sub(l.diskAt) < resourceScanAge {
		s.DiskTotal, s.DiskUsed, s.DiskAvail = l.diskTotal, l.diskUsed, l.diskAvail
	}
	if len(s.programs) > 0 {
		l.programsAt, l.programs = now, s.programs
	} else if now.Sub(l.programsAt) < resourceScanAge {
		s.programs = l.programs
	}
}

// memoryUseLog writes what uses the environment's memory to the diagnostics
// log: once it has settled after a start, and whenever it has grown. Logs of
// one run whose memory reached its limit named no owner (2026-12-01).
type memoryUseLog struct {
	boot        string
	first, last time.Time
	low         uint64
}

const (
	memoryUseSettled = 5 * time.Minute
	memoryUseGrowth  = 256 << 20
	memoryUsePause   = 10 * time.Minute
)

// line is the entry due now, or "". low is the least used since the last one.
func (l *memoryUseLog) line(now time.Time, s ResourceSample) string {
	if l.boot != s.Boot {
		*l = memoryUseLog{boot: s.Boot, first: now}
	}
	used := s.Total - s.Available + s.SwapTotal - s.SwapFree
	if l.last.IsZero() {
		if now.Sub(l.first) < memoryUseSettled {
			return ""
		}
	} else {
		l.low = min(l.low, used)
		if used < l.low+memoryUseGrowth || now.Sub(l.last) < memoryUsePause {
			return ""
		}
	}
	l.last, l.low = now, used
	var b strings.Builder
	fmt.Fprintf(&b, "memory use (MiB) used=%d swap=%d", used>>20, (s.SwapTotal-s.SwapFree)>>20)
	for _, name := range []string{"AnonPages", "Shmem", "SUnreclaim", "KernelStack", "PageTables", "Percpu"} {
		if value, ok := s.parts[name]; ok {
			fmt.Fprintf(&b, " %s=%d", name, value>>20)
		}
	}
	if len(s.programs) == 0 {
		b.WriteString("; programs unknown")
		return b.String()
	}
	b.WriteString("; programs, with swap:")
	for _, p := range s.programs {
		fmt.Fprintf(&b, " %s x%d=%d (swap %d, largest %d)", p.name, p.count, p.total>>20, p.swap>>20, p.most>>20)
	}
	return b.String()
}

func parseResources(data []byte) (ResourceSample, error) {
	var s ResourceSample
	var inflated, deflated, pageSize uint64
	seen := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		key := strings.TrimSuffix(f[0], ":")
		n, err := strconv.ParseUint(f[1], 10, 64)
		switch key {
		case "balloon_inflate", "balloon_deflate", "page_size":
			if err != nil || n > 1<<40 {
				return s, errors.New("invalid balloon observation")
			}
			if key == "balloon_inflate" {
				inflated = n
			}
			if key == "balloon_deflate" {
				deflated = n
			}
			if key == "page_size" {
				pageSize = n
			}
		case "MemTotal", "MemAvailable", "SwapTotal", "SwapFree", "oom_kill":
			if err != nil || n > 1<<40 {
				return s, errors.New("invalid guest resource observation")
			}
			seen[key] = true
			switch key {
			case "MemTotal":
				s.Total = n << 10
			case "MemAvailable":
				s.Available = n << 10
			case "SwapTotal":
				s.SwapTotal = n << 10
			case "SwapFree":
				s.SwapFree = n << 10
			case "oom_kill":
				s.OOMKills = n
			}
		case "AnonPages", "Shmem", "SUnreclaim", "KernelStack", "PageTables", "Percpu":
			if err == nil && n <= 1<<40 {
				if s.parts == nil {
					s.parts = map[string]uint64{}
				}
				s.parts[key] = n << 10
			}
		case "program":
			if p, ok := parseMemoryProgram(f); ok && len(s.programs) < 6 {
				s.programs = append(s.programs, p)
			}
		case "some":
			for _, value := range f[1:] {
				if strings.HasPrefix(value, "avg10=") {
					s.Stall, _ = strconv.ParseFloat(strings.TrimPrefix(value, "avg10="), 64)
				}
			}
		case "boot":
			s.Boot = f[1]
		case "disk_root":
			if len(f) >= 4 {
				total, e1 := strconv.ParseUint(f[1], 10, 64)
				used, e2 := strconv.ParseUint(f[2], 10, 64)
				avail, e3 := strconv.ParseUint(f[3], 10, 64)
				if e1 == nil && e2 == nil && e3 == nil && total > 0 && used <= total {
					s.DiskTotal, s.DiskUsed, s.DiskAvail = total, used, avail
				}
			}
		case "cpu":
			// guest/guest_nice are already included in user/nice.
			for i := 1; i < len(f) && i <= 8; i++ {
				v, e := strconv.ParseUint(f[i], 10, 64)
				if e != nil {
					return s, e
				}
				s.cpuTotal += v
				if i == 4 || i == 5 {
					s.cpuIdle += v
				}
			}
		}
	}
	if !seen["MemAvailable"] || !seen["oom_kill"] || s.Total < 256<<20 || s.Available > s.Total || s.SwapFree > s.SwapTotal || len(s.Boot) != 36 || math.IsNaN(s.Stall) || s.Stall < 0 || s.Stall > 100 {
		return s, errors.New("incomplete guest resource observation")
	}
	if inflated != 0 || deflated != 0 {
		if inflated < deflated || pageSize < 4096 || pageSize > 65536 || pageSize&(pageSize-1) != 0 {
			return s, errors.New("invalid balloon counters")
		}
		s.Balloon = (inflated - deflated) * pageSize
	}
	return s, nil
}

type ResourceStatus struct {
	AutomaticAtStart bool            `json:"automatic_at_start,omitempty"`
	Version          int             `json:"version"`
	PID              int             `json:"pid"`
	UpdatedAt        time.Time       `json:"updated_at"`
	ObservedAt       time.Time       `json:"observed_at"`
	Maximum          uint64          `json:"maximum_bytes"`
	Target           uint64          `json:"target_bytes"`
	CPUs             int             `json:"cpus"`
	CPUPercent       float64         `json:"cpu_percent"`
	Guest            *ResourceSample `json:"guest,omitempty"`
	Pressure         bool            `json:"pressure"`
	HostPressure     bool            `json:"host_pressure"`
	// Preallocated: this start took the whole memory and keeps it.
	Preallocated bool   `json:"preallocated,omitempty"`
	Error        string `json:"error,omitempty"`
}

// memoryTarget grows immediately and reclaims only after sustained headroom.
// The requested target is not a measurement of the guest or host's resident RAM.
type memoryPolicy struct {
	maximum, target uint64
	// keep: the whole memory was taken at start (启动时分配全部内存).
	keep      bool
	idleSince time.Time
}

func (p *memoryPolicy) next(now time.Time, s ResourceSample, hostPressure bool) uint64 {
	if p.keep {
		return p.maximum
	}
	const mib = uint64(1 << 20)
	used := s.Total - s.Available + s.SwapTotal - s.SwapFree
	reserve := max(uint64(1<<30), used/4)
	// Kernel bookkeeping and balloon pages are absent from MemTotal.
	desired := min(p.maximum, max(min(uint64(2<<30), p.maximum), ((used+reserve+256*mib+255*mib)/(256*mib))*(256*mib)))
	pressure := s.Available < max(uint64(512*mib), s.Total/8) || s.Stall >= 1
	// Only an imminent out-of-memory condition justifies the whole budget at once.
	severe := s.Available < max(uint64(256*mib), s.Total/16) || s.Stall >= 10
	if pressure || desired > p.target {
		p.idleSince = time.Time{}
		if hostPressure {
			return p.target
		}
		if severe {
			return p.maximum
		}
		if pressure {
			// Grow geometrically instead of jumping to the maximum: a short burst
			// then stops at a modest target, a sustained one still reaches the
			// maximum within a few two-second probes.
			grown := p.target + max(uint64(2<<30), p.target/2)
			return min(p.maximum, max(desired, (grown+256*mib-1)/(256*mib)*(256*mib)))
		}
		return desired
	}
	if desired+512*mib > p.target {
		p.idleSince = time.Time{}
		return p.target
	}
	if p.idleSince.IsZero() {
		p.idleSince = now
	}
	if now.Sub(p.idleSince) < 30*time.Second {
		return p.target
	}
	// Never request another reclamation until the guest reflects the prior one.
	if s.Balloon < p.maximum-p.target {
		return p.target
	}
	// Reclaim a quarter of the excess per probe (at least 256 MiB), so a VM that
	// booted at its maximum does not take minutes to return unused memory.
	step := max(256*mib, (p.target-desired)/4/(256*mib)*(256*mib))
	return max(desired, p.target-step)
}

// StartResourceManager belongs to the VM hostagent, so closing a window cannot
// strand a small balloon target. stop joins the loop before the driver stops.
// preallocated: QEMU took the whole memory at start, and it is never reclaimed.
func StartResourceManager(parent context.Context, dir string, maximum uint64, cpus int, preallocated bool, read func(context.Context, string) ([]byte, error), set func(context.Context, uint64) error) func() {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		p := memoryPolicy{maximum: maximum, target: maximum, keep: preallocated}
		status := ResourceStatus{Version: 1, PID: os.Getpid(), Maximum: maximum, Target: maximum, CPUs: cpus, Preallocated: preallocated}
		if configPath := os.Getenv(ConfigEnv); runtime.GOOS == "windows" && configPath != "" {
			allocation, err := LoadResourceAllocation(configPath)
			status.AutomaticAtStart = err == nil && allocation.Automatic
		}
		var previous ResourceSample
		var scans resourceScans
		var useLog memoryUseLog
		var bootTotal uint64
		var lastError string
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			probeCtx, finish := context.WithTimeout(ctx, 3*time.Second)
			data, err := read(probeCtx, resourceProbe)
			finish()
			var sample ResourceSample
			if err == nil {
				sample, err = parseResources(data)
				if err == nil && sample.Total > maximum {
					err = errors.New("guest memory exceeds VM capacity")
				}
				if err == nil {
					if previous.Boot != sample.Boot {
						bootTotal = sample.Total
					}
					// Some Linux kernels keep MemTotal constant while balloon pages
					// count as used. Subtract them once, also accepting kernels that
					// reduce MemTotal. Balloon counters acknowledge each reclamation.
					if sample.Balloon >= bootTotal {
						err = errors.New("invalid balloon size")
					} else {
						sample.Total = min(sample.Total, bootTotal-sample.Balloon)
						if sample.Available > sample.Total {
							err = errors.New("inconsistent available memory")
						}
					}
				}
			}
			now := time.Now()
			detail := ""
			status.UpdatedAt, status.HostPressure = now, host.MemoryPressure()
			target := p.target
			if err != nil {
				p.idleSince = time.Time{}
				cause := usererror.Reason(err)
				if cause == "" {
					cause = "环境未能返回完整有效的内存与 CPU 数据"
				}
				status.Error = "读取资源用量失败：" + cause + "。自动回收内存已暂停；若持续出现，请在设置中导出诊断包。"
				if preallocated {
					status.Error = "读取资源用量失败：" + cause + "。若持续出现，请在设置中导出诊断包。"
				}
				detail = fmt.Sprintf("%s: %v", status.Error, err)
				// A stalled guest may itself be out of memory. Restore its budget
				// without relying on a command that needs guest RAM to execute.
				if !status.HostPressure {
					target = maximum
				}
			} else {
				status.Error = ""
				scans.fill(now, &sample)
				status.ObservedAt, status.Guest = now, &sample
				status.Pressure = sample.Available < max(uint64(512<<20), sample.Total/8) || sample.Stall >= 1
				if previous.Boot == sample.Boot && sample.cpuTotal > previous.cpuTotal && sample.cpuIdle >= previous.cpuIdle {
					total, idle := sample.cpuTotal-previous.cpuTotal, sample.cpuIdle-previous.cpuIdle
					status.CPUPercent = 100 * float64(total-min(idle, total)) / float64(total)
				}
				if previous.Boot == sample.Boot && sample.OOMKills > previous.OOMKills {
					diagnostics.Log("warn", "resources", fmt.Sprintf("guest OOM kills increased by %d; available=%d target=%d maximum=%d", sample.OOMKills-previous.OOMKills, sample.Available, p.target, maximum))
				}
				if previous.Boot != sample.Boot {
					p.idleSince = time.Time{}
				}
				target = p.next(now, sample, status.HostPressure)
				if line := useLog.line(now, sample); line != "" {
					diagnostics.Log("info", "resources", line)
				}
				previous = sample
			}
			if ctx.Err() != nil {
				return
			}
			if target != p.target {
				changeCtx, finish := context.WithTimeout(ctx, 3*time.Second)
				e := set(changeCtx, target)
				finish()
				if e != nil {
					status.Error = "调整环境内存失败：虚拟机没有接受新的内存目标，当前分配保持不变。请在设置中导出诊断包。"
					detail = fmt.Sprintf("%s: %v", status.Error, e)
				} else {
					p.target, status.Target = target, target
					diagnostics.Log("info", "resources", fmt.Sprintf("memory target=%d maximum=%d", target, maximum))
				}
			}
			if detail != lastError {
				if detail != "" {
					diagnostics.Log("warn", "resources", detail)
				}
				lastError = detail
			}
			if e := writeResourceStatus(dir, status); e != nil && lastError != "status write failed" {
				diagnostics.Log("warn", "resources", "resource status write failed")
				lastError = "status write failed"
			}
		}
	}()
	return func() { cancel(); <-done }
}

func writeResourceStatus(dir string, status ResourceStatus) error {
	data, err := json.Marshal(status)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".resources-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = host.ProtectFile(f.Name()); err != nil {
		f.Close()
		return err
	}
	_, err = f.Write(data)
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, "cage-resources.json"))
}

func ReadResourceStatus(dir string) (ResourceStatus, error) {
	var status ResourceStatus
	f, err := os.Open(filepath.Join(dir, "cage-resources.json"))
	if err != nil {
		return status, err
	}
	defer f.Close()
	err = json.NewDecoder(io.LimitReader(f, 16384)).Decode(&status)
	if err == nil && (status.Version != 1 || time.Since(status.UpdatedAt) > 10*time.Second || time.Until(status.UpdatedAt) > 5*time.Second) {
		err = errors.New("resource observation expired")
	}
	return status, err
}
