package coordinator

import (
	"time"

	"github.com/rx1223/sparemill/internal/deviceapi"
)

// This is shared VM capacity, not host CPU load. A paused Mac, a resource
// reservation and Smart Sharing can all reduce its offer independently.
type PoolUsage struct {
	Devices       int `json:"devices"`
	Online        int `json:"online"`
	Reporting     int `json:"reporting"`
	FreeCPUs      int `json:"free_cpus"`
	FreeMemoryMiB int `json:"free_memory_mib"`
	// Max fields cover Reporting devices only. Utilization is known only
	// when Reporting == Online and both denominators are positive.
	MaxCPUs       int `json:"max_cpus"`
	MaxMemoryMiB  int `json:"max_memory_mib"`
	UsedCPUs      int `json:"used_cpus"`
	UsedMemoryMiB int `json:"used_memory_mib"`
}
type HealthIssue struct {
	Code  string `json:"code"`
	Count int    `json:"count"`
}

// Match live leases to authenticated guest sizes. Never infer usage from
// ceiling minus offer: unavailable capacity is not necessarily assigned.
func (c *Coordinator) AddAllocations(dst map[string]PoolUsage, receipts []deviceapi.LeaseEvidence) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.state.Reservations) == 0 {
		return
	}
	now := c.clock()
	for _, ev := range c.receipts(receipts) {
		r, ok := c.state.Reservations[ev.LeaseID]
		if !ok || r.Finished || !now.Before(r.Expires) || r.Device != ev.DeviceID || r.RunnerID != ev.RunnerID ||
			ev.RunnerID <= 0 || !ev.VMDeletedAt.IsZero() || ev.CPUs <= 0 || ev.MemoryMiB <= 0 {
			continue
		}
		u := dst[ev.DeviceID]
		u.UsedCPUs += ev.CPUs
		u.UsedMemoryMiB += ev.MemoryMiB
		dst[ev.DeviceID] = u
	}
}

func (d *Dashboard) SetPool(devices []deviceapi.DeviceSnapshot, allocations map[string]PoolUsage, now time.Time) {
	var pool PoolUsage
	problems := map[string]int{}
	for _, host := range devices {
		pool.Devices++
		if host.State == "unknown" || host.LastSeen.IsZero() {
			problems["offline"]++
			continue
		}
		pool.Online++
		switch host.State {
		case "waiting_for_disk":
			problems["disk"]++
		case "error":
			problems["device_error"]++
		}
		if host.Available(now) {
			pool.FreeCPUs += host.CPUs
			pool.FreeMemoryMiB += host.MemoryMiB
		}
		if s := host.Sharing; s != nil {
			pool.Reporting++
			pool.MaxCPUs += s.MaxCPUs
			pool.MaxMemoryMiB += s.MaxMemoryMiB
		}
		a := allocations[host.ID]
		pool.UsedCPUs += a.UsedCPUs
		pool.UsedMemoryMiB += a.UsedMemoryMiB
	}
	d.Pool = pool
	for _, code := range []string{"disk", "device_error", "offline"} {
		if n := problems[code]; n > 0 {
			d.Health = append(d.Health, HealthIssue{code, n})
		}
	}
}

func (d *Dashboard) ObserveGitHub(err error) {
	if err == nil {
		return
	}
	code := "github_sync"
	if repositoryAccessRevoked(err) {
		code = "github_auth"
	}
	for _, existing := range d.Health {
		if existing.Code == code {
			return
		}
	}
	d.Health = append(d.Health, HealthIssue{code, 1})
}
