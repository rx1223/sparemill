package worker

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
)

// Capacity reports logical CPUs, installed MiB, and currently available MiB.
func Capacity() (int, int, int, error) {
	var total, available int
	switch runtime.GOOS {
	case "linux":
		raw, err := os.ReadFile("/proc/meminfo")
		if err != nil {
			return 0, 0, 0, err
		}
		for _, line := range strings.Split(string(raw), "\n") {
			fields := strings.Fields(line)
			if len(fields) != 3 || fields[2] != "kB" {
				continue
			}
			kb, _ := strconv.ParseUint(fields[1], 10, 64)
			switch fields[0] {
			case "MemTotal:":
				total = int(kb / 1024)
			case "MemAvailable:":
				available = int(kb / 1024)
			}
		}
	case "darwin":
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		raw, err := exec.CommandContext(ctx, "/usr/sbin/sysctl", "-n", "hw.memsize").Output()
		if err != nil {
			return 0, 0, 0, err
		}
		bytes, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
		if err != nil {
			return 0, 0, 0, err
		}
		total = int(bytes / (1024 * 1024))
		raw, err = exec.CommandContext(ctx, "/usr/bin/vm_stat").Output()
		if err != nil {
			return 0, 0, 0, err
		}
		available, err = darwinAvailable(string(raw))
		if err != nil {
			return 0, 0, 0, err
		}
	default:
		return 0, 0, 0, errors.New("此版本支持 macOS 或 Linux 宿主机")
	}
	if total <= 0 || available < 0 || available > total {
		return 0, 0, 0, errors.New("无法读取可信的宿主机内存数据")
	}
	return runtime.NumCPU(), total, available, nil
}

func darwinAvailable(stats string) (int, error) {
	// vm_stat reports a machine-specific page size (often 16 KiB on Apple Silicon).
	header, counts, ok := strings.Cut(stats, "\n")
	_, pageInfo, found := strings.Cut(header, "page size of ")
	fields := strings.Fields(pageInfo)
	if !ok || !found || len(fields) == 0 {
		return 0, errors.New("无法读取 vm_stat 页大小")
	}
	pageSize, err := strconv.ParseUint(fields[0], 10, 32)
	if err != nil || pageSize == 0 {
		return 0, errors.New("vm_stat 页大小无效")
	}
	var pages uint64
	var hasFree bool
	for _, line := range strings.Split(counts, "\n") {
		name, value, _ := strings.Cut(line, ":")
		if name != "Pages free" && name != "Pages inactive" {
			continue
		}
		n, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimSpace(value), "."), 10, 64)
		if err != nil {
			return 0, err
		}
		pages += n
		hasFree = hasFree || name == "Pages free"
	}
	if !hasFree {
		return 0, errors.New("vm_stat 缺少可用内存数据")
	}
	return int(pages * pageSize / (1024 * 1024)), nil
}

// Resources defines how much the employee keeps and when new jobs can start.
type Resources struct {
	SmartSharing     bool `json:",omitempty"`
	ReserveCPUs      int
	ReserveMemoryMiB int
	WarmPool         int // Target idle VMs, zero is opt-out.
	MaxRunners       int // Zero in profiles saved before concurrent VMs.
	OnlyOnAC         bool
	IdleOnly         bool
	Window           TimeWindow
}

func (cfg Resources) Limit() int {
	if cfg.MaxRunners < 1 || cfg.MaxRunners > protocol.MaxSlots {
		return 1
	}
	return cfg.MaxRunners
}

// Shareable returns the maximum vCPUs and guest MiB this host can offer now.
func Shareable(logical, total, available int, cfg Resources) (int, int) {
	return Remaining(logical, total, available, cfg, Status{})
}

// Remaining bounds the next VM by both the shared reservation and the host's
// current memory pressure. Include VMs still starting (not yet resident), and
// a further 512 MiB per hypervisor, until each disk has been reclaimed.
func Remaining(logical, total, available int, cfg Resources, occupied Status) (int, int) {
	if occupied.ActiveVMs >= cfg.Limit() || cfg.ReserveCPUs < 0 || cfg.ReserveMemoryMiB < 0 {
		return 0, 0
	}
	cpu := max(0, logical-cfg.ReserveCPUs) - occupied.AllocatedCPUs
	memory := max(0, min(total-cfg.ReserveMemoryMiB, available)) - occupied.AllocatedMemoryMiB - (occupied.ActiveVMs+1)*protocol.VMOverheadMiB
	return max(0, cpu), max(0, memory)
}
