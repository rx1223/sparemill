package coordinator

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/protocol"
)

// Give a simultaneous poll a chance to follow an in-flight registration
// without holding the caller's device and pool locks through a slow scan.
func (c *Coordinator) lockForOffer(ctx context.Context) bool {
	if c.claimMu.TryLock() {
		return true
	}
	if !c.settings.SmartScheduling {
		return false
	}
	retry := time.NewTicker(40 * time.Millisecond)
	defer retry.Stop()
	timeout := time.NewTimer(3 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-timeout.C:
			return false
		case <-retry.C:
			if c.claimMu.TryLock() {
				return true
			}
		}
	}
}

// Fleet is scoped to a single repository's pool. OccupiedElsewhere is
// a slot count on the caller, not an additional CPU or memory charge.
type Fleet struct {
	Peers             []deviceapi.DeviceSnapshot
	OccupiedElsewhere int
	CompetingDemand   bool
}

// HasDemand checks a sibling repository without fetching GitHub or waiting
// on its scheduler. While it is scanning, avoid a speculative boost.
func (c *Coordinator) HasDemand(device string, offer protocol.Offer) bool {
	if c.settings.Docker && !offer.Docker {
		return false
	}
	if !c.claimMu.TryLock() {
		return true
	}
	defer c.claimMu.Unlock()
	return c.clock().Before(c.nextScan) && c.fittingPool(offer.Arch, offer.CPUs, offer.MemoryMiB) != nil &&
		!c.retryBlocksDevice(device, offer.Arch)
}

// MinimumCPUs applies only to labels without an explicit machine size.
func (s *Settings) MinimumCPUs() int {
	if s.SmartScheduling && s.SchedulingMinCPUs > 0 {
		return s.SchedulingMinCPUs
	}
	return s.CPUs
}

func (p *poolDemand) elastic() bool {
	// Unsized architecture labels (including local-ci-*) are canonicalized
	// to the architecture name. All other non-route keys are fixed sizes.
	return p.smart != nil || p.key == "sparemill" || p.key == "arm64" || p.key == "x64"
}

// A plan exists only for the duration of one serialized claim. Peer capacities
// are hints, never reservations. A new poll always rebuilds the plan.
type placement struct {
	id, arch                string
	freeCPU, freeMiB, slots int
	planned, elastic        int
	first                   *poolDemand
}

func (h *placement) fits(p *poolDemand) bool {
	return h.slots > 0 && MatchesArch(p.arch, h.arch) && h.freeCPU >= p.cpus && h.freeMiB >= p.memoryMiB
}

func (h *placement) place(p *poolDemand) {
	if h.first == nil {
		h.first = p
	}
	h.slots--
	h.planned++
	h.freeCPU -= p.cpus
	// Runner's offer already reserves overhead for the first VM.
	h.freeMiB = h.freeMiB - p.memoryMiB - protocol.VMOverheadMiB
	if p.elastic() {
		h.elastic++
	}
}

// Protect every fitting slot before sharing excess resources. Round the
// CPU share up for this lease; the next offer reflects the actual remainder.
func (h *placement) size(base int) (int, int) {
	p := h.first
	if !p.elastic() {
		return p.cpus, p.memoryMiB
	}
	cpuLimit := base
	if base < 8 {
		cpuLimit = min(8, 3*base)
	}
	extra := (h.freeCPU + h.elastic - 1) / h.elastic
	cpu := min(cpuLimit, p.cpus+extra)
	mem := p.memoryMiB
	if cpu > base {
		// Keep the baseline shape warm-pool compatible when not boosting.
		target := min(cpu, 6) * 2048
		spare := (h.freeMiB + protocol.VMOverheadMiB) / h.elastic
		mem += min(spare, max(0, target-mem))
	}
	return cpu, mem
}

// Best fit for fixed labels. Spread elastic work, avoiding a downshift if
// another host can still supply the repository baseline. Prefer the live
// caller on ties so identical machines do not wait on each other.
func (h *placement) better(b *placement, p *poolDemand, base int, caller string) bool {
	if b == nil {
		return true
	}
	var rank int
	if p.elastic() {
		// Compare useful VM sizes. A larger advertised ceiling alone is
		// not a reason to postpone a guest that is already at its cap.
		share := func(a placement) (int, int) {
			a.first = p
			a.place(p)
			return a.size(base)
		}
		aCPU, aMem := share(*h)
		bCPU, bMem := share(*b)
		rank = cmp.Or(cmp.Compare(min(aCPU, base), min(bCPU, base)),
			cmp.Compare(b.planned, h.planned), cmp.Compare(aCPU, bCPU), cmp.Compare(aMem, bMem))
	} else {
		rank = cmp.Or(cmp.Compare(b.freeCPU, h.freeCPU), cmp.Compare(b.freeMiB, h.freeMiB))
	}
	if rank != 0 {
		return rank > 0
	}
	if h.id == caller || b.id == caller {
		return h.id == caller
	}
	return h.id < b.id
}

// Peer offers can briefly predate an in-flight JIT on another HTTP
// handler. Never count that pre-grant capacity as free for the next job.
func (c *Coordinator) peerSlots(d deviceapi.DeviceSnapshot) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	slots := max(1, d.MaxRunners)
	now := c.clock()
	for _, r := range c.state.Reservations {
		if r.Device == d.ID && now.Before(r.Expires) {
			if d.LastSeen.Before(r.issuedAt) {
				return 0
			}
			slots--
		}
	}
	return slots
}

func (c *Coordinator) schedule(device string, offer protocol.Offer, occupied int, fleet []deviceapi.DeviceSnapshot) (*poolDemand, int, int) {
	now := c.clock()
	slots := max(1, offer.MaxRunners)
	// The registry records the live claim before dispatch. A heartbeat
	// arriving during the queue scan may withdraw or shrink it, never
	// enlarge it. Runner checks once more immediately before launch.
	for _, d := range fleet {
		if d.ID != device {
			continue
		}
		if !d.Available(now) || d.Arch != offer.Arch || c.settings.Docker && !d.Docker {
			return nil, 0, 0
		}
		offer.CPUs = min(offer.CPUs, d.CPUs)
		offer.MemoryMiB = min(offer.MemoryMiB, d.MemoryMiB)
		slots = min(slots, max(1, d.MaxRunners))
		break
	}
	fallback := c.fittingPool(offer.Arch, offer.CPUs, offer.MemoryMiB)
	if fallback == nil || slots <= occupied {
		return nil, 0, 0
	}
	hosts := []placement{{id: device, arch: offer.Arch, freeCPU: offer.CPUs, freeMiB: offer.MemoryMiB, slots: slots - occupied}}
	for _, d := range fleet {
		if d.ID == device || !d.Available(now) || c.settings.Docker && !d.Docker || c.retryBlocksDevice(d.ID, d.Arch) {
			continue
		}
		slots := c.peerSlots(d)
		if slots > 0 {
			hosts = append(hosts, placement{id: d.ID, arch: d.Arch, freeCPU: d.CPUs, freeMiB: d.MemoryMiB, slots: slots})
		}
	}

	// Count only authorized, unconsumed permits. Keep narrow labels and
	// large guests from being crowded out by flexible work.
	var pending []*poolDemand
	choices := make(map[*poolDemand]int)
	for _, p := range c.permits {
		if p.count <= 0 || p.smart != nil && !now.Before(p.smart.Deadline) {
			continue
		}
		for i := range hosts {
			if hosts[i].fits(p) {
				choices[p]++
			}
		}
		if choices[p] > 0 {
			pending = append(pending, p)
		}
	}
	slices.SortFunc(pending, func(a, b *poolDemand) int {
		// Once a job has waited a scan interval, protect it from a
		// continuous stream of newer, more restrictive requests.
		if !a.oldest.Equal(b.oldest) && (now.Sub(a.oldest) >= scanInterval || now.Sub(b.oldest) >= scanInterval) {
			return a.oldest.Compare(b.oldest)
		}
		if choices[a] != choices[b] {
			return cmp.Compare(choices[a], choices[b])
		}
		if a.elastic() != b.elastic() {
			if a.elastic() {
				return 1
			}
			return -1
		}
		if (a.arch == AutoArch) != (b.arch == AutoArch) {
			if a.arch == AutoArch {
				return 1
			}
			return -1
		}
		return cmp.Or(cmp.Compare(b.cpus, a.cpus), cmp.Compare(b.memoryMiB, a.memoryMiB),
			a.oldest.Compare(b.oldest), cmp.Compare(a.key, b.key))
	})
	for _, p := range pending {
		for range p.count {
			var best *placement
			for i := range hosts {
				h := &hosts[i]
				if h.fits(p) && h.better(best, p, c.settings.CPUs, device) {
					best = h
				}
			}
			if best == nil {
				break
			}
			best.place(p)
		}
	}
	local := &hosts[0]
	if local.first == nil {
		// Give a better peer one chance to poll. Never strand a job if the
		// peer goes quiet, or wait during a route's collection window.
		if c.preferSince.IsZero() {
			c.preferSince = now
		}
		if now.Sub(c.preferSince) < 3*time.Second && (fallback.smart == nil ||
			fallback.smart.Deadline.Sub(now) > 30*time.Second && fallback.count == fallback.smart.slots) {
			return nil, 0, 0
		}
		local.place(fallback)
	}
	cpu, mem := local.size(c.settings.CPUs)
	return local.first, cpu, mem
}
