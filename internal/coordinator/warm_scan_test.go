package coordinator

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
)

// Replay an empty sweep just before an 11s decision window opens. A ready
// guest claims every 2s, but the ordinary queue snapshot lasts 12s.
func TestWarmOfferCanDiscoverNewRouteBeforeCachedSweepExpires(t *testing.T) {
	for _, denied := range []bool{false, true} {
		s := setupSmart(t)
		s.job.Name = "route / sparemill-route-v1-main-8-15"
		start := s.now
		s.job.StartedAt = start.Add(time.Second)
		s.denyAfterScan = denied
		var checks, scans int
		s.c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Path, "/actions/runs") && r.URL.Query().Get("status") == "in_progress" {
				if r.Header.Get("If-None-Match") == `"empty"` {
					checks++
				} else {
					scans++
				}
				if s.now == start {
					resp := queueReply(200, map[string]any{"workflow_runs": []workflowRun{}})
					resp.Header.Set("ETag", `"empty"`)
					return resp, nil
				}
			}
			return s.handle(r)
		})
		claim := func(warm bool) *protocol.Lease {
			l, err := s.c.ClaimOffer(context.Background(), "device", protocol.Offer{CPUs: 2, MemoryMiB: 3072, Arch: "arm64", WarmReady: warm})
			if err != nil {
				t.Fatal(err)
			}
			return l
		}
		if claim(true) != nil {
			t.Fatal("empty sweep gave a lease")
		}
		s.now = start.Add(4 * time.Second)
		if claim(false) != nil || checks != 0 || scans != 1 {
			t.Fatal("normal claim accelerated")
		}
		l := claim(true)
		if (l != nil) == denied || checks != 1 || scans != 2 || s.permissionReads != 2 {
			t.Fatalf("early check did not lead to a fresh trusted scan: issued=%t denied=%t checks=%d scans=%d permissions=%d", l != nil, denied, checks, scans, s.permissionReads)
		}
	}
}

func TestWarmShortRouteUsesExistingVMInsteadOfElasticBoost(t *testing.T) {
	for _, tc := range []struct {
		seconds           string
		warm, wantDefault bool
	}{
		{"15", true, true},
		{"120", true, false},
		{"15", false, false},
	} {
		s := setupSmart(t)
		s.c.settings.SmartScheduling = true
		s.job.Name = "route / sparemill-route-v1-main-8-" + tc.seconds
		l, err := s.c.ClaimOffer(context.Background(), "warm", protocol.Offer{CPUs: 6, MemoryMiB: 16384, Arch: "arm64", MaxRunners: 1, WarmReady: tc.warm})
		if err != nil || l == nil {
			t.Fatalf("missing lease: %v", err)
		}
		if fits := l.CPUs == protocol.DefaultCPUs && l.MemoryMiB == protocol.DefaultMemoryMiB; fits != tc.wantDefault {
			t.Fatalf("window %s warm %t: got %d vCPU / %d MiB", tc.seconds, tc.warm, l.CPUs, l.MemoryMiB)
		}
	}
}

func TestWarmHintsBoundedAcrossDevices(t *testing.T) {
	s := setupSmart(t)
	now := s.now
	checks, scans := 0, 0
	s.c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/actions/runs") && r.URL.Query().Get("status") == "in_progress" {
			if r.Header.Get("If-None-Match") == `"empty"` {
				checks++
				return queueReply(http.StatusNotModified, nil), nil
			}
			scans++
			resp := queueReply(200, map[string]any{"workflow_runs": []workflowRun{}})
			resp.Header.Set("ETag", `"empty"`)
			return resp, nil
		}
		return s.handle(r)
	})
	for i := 0; i <= 12; i++ {
		s.now = now.Add(time.Duration(i) * time.Second)
		for _, id := range []string{"A", "B", "C"} {
			l, err := s.c.ClaimOffer(context.Background(), id, protocol.Offer{CPUs: 2, MemoryMiB: 3072, Arch: "arm64", WarmReady: true})
			if l != nil || err != nil {
				t.Fatal(l, err)
			}
		}
	}
	if scans != 2 || checks != 2 {
		t.Fatalf("full scans=%d conditional checks=%d", scans, checks)
	}
	s.now = now.Add(16 * time.Second)
	s.c.api.optionalReset = time.Now().Add(time.Minute)
	if l, err := s.c.ClaimOffer(context.Background(), "A", protocol.Offer{CPUs: 2, MemoryMiB: 3072, Arch: "arm64", WarmReady: true}); l != nil || err != nil || checks != 2 || scans != 2 {
		t.Fatal("extra read with little quota left", checks, scans, err)
	}
}

// The run list can remain byte-for-byte unchanged while GitHub assigns a
// previously queued route to a hosted runner.
func TestWarmQueuedRouteStartsInKnownRun(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		deny, unchanged, stayQueued bool
	}{
		{name: "same-run-id"},
		{name: "unchanged-etag", unchanged: true},
		{name: "writer-revoked", unchanged: true, deny: true},
		{name: "stuck-in-queue", unchanged: true, stayQueued: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := setupSmart(t)
			s.job.Name = "route / sparemill-route-v1-main-8-15"
			s.job.Status, s.job.StartedAt = "queued", time.Time{}
			s.denyAfterScan = tc.deny
			start := s.now
			var scans, checks, probes int
			s.c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/actions/runs") && r.URL.Query().Get("status") == "in_progress" {
					if r.Header.Get("If-None-Match") == `"known"` {
						checks++
						if tc.unchanged {
							return queueReply(http.StatusNotModified, nil), nil
						}
					} else {
						scans++
					}
					resp := queueReply(200, map[string]any{"workflow_runs": []workflowRun{s.run}})
					resp.Header.Set("ETag", `"known"`)
					return resp, nil
				}
				if strings.HasSuffix(r.URL.Path, "/actions/jobs/91") {
					probes++
				}
				return s.handle(r)
			})
			claim := func(second int, warm bool) *protocol.Lease {
				s.now = start.Add(time.Duration(second) * time.Second)
				l, err := s.c.ClaimOffer(context.Background(), "device", protocol.Offer{CPUs: 2, MemoryMiB: 3072, Arch: "arm64", WarmReady: warm})
				if err != nil {
					t.Fatal(err)
				}
				return l
			}
			if claim(0, true) != nil || claim(2, true) != nil || claim(4, false) != nil || checks+probes+s.permissionReads != 0 {
				t.Fatal("a queued marker, early poll, or cold claim triggered an extra read or registration")
			}
			if tc.stayQueued {
				for i := 4; i <= 24; i++ {
					if claim(i, true) != nil {
						t.Fatal("registration for queued job")
					}
				}
				if checks != 4 || scans != 3 || probes != 2 || s.permissionReads != 0 {
					t.Fatalf("unexpected repeated probes: checks=%d scans=%d probes=%d permissions=%d", checks, scans, probes, s.permissionReads)
				}
				return
			}
			s.job.Status, s.job.StartedAt = "in_progress", start.Add(time.Second)
			l := claim(4, true)
			if (l != nil) == tc.deny || scans != 2 || checks != 1 || s.permissionReads != 2 {
				t.Fatalf("missing fresh, authorized scan: issued=%t scans=%d checks=%d permissions=%d", l != nil, scans, checks, s.permissionReads)
			}
		})
	}
}
