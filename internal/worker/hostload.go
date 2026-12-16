package worker

import (
	"runtime"
	"time"
)

// hostSampler is owned by a single polling loop. Keep all counters local;
// only the final admission decision should reach the Coordinator.
type hostSampler struct {
	dir      string
	previous hostCounters
}

type hostCounters struct {
	at                     time.Time
	busy, total, swapBytes uint64
	pressure               int
	hot                    bool
	guests                 map[string]guestUsage
}

type guestUsage struct {
	seconds     float64
	residentKiB uint64
}

func (s *hostSampler) sample() (hostLoad, error) {
	now, err := readHostCounters(s.dir)
	if err != nil {
		s.previous = hostCounters{}
		return hostLoad{}, err
	}
	load := now.since(s.previous, runtime.NumCPU())
	s.previous = now
	return load, nil
}

func (now hostCounters) since(last hostCounters, cores int) hostLoad {
	out := hostLoad{Pressure: now.pressure, Hot: now.hot}
	for _, g := range now.guests {
		out.VMResidentMiB += int(g.residentKiB / 1024)
	}
	// Do not use stale measurements after sleep, counter rollover, or
	// an interruption of the sampling loop.
	elapsed := now.at.Sub(last.at)
	if last.at.IsZero() || elapsed <= 0 || elapsed > 30*time.Second || now.total <= last.total || now.busy < last.busy {
		return out
	}
	busy, total := now.busy-last.busy, now.total-last.total
	if busy > total {
		return out
	}
	out.CPUReady = true
	out.CPU = float64(busy) * float64(cores) / float64(total)
	if now.swapBytes > last.swapBytes {
		out.SwapGrowthMiB = int((now.swapBytes - last.swapBytes) >> 20)
	}
	for name, g := range now.guests {
		if prev, ok := last.guests[name]; ok && g.seconds > prev.seconds {
			out.VMCPU += (g.seconds - prev.seconds) / elapsed.Seconds()
		}
	}
	out.VMCPU = min(out.VMCPU, out.CPU)
	return out
}
