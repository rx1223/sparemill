package worker

import (
	"context"
	"math"
	"runtime"
	"sync"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
)

// All measurements stay local. CPU units are logical cores, not percentages.
// Only a verified VM belonging to this profile can receive accounting credit.
type hostLoad struct {
	CPU, VMCPU              float64
	VMResidentMiB           int
	Pressure, SwapGrowthMiB int
	Hot, CPUReady           bool
}

const (
	sampleEvery   = 3 * time.Second
	staleAfter    = 4 * sampleEvery
	recoveryDelay = 5 * sampleEvery
)

func SmartSupported() bool { return smartSupported() }

// A single sampler and recovery window serve all slots and Coordinators.
// Polls and heartbeats only read the latest sample and cannot advance recovery.
type LoadMonitor struct {
	mu    sync.RWMutex
	state loadState
}

type loadState struct {
	at, resumeAt       time.Time
	reason             string
	cpu, prevCPU       float64
	resident, pressure int
	active             bool
}

func (m *LoadMonitor) Run(ctx context.Context, dir string, enabled func() bool, changed func()) {
	ticker := time.NewTicker(sampleEvery)
	defer ticker.Stop()
	var sampler hostSampler
	var running bool
	for {
		if enabled() {
			if !running {
				sampler = hostSampler{dir: dir}
				running = true
			}
			v, err := sampler.sample()
			idle, known := currentIdle(ctx)
			if m.record(time.Now(), runtime.NumCPU(), v, err, known && idle < time.Minute) {
				changed()
			}
		} else if running {
			m.mu.Lock()
			m.state = loadState{}
			m.mu.Unlock()
			running = false
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Ignore a single CPU spike. Thermal and memory signals act immediately.
// A missing or stale reading never grants a new VM. Require a continuous
// quiet interval after a stop even if a later sample fails or the Mac sleeps.
func (m *LoadMonitor) record(now time.Time, logical int, v hostLoad, err error, active bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	old := m.state
	next := loadState{at: now, active: active, pressure: v.Pressure, resident: max(0, v.VMResidentMiB), resumeAt: old.resumeAt}
	fresh := !old.at.IsZero() && now.Sub(old.at) < staleAfter
	cpu := max(0, v.CPU-v.VMCPU)
	next.cpu, next.prevCPU = cpu, cpu
	if fresh && old.reason != "sampling" && old.reason != "unavailable" {
		next.cpu = min(cpu, old.prevCPU)
	}
	switch {
	case err != nil || math.IsNaN(v.CPU) || math.IsInf(v.CPU, 0) || logical < 1:
		next.reason = "unavailable"
	case v.Hot:
		next.reason = "thermal"
	case v.Pressure >= 2:
		next.reason = "memory"
	case v.SwapGrowthMiB >= 128:
		next.reason = "swap"
	case !v.CPUReady || (!fresh && !old.at.IsZero()):
		next.reason = "sampling"
	case next.cpu >= .85*float64(logical):
		next.reason = "cpu"
	}
	if next.reason != "" {
		if (next.reason != "sampling" && next.reason != "unavailable") || !old.resumeAt.IsZero() {
			next.resumeAt = now.Add(recoveryDelay)
		}
	} else if !next.resumeAt.IsZero() {
		if old.reason != "recovery" || cpu >= .70*float64(logical) || v.Pressure > 0 || v.SwapGrowthMiB > 0 {
			next.resumeAt = now.Add(recoveryDelay)
		}
		if now.Before(next.resumeAt) {
			next.reason = "recovery"
		} else {
			next.resumeAt = time.Time{}
		}
	}
	m.state = next
	return old.reason != next.reason || old.at.IsZero() || old.active != active || old.pressure != next.pressure
}

// Plan is a single coherent offer for one new VM. Configured ceilings always
// apply, including for prewarming. Existing allocations are never resized.
type Plan struct {
	CPUs, MemoryMiB int
	Sharing         *protocol.Sharing
}

func (p Plan) LoadBlocked() bool {
	return p.Sharing != nil && p.Sharing.Reason != "" && (p.CPUs < 1 || p.MemoryMiB < 512)
}

func (m *LoadMonitor) Plan(logical, total, available int, cfg Resources, used Status) Plan {
	if !cfg.SmartSharing {
		cpu, mem := Remaining(logical, total, available, cfg, used)
		return Plan{CPUs: cpu, MemoryMiB: mem}
	}
	var s loadState
	if m != nil {
		m.mu.RLock()
		s = m.state
		m.mu.RUnlock()
	}
	return s.plan(time.Now(), logical, total, available, cfg, used)
}

func (s loadState) plan(now time.Time, logical, total, available int, cfg Resources, used Status) Plan {
	maxCPU := max(0, logical-cfg.ReserveCPUs)
	maxMem := max(0, total-cfg.ReserveMemoryMiB)
	info := &protocol.Sharing{MaxCPUs: maxCPU, MaxMemoryMiB: maxMem, Reason: s.reason}
	switch {
	case logical <= 0 || total <= 0 || available < 0 || available > total:
		info.Reason = "unavailable"
	case s.at.IsZero():
		info.Reason = "sampling"
	case now.Sub(s.at) >= staleAfter:
		info.Reason = "unavailable"
	}
	// No load reduction is responsible when hardware or the user's
	// configured concurrency would already preclude another guest.
	if used.ActiveVMs >= cfg.Limit() || (logical > 0 && total > 0 &&
		(maxCPU <= used.AllocatedCPUs || maxMem-used.AllocatedMemoryMiB-(used.ActiveVMs+1)*protocol.VMOverheadMiB < 512)) {
		info.Reason = ""
		return Plan{Sharing: info}
	}
	if info.Reason != "" {
		return Plan{Sharing: info}
	}

	// Keep at least one spare core at moderate external load. When someone
	// is actively using the Mac leave an extra core within the shared limit.
	cpu := maxCPU
	if s.active && cpu > protocol.DefaultCPUs {
		cpu--
		info.Reason = "activity"
	}
	idle := max(1, logical-int(math.Ceil(s.cpu))-1)
	if idle < cpu {
		cpu = idle
		info.Reason = "cpu"
	}
	// Only subtract the uncommitted part of existing guest allocations
	// from available memory. Never raise the employee's configured limit.
	credit := min(s.resident, used.AllocatedMemoryMiB)
	buffer := min(2048, max(512, total/32))
	mem := max(0, available+credit-buffer)
	if s.pressure > 0 {
		mem = min(mem, maxMem/2)
	}
	if mem < maxMem && (cpu > used.AllocatedCPUs || s.pressure > 0) {
		info.Reason = "memory"
	}
	cfg.ReserveCPUs = logical - cpu
	info.CPUs, info.MemoryMiB = Remaining(logical, total, mem, cfg, used)
	if info.CPUs < 1 || info.MemoryMiB < 512 {
		info.CPUs, info.MemoryMiB = 0, 0
	}
	return Plan{CPUs: info.CPUs, MemoryMiB: info.MemoryMiB, Sharing: info}
}
