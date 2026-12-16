package apps

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/rx1223/sparemill/internal/protocol"
)

func TestSchedulingFleet(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{"prefer-stronger", "pool-excludes-peer", "peer-slot-in-use", "peer-load-changes"} {
		t.Run(mode, func(t *testing.T) {
			dir, api := multiFixture(t, false)
			h := openMulti(t, dir)
			c := h.current()
			adminRequest(t, c, "POST", "/cli/configure", `{"repository":"org/first","cpus":2,"memory_mib":2048,"smart_scheduling":true}`, 200)
			server := httptest.NewServer(c.deviceHandler())
			defer server.Close()
			weak, id := pairPoolDevice(t, h, server.URL)
			strong, peerID := pairPoolDevice(t, h, server.URL)
			if mode == "pool-excludes-peer" {
				assignTestPool(t, h, "org/first", createTestPool(t, h, "Only A", id))
			}
			hb := protocol.Heartbeat{Offer: protocol.Offer{Arch: "arm64", CPUs: 6, MemoryMiB: 16384, MaxRunners: 1}, State: "available", CapacityKnown: true}
			if mode == "peer-slot-in-use" {
				// The second repository occupies B's sole slot. Simulate a
				// delayed available heartbeat carrying its pre-claim capacity.
				requireOK(t, h.addWithPool(ctx, "org/first", "pat", "org/second", "", "fixture-second", allDevices))
				requireOK(t, strong.Heartbeat(ctx, hb))
				lease, err := h.current().Claim(ctx, peerID, 6, 16384, "arm64")
				requireOK(t, err)
				if lease == nil || lease.Repository != "org/second" {
					t.Fatal("second repo did not take B")
				}
			}
			requireOK(t, strong.Heartbeat(ctx, hb))
			lease, err := weak.Claim(ctx, 2, 3072, "arm64")
			requireOK(t, err)
			want := 2
			switch mode {
			case "prefer-stronger", "peer-load-changes":
				if lease != nil || api.registered.Load() != 0 {
					t.Fatal("premature registration")
				}
				if mode == "prefer-stronger" {
					lease, err = strong.Claim(ctx, 6, 16384, "arm64")
					want = 6
				} else {
					hb.State = protocol.WaitingForLoad
					requireOK(t, strong.Heartbeat(ctx, hb))
					lease, err = weak.Claim(ctx, 2, 3072, "arm64")
				}
				requireOK(t, err)
			}
			if lease == nil || lease.CPUs != want || lease.JITConfig != "jit-first" {
				t.Fatalf("expected %d vCPU lease for first repository", want)
			}
		})
	}
}

func TestSchedulingPreservesCapacityForKnownSiblingDemand(t *testing.T) {
	ctx := context.Background()
	dir, _ := multiFixture(t, false)
	h := openMulti(t, dir)
	first := h.current()
	adminRequest(t, first, "POST", "/cli/configure", `{"repository":"org/first","cpus":2,"memory_mib":2048,"smart_scheduling":true}`, 200)
	requireOK(t, h.addWithPool(ctx, "org/first", "pat", "org/second", "", "fixture-second", allDevices))
	second := h.current()
	server := httptest.NewServer(first.deviceHandler())
	defer server.Close()
	client, _ := pairPoolDevice(t, h, server.URL)
	requireOK(t, client.Heartbeat(ctx, protocol.Heartbeat{Offer: protocol.Offer{Arch: "arm64", CPUs: 6, MemoryMiB: 16384, MaxRunners: 2}, State: "available", CapacityKnown: true}))
	if _, err := second.engine.Queue(ctx); err != nil {
		t.Fatal(err)
	}
	l, err := client.ClaimWithSlots(ctx, 6, 16384, "arm64", 2)
	requireOK(t, err)
	if l == nil || l.JITConfig != "jit-first" || l.CPUs != 2 || l.MemoryMiB != 2048 {
		t.Fatal("first repo consumed shared resources before a waiting sibling")
	}
	l, err = client.ClaimWithSlots(ctx, 4, 13824, "arm64", 2)
	requireOK(t, err)
	if l == nil || l.JITConfig != "jit-second" {
		t.Fatal("second repo could not claim")
	}
}
