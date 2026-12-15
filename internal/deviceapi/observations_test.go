package deviceapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
)

func TestAdmissionHeartbeatOnOlderCoordinator(t *testing.T) {
	for _, state := range []string{protocol.WaitingForPower, protocol.WaitingForDisk, protocol.WaitingForIdle, protocol.WaitingForSchedule} {
		t.Run(state, func(t *testing.T) {
			h := protocol.Heartbeat{Offer: protocol.Offer{Arch: "arm64"}, State: state}
			if !validHeartbeat(h) {
				t.Fatal("current Coordinator rejected admission status")
			}
			var states []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var report protocol.Heartbeat
				if err := json.NewDecoder(r.Body).Decode(&report); err != nil {
					t.Error(err)
				}
				states = append(states, report.State)
				if report.State != "paused" {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer srv.Close()
			c, err := NewClient(srv.URL, "token")
			if err != nil {
				t.Fatal(err)
			}
			if err := c.Heartbeat(context.Background(), h); err != nil || !slices.Equal(states, []string{state, "paused"}) {
				t.Fatalf("heartbeat states = %v, err = %v", states, err)
			}
		})
	}
}

func TestObservationsRespectDeviceOwnershipAndRetainIndependentPurgeEvidence(t *testing.T) {
	dir := t.TempDir()
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	scheduler := new(testScheduler)
	srv := httptest.NewServer(Handler(r, scheduler, invalid))
	defer srv.Close()
	pair := func(name string) *Client {
		c, e := NewClient(srv.URL, "")
		if e != nil {
			t.Fatal(e)
		}
		c.token, e = c.Pair(context.Background(), name, testPairingCode(t, r))
		if e != nil {
			t.Fatal(e)
		}
		return c
	}
	ctx := context.Background()
	owner := pair("design workstation")
	stranger := pair("unrelated host")
	h := protocol.Heartbeat{Offer: protocol.Offer{Arch: "arm64", CPUs: 3, MemoryMiB: 2345}, State: "available", CapacityKnown: true}
	if err := owner.Heartbeat(ctx, h); err != nil {
		t.Fatal(err)
	}
	view := r.Snapshots(time.Now())[0]
	if view.State != "available" || view.MemoryMiB != 2345 || view.Arch != "arm64" || !view.CapacityKnown {
		t.Fatalf("unexpected current capacity %+v", view)
	}
	if v := r.Snapshots(view.LastSeen.Add(presenceTTL))[0]; v.State != "unknown" || v.CapacityKnown || v.LastSeen.IsZero() {
		t.Fatalf("stale capacity marked available: %+v", v)
	}
	l, err := owner.Claim(ctx, 3, 2345, "arm64")
	if err != nil || l == nil {
		t.Fatalf("claim: %v", err)
	}
	for _, stage := range []string{protocol.RunnerInterrupted, protocol.VMDeleted} {
		if err := stranger.ReportProgress(ctx, l.ID, stage); err == nil {
			t.Fatalf("foreign device reported %s", stage)
		}
	}
	if err := owner.Finish(ctx, l.ID); err != nil {
		t.Fatal(err)
	}
	e, ok := r.Evidence(l.ID)
	if !ok || !e.VMDeletedAt.IsZero() || !e.RunnerInterruptedAt.IsZero() || !e.AcceptedAt.IsZero() || e.ClaimedAt.IsZero() || e.CPUs != l.CPUs || e.MemoryMiB != l.MemoryMiB {
		t.Fatalf("finish manufactured progress: %+v", e)
	}
	for _, stage := range []string{protocol.Accepted, protocol.VMCreated, protocol.RunnerStarting, protocol.RunnerInterrupted, protocol.VMDeleted} {
		if err := owner.ReportProgress(ctx, l.ID, stage); err != nil {
			t.Fatal(err)
		}
	}
	e, _ = r.Evidence(l.ID)
	if e.DeviceName != "design workstation" || e.AcceptedAt.IsZero() || e.VMCreatedAt.IsZero() || e.RunnerStartingAt.IsZero() || e.RunnerInterruptedAt.IsZero() || e.VMDeletedAt.IsZero() {
		t.Fatalf("missing stages: %+v", e)
	}
	if err := owner.ReportProgress(ctx, l.ID, protocol.VMDeleted); err != nil {
		t.Fatal(err)
	}
	restarted, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	after, ok := restarted.Evidence(l.ID)
	if !ok || after != e {
		t.Fatalf("idempotent progress lost after restart: %+v", after)
	}
	if v := restarted.Snapshots(time.Now())[0]; v.State != "unknown" {
		t.Fatal("process restart reused a live approval")
	}
}
