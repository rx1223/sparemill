package deviceapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
)

type warmHintScheduler struct {
	testScheduler
	offers chan protocol.Offer
}

func (s *warmHintScheduler) ClaimOffer(_ context.Context, _ string, offer protocol.Offer) (*protocol.Lease, error) {
	s.offers <- offer
	return nil, nil
}

func TestWarmHeaderIsOnlyAnAuthenticatedClaimHint(t *testing.T) {
	r, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &warmHintScheduler{offers: make(chan protocol.Offer, 2)}
	server := httptest.NewServer(Handler(r, s, invalid))
	defer server.Close()
	c, err := NewClient(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	o := protocol.Offer{CPUs: 2, MemoryMiB: 3072, MaxRunners: 1, Docker: true, Arch: "arm64", WarmReady: true}
	if _, err := c.ClaimOffer(ctx, o); err == nil || len(s.offers) != 0 {
		t.Fatal("unauthenticated claim reached scheduler")
	}
	c.token, err = c.Pair(ctx, "Mac", testPairingCode(t, r))
	if err != nil {
		t.Fatal(err)
	}
	for _, warm := range []bool{true, false} {
		o.WarmReady = warm
		if l, err := c.ClaimOffer(ctx, o); err != nil || l != nil {
			t.Fatal(l, err)
		}
		select {
		case got := <-s.offers:
			if got != o {
				t.Fatalf("got %+v want %+v", got, o)
			}
		default:
			t.Fatal("claim missing")
		}
	}
}

func TestSmartSharingHeartbeatAndClaim(t *testing.T) {
	r, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Handler(r, new(testScheduler), invalid))
	defer srv.Close()
	c, err := NewClient(srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	c.token, err = c.Pair(ctx, "Mac", testPairingCode(t, r))
	if err != nil {
		t.Fatal(err)
	}
	send := func(h protocol.Heartbeat) {
		t.Helper()
		if err := c.Heartbeat(ctx, h); err != nil {
			t.Fatal(err)
		}
	}
	status := func() DeviceSnapshot { return r.Snapshots(time.Now())[0] }
	offer := protocol.Offer{Arch: "arm64", Docker: true, MaxRunners: 3, CPUs: 1, MemoryMiB: 4096}
	h := protocol.Heartbeat{Offer: offer, State: "available", CapacityKnown: true, Sharing: &protocol.Sharing{
		MaxCPUs: 6, MaxMemoryMiB: 32768, CPUs: 1, MemoryMiB: 4096, Reason: "cpu"}}
	send(h)
	if l, err := c.ClaimWithSlots(ctx, 1, 3072, "arm64", 3); err != nil || l != nil {
		t.Fatal(l, err)
	}
	got := status()
	if got.Sharing == nil || got.Sharing.Reason != "cpu" || got.Sharing.MemoryMiB != 3072 || got.CPUs != 1 || got.Sharing.MaxCPUs != 6 {
		t.Fatalf("claim lost the reduction or reused old capacity: %+v", got)
	}
	// Returning a snapshot cannot expose a mutable pointer in the registry.
	got.Sharing.Reason = "changed"
	if status().Sharing.Reason != "cpu" {
		t.Fatal("snapshot mutated the registry")
	}
	if stale := r.Snapshots(got.LastSeen.Add(presenceTTL))[0]; stale.Sharing != nil || stale.CapacityKnown {
		t.Fatal("stale host metrics survived")
	}
	h.State = protocol.WaitingForLoad
	h.Sharing.Reason = "thermal"
	h.CPUs, h.MemoryMiB, h.Sharing.CPUs, h.Sharing.MemoryMiB = 0, 0, 0, 0
	send(h)
	if l, err := c.ClaimWithSlots(ctx, 3, 4096, "arm64", 3); err != nil || l != nil {
		t.Fatal("late request bypassed pause", l, err)
	}
	if v := status(); v.State != protocol.WaitingForLoad || v.Sharing == nil || v.Sharing.Reason != "thermal" || v.CapacityKnown {
		t.Fatalf("load pause was overwritten: %+v", v)
	}
	h.State, h.CPUs, h.MemoryMiB = "available", 3, 4096
	h.Sharing.CPUs, h.Sharing.MemoryMiB, h.Sharing.Reason = 3, 4096, ""
	send(h)
	l, err := c.ClaimWithSlots(ctx, 3, 4096, "arm64", 3)
	if err != nil || l == nil {
		t.Fatal("did not recover", err)
	}
	if v := status(); v.Sharing == nil || v.Sharing.CPUs != 0 || v.Sharing.MaxCPUs != 6 || v.CapacityKnown {
		t.Fatalf("pre-claim capacity still offered: %+v", v)
	}
	if err := c.Renew(ctx, l.ID); err != nil {
		t.Fatal(err)
	}
	if err := c.Finish(ctx, l.ID); err != nil {
		t.Fatal(err)
	}
	send(protocol.Heartbeat{Offer: offer, State: "available", CapacityKnown: true})
	if v := status(); v.Sharing != nil || !v.CapacityKnown {
		t.Fatal("legacy or fixed report retained smart data")
	}
}

func TestSmartSharingOnLegacyCoordinator(t *testing.T) {
	reports := make(chan protocol.Heartbeat, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var legacy struct {
			protocol.Offer
			State string `json:"state"`
			Known bool   `json:"capacity_known"`
		}
		d := json.NewDecoder(r.Body)
		d.DisallowUnknownFields()
		if d.Decode(&legacy) != nil || legacy.State == protocol.WaitingForLoad {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		reports <- protocol.Heartbeat{Offer: legacy.Offer, State: legacy.State, CapacityKnown: legacy.Known}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	c, err := NewClient(srv.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	h := protocol.Heartbeat{Offer: protocol.Offer{Arch: "x64", CPUs: 2, MemoryMiB: 4096, MaxRunners: 4, Docker: true},
		State: "available", CapacityKnown: true, Sharing: &protocol.Sharing{MaxCPUs: 6, MaxMemoryMiB: 8192, CPUs: 2, MemoryMiB: 4096, Reason: "cpu"}}
	if err := c.Heartbeat(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	if got := <-reports; got.Offer != h.Offer || got.State != "available" || !got.CapacityKnown {
		t.Fatal(got)
	}
	h.State = protocol.WaitingForLoad
	if err := c.Heartbeat(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	if got := <-reports; got.State != "paused" || got.CPUs != 0 || got.MemoryMiB != 0 || got.CapacityKnown || !got.Docker || got.MaxRunners != 4 {
		t.Fatal(got)
	}
}

func TestSmartSharingRejectsInvalidMetrics(t *testing.T) {
	for _, s := range []protocol.Sharing{
		{CPUs: 2, MaxCPUs: 1}, {MemoryMiB: 1024, MaxMemoryMiB: 512}, {CPUs: -1}, {MemoryMiB: -1}, {Reason: "private process name"},
	} {
		h := protocol.Heartbeat{Offer: protocol.Offer{Arch: "arm64"}, State: "available", Sharing: &s}
		if validHeartbeat(h) {
			t.Fatal(s)
		}
	}
}
