package worker

import (
	"context"

	"github.com/rx1223/sparemill/internal/protocol"
)

// VMCapacity describes hardware headroom, never a promise that a team can
// place a job. Different teams can request different guest sizes.
type VMCapacity struct {
	Active           int    `json:"active"`
	Additional       int    `json:"additional"`
	ExampleCPU       int    `json:"example_cpu"`
	ExampleMemoryMiB int    `json:"example_memory_mib"`
	DiskKnown        bool   `json:"disk_known"`
	DiskFreeMiB      uint64 `json:"disk_free_mib"`
	DiskRequiredGiB  int    `json:"disk_required_gib"`
	DiskPerVMGiB     int    `json:"disk_per_vm_gib"`
	HostReserveGiB   int    `json:"host_reserve_gib"`
	Limit            string `json:"limit"`
	OfferState       string `json:"offer_state,omitempty"`
}

func (p Plan) EstimateCapacity(ctx context.Context, cfg Resources, used Status) VMCapacity {
	free, known := storageFree(ctx)
	return p.estimate(cfg, used, free, known)
}

func estimateCapacity(logical, total, available int, cfg Resources, used Status, free uint64, known bool) VMCapacity {
	return (*LoadMonitor)(nil).Plan(logical, total, available, cfg, used).estimate(cfg, used, free, known)
}

func (p Plan) estimate(cfg Resources, used Status, free uint64, known bool) VMCapacity {
	cpu, mem := p.CPUs, p.MemoryMiB
	v := VMCapacity{Active: used.ActiveVMs, ExampleCPU: WarmCPUs, ExampleMemoryMiB: WarmMemoryMiB, DiskKnown: known,
		DiskFreeMiB: free >> 20, DiskRequiredGiB: requiredDiskGiB(used.ActiveVMs),
		DiskPerVMGiB: guestDiskGiB, HostReserveGiB: admissionDiskGiB - guestDiskGiB, OfferState: used.OfferState}
	if used.State != "working" && used.State != "cleanup" {
		v.OfferState = used.State
	}
	for {
		switch {
		case used.ActiveVMs >= cfg.Limit():
			v.Limit = "parallel"
		case p.LoadBlocked():
			v.Limit = "load"
		case !known:
			v.Limit = "unavailable"
		case free < uint64(requiredDiskGiB(used.ActiveVMs))*gib:
			v.Limit = "disk"
		case cpu < v.ExampleCPU:
			v.Limit = "cpu"
		case mem < v.ExampleMemoryMiB:
			v.Limit = "memory"
		default:
			v.Additional++
			used.ActiveVMs++
			cpu -= v.ExampleCPU
			mem -= v.ExampleMemoryMiB + protocol.VMOverheadMiB
			continue
		}
		return v
	}
}
