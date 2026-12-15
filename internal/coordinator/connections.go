package coordinator

import (
	"strings"

	"github.com/rx1223/sparemill/internal/deviceapi"
)

// Routing uses durable reservations, including finished records awaiting
// unregistration. A lost registration response must not free a host early.
func (c *Coordinator) HasReservation(device, lease string, reg *deviceapi.Registry) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if lease != "" {
		_, ok := c.state.Reservations[lease]
		return ok
	}
	return c.reservationsLocked(device, reg) > 0
}

func (c *Coordinator) ReservationsFor(device string, reg *deviceapi.Registry) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reservationsLocked(device, reg)
}

func (c *Coordinator) reservationsLocked(device string, reg *deviceapi.Registry) int {
	count := 0
	for id, r := range c.state.Reservations {
		if device == "" {
			return 1
		}
		if device != r.Device || !c.clock().Before(r.Expires) {
			continue
		}
		// A stale remote registration must not pin the device across all
		// repositories after an authenticated teardown and lease finish.
		if r.Finished && reg != nil {
			if ev, ok := reg.Evidence(id); ok && ev.DeviceID == device && !ev.VMDeletedAt.IsZero() {
				continue
			}
		}
		count++
	}
	return count
}

// The device registry is shared, but a job report must never include
// another repository's receipts (even in the unmatched count).
func (c *Coordinator) receipts(all []deviceapi.LeaseEvidence) []deviceapi.LeaseEvidence {
	var out []deviceapi.LeaseEvidence
	for _, ev := range all {
		if strings.EqualFold(ev.Repository, c.settings.Repository) || ev.Repository == "" && !c.isolatedHistory {
			out = append(out, ev)
		}
	}
	return out
}
