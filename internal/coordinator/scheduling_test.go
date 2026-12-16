package coordinator

import (
	"context"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/protocol"
)

func TestSchedulingProtectsScarceArchitecture(t *testing.T) {
	ctx := context.Background()
	c, _, count := autoQueue(t, "sparemill-4cpu-4gib", "local-ci-arm64")
	c.settings.SmartScheduling = true
	arm := protocol.Offer{Arch: "arm64", CPUs: 4, MemoryMiB: 8192}
	x64 := protocol.Offer{Arch: "x64", CPUs: 6, MemoryMiB: 16384}
	observe := func() Fleet {
		return Fleet{Peers: []deviceapi.DeviceSnapshot{
			{ID: "arm", Arch: arm.Arch, CPUs: arm.CPUs, MemoryMiB: arm.MemoryMiB, LastSeen: c.clock(), CapacityKnown: true, State: "available"},
			{ID: "intel", Arch: x64.Arch, CPUs: x64.CPUs, MemoryMiB: x64.MemoryMiB, LastSeen: c.clock(), CapacityKnown: true, State: "available"},
		}}
	}
	l, err := c.ClaimWithFleet(ctx, "arm", arm, observe)
	if err != nil || l == nil || l.JITConfig != "sparemill-arm64,local-ci-arm64" || l.CPUs != 4 || l.MemoryMiB != 8192 {
		t.Fatalf("only arm64 host was not reserved for arm64: %v", err)
	}
	l, err = c.ClaimWithFleet(ctx, "intel", x64, observe)
	if err != nil || l == nil || l.JITConfig != "sparemill-4cpu-4gib" || l.CPUs != 4 || l.MemoryMiB != 4096 || count.Load() != 2 {
		t.Fatalf("fixed guest changed: %v", err)
	}
}

func TestSchedulingPlacementLimits(t *testing.T) {
	for _, tc := range []struct {
		name                                 string
		jobs, base, cpu, mem, slots, minimum int
		wantCPU, wantMem                     int
	}{
		{"one-small-offer", 1, 2, 1, 32768, 4, 0, 0, 0},
		{"below-memory-floor", 1, 2, 12, 3071, 4, 1, 0, 0},
		{"one-slot", 8, 2, 20, 65536, 1, 1, 6, 12288},
		{"legacy-one-slot", 8, 2, 6, 12288, 0, 0, 6, 12288},
		{"eight-cpu-boost-limit", 1, 4, 20, 65536, 4, 1, 8, 12288},
		{"high-baseline", 1, 10, 20, 65536, 4, 0, 10, 3072},
		{"second-guest-just-fits", 2, 2, 6, 6656, 4, 0, 3, 3072},
		{"second-guest-lacks-overhead", 2, 2, 6, 6655, 4, 0, 6, 6655},
		{"memory-fair-share", 2, 2, 6, 8704, 4, 1, 3, 4096},
		{"reserve-next-guest", 2, 2, 3, 6656, 4, 1, 2, 3072},
		{"compatible-warm-size", 3, 2, 6, 32768, 4, 0, 2, 3072},
	} {
		t.Run(tc.name, func(t *testing.T) {
			labels := make([]string, tc.jobs)
			for i := range labels {
				labels[i] = "sparemill"
			}
			c, _, _ := autoQueue(t, labels...)
			c.settings.CPUs, c.settings.SmartScheduling, c.settings.SchedulingMinCPUs = tc.base, true, tc.minimum
			l, err := c.ClaimOffer(context.Background(), "host", protocol.Offer{CPUs: tc.cpu, MemoryMiB: tc.mem, MaxRunners: tc.slots, Arch: "arm64"})
			if err != nil {
				t.Fatal(err)
			}
			if l == nil && tc.wantCPU == 0 {
				return
			}
			if l == nil || l.CPUs != tc.wantCPU || l.MemoryMiB != tc.wantMem {
				t.Fatalf("expected %d vCPU and %d MiB, got %v", tc.wantCPU, tc.wantMem, l)
			}
		})
	}
}

func TestSchedulingPeerMustBeUsable(t *testing.T) {
	for _, mode := range []string{"gone", "stale", "paused", "no-docker", "no-capacity", "pre-grant", "stopped-polling", "urgent-route"} {
		t.Run(mode, func(t *testing.T) {
			f, c := newFixture(t)
			c.settings.SmartScheduling, c.settings.Docker = true, true
			p := &poolDemand{key: "sparemill", arch: AutoArch, cpus: 2, memoryMiB: 3072, count: 1}
			c.permits = map[string]*poolDemand{p.key: p}
			d := deviceapi.DeviceSnapshot{ID: "peer", Arch: "arm64", CPUs: 8, MemoryMiB: 16384, MaxRunners: 4, CapacityKnown: true, Docker: true, LastSeen: f.now, State: "available"}
			switch mode {
			case "gone":
				d.LastSeen = time.Time{}
			case "stale":
				d.LastSeen = f.now.Add(-time.Minute)
			case "paused":
				d.State = "paused"
			case "no-docker":
				d.Docker = false
			case "no-capacity":
				d.CapacityKnown = false
			case "pre-grant":
				c.state.Reservations["old"] = reservation{Device: "peer", issuedAt: f.now, Expires: f.now.Add(time.Minute)}
				d.LastSeen = f.now.Add(-time.Second)
			case "urgent-route":
				p.smart = &smartRoute{slots: 1, Deadline: f.now.Add(18 * time.Second)}
			}
			offer := protocol.Offer{Arch: "x64", CPUs: 2, MemoryMiB: 4096, Docker: true}
			got, cpu, mem := c.schedule("mine", offer, 0, []deviceapi.DeviceSnapshot{d})
			if mode == "stopped-polling" {
				if got != nil {
					t.Fatal("peer not preferred")
				}
				f.now = f.now.Add(12 * time.Second)
				got, cpu, mem = c.schedule("mine", offer, 0, []deviceapi.DeviceSnapshot{d})
			}
			if got != p || cpu != 2 || mem != 3072 || p.count != 1 {
				t.Fatal("missed offer or changed pool")
			}
		})
	}
}

func TestSchedulingConcurrentOffers(t *testing.T) {
	for _, labels := range [][]string{{"sparemill"}, {"sparemill", "sparemill"}} {
		c, _, count := autoQueue(t, labels...)
		c.settings.SmartScheduling = true
		offer := protocol.Offer{Arch: "arm64", CPUs: 6, MemoryMiB: 16384, MaxRunners: 4}
		fleet := Fleet{}
		for _, id := range []string{"A", "B"} {
			fleet.Peers = append(fleet.Peers, deviceapi.DeviceSnapshot{ID: id, Arch: offer.Arch, CPUs: offer.CPUs, MemoryMiB: offer.MemoryMiB, MaxRunners: 4, LastSeen: c.clock(), State: "available", CapacityKnown: true})
		}
		start := make(chan struct{})
		results := make(chan *protocol.Lease, 2)
		for _, id := range []string{"A", "B"} {
			go func() {
				<-start
				l, err := c.ClaimWithFleet(context.Background(), id, offer, func() Fleet { return fleet })
				if err != nil {
					t.Error(err)
				}
				results <- l
			}()
		}
		close(start)
		got := 0
		for range 2 {
			if l := <-results; l != nil {
				got++
				if l.CPUs != 6 || l.MemoryMiB != 12288 {
					t.Error("wrong VM size")
				}
			}
		}
		if got != len(labels) || c.Active() != got || count.Load() != int64(got) {
			t.Fatalf("want %d grants, got %d, registrations=%d", len(labels), got, count.Load())
		}
	}
}

func TestSchedulingRechecksLiveOffer(t *testing.T) {
	for _, tc := range []struct {
		name, state                       string
		cpu, mem, slots, wantCPU, wantMem int
	}{
		{"reduced", "available", 3, 4096, 2, 3, 4096},
		{"recovered", "available", 12, 65536, 4, 6, 12288},
		{"paused", "paused", 6, 16384, 2, 0, 0},
		{"load", protocol.WaitingForLoad, 6, 16384, 2, 0, 0},
		{"memory-dropped", "available", 6, 3071, 2, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, count := autoQueue(t, "sparemill")
			c.settings.SmartScheduling = true
			o := protocol.Offer{Arch: "arm64", CPUs: 6, MemoryMiB: 12288, MaxRunners: 2}
			l, err := c.ClaimWithFleet(context.Background(), "host", o, func() Fleet {
				if c.permits["sparemill"] == nil {
					t.Fatal("observation occurred before scan")
				}
				d := deviceapi.DeviceSnapshot{ID: "host", Arch: o.Arch, LastSeen: c.clock(), CapacityKnown: true, State: tc.state, CPUs: tc.cpu, MemoryMiB: tc.mem, MaxRunners: tc.slots}
				return Fleet{Peers: []deviceapi.DeviceSnapshot{d}}
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantCPU == 0 {
				if l != nil || count.Load() != 0 || c.permits["sparemill"].count != 1 {
					t.Fatal("consumed withdrawn capacity")
				}
				return
			}
			if l == nil || l.CPUs != tc.wantCPU || l.MemoryMiB != tc.wantMem {
				t.Fatal("ignored live limits")
			}
		})
	}
}

func TestSchedulingDoesNotWaitForEquivalentCapacity(t *testing.T) {
	c, _, _ := autoQueue(t, "sparemill")
	c.settings.SmartScheduling = true
	o := protocol.Offer{Arch: "arm64", CPUs: 6, MemoryMiB: 12288, MaxRunners: 1}
	d := deviceapi.DeviceSnapshot{ID: "other", Arch: "arm64", LastSeen: c.clock(), CapacityKnown: true, State: "available", CPUs: 32, MemoryMiB: 65536, MaxRunners: 4}
	l, err := c.ClaimWithFleet(context.Background(), "now", o, func() Fleet { return Fleet{Peers: []deviceapi.DeviceSnapshot{d}} })
	if err != nil || l == nil || l.CPUs != 6 || l.MemoryMiB != 12288 {
		t.Fatal("deferred despite equal VM sizes", err)
	}
}
