package cage

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
)

// ResourceAllocation is separate from network configuration: changing a VM's
// capacity does not change its network authorization fingerprint.
type ResourceAllocation struct {
	Automatic bool `json:"automatic"`
	MemoryGiB int  `json:"memory_gib"`
	CPUs      int  `json:"cpus"`
	DiskGiB   int  `json:"disk_gib,omitempty"`
	// Preallocate (启动时分配全部内存) takes the whole memory from the
	// computer at start and keeps it until the environment stops, instead of
	// as it is used. Only where PreallocationSupported.
	Preallocate bool `json:"preallocate,omitempty"`
}

// PreallocationSupported reports whether 启动时分配全部内存 applies here: it
// needs QEMU and the computer's free memory, which only Windows reports.
func PreallocationSupported() bool { return runtime.GOOS == "windows" }

// PreallocatedMinGiB is the least memory Preallocate takes, also for a size
// set by hand (user, 2026-12-01). Automatic memory is never below it.
const PreallocatedMinGiB = WindowsMinAutomaticGiB

const (
	DefaultDiskGiB          = 24
	MinDiskGiB              = 16
	MaxDiskCapGiB           = 512
	DiskShrinkHeadroomBytes = 4 << 30
)

func ResourceAllocationPath(configPath string) string {
	return filepath.Join(filepath.Dir(configPath), "resource-limits.json")
}

// AutomaticMemoryCapGiB bounds the memory an automatically sized VM may grow
// to. The host share (half of host memory by default) stays the ceiling for a
// manually chosen allocation, so a 64 GiB host no longer starts every VM with
// a 32 GiB budget the guest rarely needs.
const AutomaticMemoryCapGiB = 8

// WindowsMinAutomaticGiB is the least memory an automatic allocation gives
// on Windows (user, 2026-12-01), also over the host share: an 8 GiB PC
// reports 7 GiB, whose half is 3. It is a ceiling filled as the environment
// uses it, unless Preallocate takes it all at start.
const WindowsMinAutomaticGiB = 4

func automaticFloorGiB(goos string) int {
	if goos == "windows" {
		return WindowsMinAutomaticGiB
	}
	return 0
}

// hostReserveGiB is the free memory a start leaves to the host and QEMU.
const hostReserveGiB = 1

// AutomaticMemoryGiB is the memory ceiling of an automatic allocation on a
// host whose share is shareGiB.
func AutomaticMemoryGiB(shareGiB int, availableBytes uint64) int {
	ceiling := min(shareGiB, AutomaticMemoryCapGiB)
	if availableBytes > 0 {
		ceiling = min(ceiling, max(2, int(availableBytes>>30)-hostReserveGiB))
	}
	return max(ceiling, automaticFloorGiB(runtime.GOOS))
}

// QEMUGuestMemoryFailure identifies the QEMU error when guest RAM cannot be allocated.
const QEMUGuestMemoryFailure = "cannot set up guest memory"

// WindowsStartupMemoryLow is returned before starting QEMU when the computer
// has too little free memory for a start, even one that takes it as used.
const WindowsStartupMemoryLow = "Windows 可用物理内存不足 3 GiB"

// StartupMemoryNotReserved is returned before starting QEMU when Preallocate
// is on and the computer cannot give the whole memory and keep its reserve.
// Windows would otherwise move other programs' memory to the page file.
const StartupMemoryNotReserved = "无法为启动环境预留足够的内存"

func (a ResourceAllocation) StartLimits() (int, int, error) {
	available := host.WindowsAvailableMemory()
	var sizing uint64
	if a.Automatic {
		if available > 0 && available < 3<<30 {
			return 0, 0, errors.New(WindowsStartupMemoryLow)
		}
		sizing = available
	}
	memory, cpus, err := a.Limits(sizing)
	if err != nil {
		return 0, 0, err
	}
	if need := memory + hostReserveGiB; a.Preallocate && available > 0 && available < uint64(need)<<30 {
		// Rounded down: free memory just short of the need must not read as it.
		free := math.Floor(float64(available)/(1<<30)*10) / 10
		return 0, 0, fmt.Errorf("无法为启动环境预留足够的内存（需要 %d GiB，可用 %.1f GiB）", need, free)
	}
	return memory, cpus, nil
}

func (a ResourceAllocation) Limits(availableBytes uint64) (memory, cpus int, err error) {
	memory, cpus = ResourceLimits()
	if a.Automatic {
		return AutomaticMemoryGiB(memory, availableBytes), cpus, nil
	}
	if a.MemoryGiB < 2 || a.MemoryGiB > memory || a.CPUs < 1 {
		return 0, 0, fmt.Errorf("内存上限须为 2–%d GiB，CPU 须为 1–%d 个逻辑核心", memory, cpus)
	}
	if a.Preallocate && PreallocationSupported() && a.MemoryGiB < PreallocatedMinGiB {
		return 0, 0, fmt.Errorf("打开「启动时分配全部内存」时，内存上限须为 %d–%d GiB", PreallocatedMinGiB, memory)
	}
	// A value saved before this host's ceiling was lowered still starts the
	// environment, at the ceiling.
	return a.MemoryGiB, min(a.CPUs, cpus), nil
}

func LoadResourceAllocation(configPath string) (ResourceAllocation, error) {
	a := ResourceAllocation{Automatic: true}
	b, err := os.ReadFile(ResourceAllocationPath(configPath))
	if errors.Is(err, os.ErrNotExist) {
		return a, nil
	}
	if err != nil {
		return a, err
	}
	if err = json.Unmarshal(b, &a); err != nil {
		return a, err
	}
	return a, nil
}

func ConfiguredResourceLimits(configPath string) (int, int, error) {
	a, err := LoadResourceAllocation(configPath)
	if err != nil {
		return 0, 0, err
	}
	return a.Limits(host.WindowsAvailableMemory())
}

// DiskBounds returns the safe [minGiB, maxGiB] range for manual disk sizing.
// minGiB accounts for observed guest usage plus headroom so a shrink never
// starves the guest filesystem; maxGiB is bounded by the host volume capacity.
func DiskBounds(storageDir string, currentDiskBytes, guestUsedBytes uint64) (minGiB, maxGiB int) {
	minGiB = MinDiskGiB
	if guestUsedBytes > 0 {
		need := int((guestUsedBytes + DiskShrinkHeadroomBytes + (1 << 30) - 1) >> 30)
		if need > minGiB {
			minGiB = need
		}
	}
	maxGiB = 256
	if total, err := DiskVolumeTotalBytes(storageDir); err == nil && total > 0 {
		volGiB := int(total >> 30)
		maxGiB = min(MaxDiskCapGiB, max(64, volGiB))
	}
	currentGiB := int((currentDiskBytes + (1 << 30) - 1) >> 30)
	if currentGiB > maxGiB {
		maxGiB = currentGiB
	}
	if minGiB > maxGiB {
		maxGiB = minGiB
	}
	return minGiB, maxGiB
}

// DiskLimit resolves the effective disk ceiling in GiB for this allocation.
func (a ResourceAllocation) DiskLimit(storageDir string, currentDiskBytes, guestUsedBytes uint64) (int, error) {
	minGiB, maxGiB := DiskBounds(storageDir, currentDiskBytes, guestUsedBytes)
	currentGiB := int((currentDiskBytes + (1 << 30) - 1) >> 30)
	if a.Automatic || a.DiskGiB == 0 {
		if currentGiB > 0 {
			return currentGiB, nil
		}
		return DefaultDiskGiB, nil
	}
	// Shrinking is not offered: see DiskShrinkUnavailable. A smaller saved
	// value keeps the disk as it is, so the environment still starts and the
	// other limits can still be changed however full the disk is.
	if currentGiB > 0 && a.DiskGiB <= currentGiB {
		return currentGiB, nil
	}
	if a.DiskGiB < minGiB || a.DiskGiB > maxGiB {
		return 0, fmt.Errorf("硬盘上限须为 %d–%d GiB", minGiB, maxGiB)
	}
	return a.DiskGiB, nil
}

// DiskShrinkUnavailable is the answer to a request for a smaller disk. The
// offline shrink cannot complete on the supported guest (its early-boot
// mount needs a filesystem type, and each boot grows the root partition
// back), and its rollback could replace the disk of a running machine.
var DiskShrinkUnavailable = errors.New("暂不支持缩小硬盘：当前版本只能扩大硬盘上限，已有数据和硬盘大小保持不变")

// ConfiguredDiskLimit returns the configured disk ceiling for new environment
// setup (defaulting to DefaultDiskGiB when automatic or unset).
func ConfiguredDiskLimit(configPath string) (int, error) {
	a, err := LoadResourceAllocation(configPath)
	if err != nil {
		return 0, err
	}
	return a.DiskLimit(filepath.Dir(configPath), 0, 0)
}
