package worker

import "context"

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

func EstimateCapacity(ctx context.Context, logical, total, available int, cfg Resources, used Status) VMCapacity {
	free, known := storageFree(ctx)
	return estimateCapacity(logical, total, available, cfg, used, free, known)
}

func estimateCapacity(logical, total, available int, cfg Resources, used Status, free uint64, known bool) VMCapacity {
	v := VMCapacity{Active: used.ActiveVMs, ExampleCPU: WarmCPUs, ExampleMemoryMiB: WarmMemoryMiB, DiskKnown: known,
		DiskFreeMiB: free >> 20, DiskRequiredGiB: requiredDiskGiB(used.ActiveVMs),
		DiskPerVMGiB: guestDiskGiB, HostReserveGiB: admissionDiskGiB - guestDiskGiB, OfferState: used.OfferState}
	if used.State != "working" && used.State != "cleanup" {
		v.OfferState = used.State
	}
	for {
		cpu, mem := Remaining(logical, total, available, cfg, used)
		switch {
		case used.ActiveVMs >= cfg.Limit():
			v.Limit = "parallel"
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
			used.AllocatedCPUs += v.ExampleCPU
			used.AllocatedMemoryMiB += v.ExampleMemoryMiB
			continue
		}
		return v
	}
}
