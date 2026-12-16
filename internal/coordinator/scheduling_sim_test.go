package coordinator

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/worker"
)

// Simulate a single route decision, with no job finishing during placement.
// Runner capacity, queue discovery, JIT grants and readiness publication are
// real code. VM startup and GitHub are simulated, so these are allocations
// and uncovered slots, not measured CPU load, runtimes or billed minutes.
func TestSmartSchedulingSimulation(t *testing.T) {
	for _, tc := range []struct {
		name         string
		jobs         int
		smart        bool
		floor        int
		limitedA     bool
		wantA, wantB []int
	}{
		{"two/fixed", 2, false, 0, false, []int{2}, []int{2}},
		{"two/smart", 2, true, 0, false, []int{6}, []int{6}},
		{"two/smart-min1", 2, true, 1, false, []int{6}, []int{6}},
		{"eight/fixed", 8, false, 0, false, []int{2, 2, 2}, []int{2, 2, 2}},
		{"eight/smart", 8, true, 0, false, []int{2, 2, 2}, []int{2, 2, 2}},
		{"eight/smart-min1", 8, true, 1, false, []int{1, 1, 2, 2}, []int{1, 1, 2, 2}},
		{"limited/fixed", 8, false, 0, true, nil, []int{2, 2, 2}},
		{"limited/smart-min1", 8, true, 1, true, []int{1}, []int{1, 1, 2, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := setupSmart(t)
			s.job.Name = fmt.Sprintf("route / sparemill-route-v1-unit-%d-120", tc.jobs)
			s.c.settings.SmartScheduling, s.c.settings.SchedulingMinCPUs = tc.smart, tc.floor
			// Extend the two-runner GitHub fixture to all JIT IDs in this batch.
			s.c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
				id, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/repos/owner/repo/actions/runners/"))
				if r.Method == "GET" && err == nil && id > 0 && id <= len(s.labels) {
					return queueReply(200, map[string]any{"id": id, "status": "online", "busy": false,
						"labels": []map[string]string{{"name": s.labels[id-1]}}}), nil
				}
				return s.handle(r)
			})

			const memory = 32 * 1024
			cfg := worker.Resources{MaxRunners: 4}
			cpu, available := [2]int{6, 6}, [2]int{memory, memory}
			if tc.limitedA {
				cpu[0], available[0] = 1, protocol.DefaultMemoryMiB+protocol.VMOverheadMiB
			}
			fleet := []deviceapi.DeviceSnapshot{{ID: "A", Arch: "arm64"}, {ID: "B", Arch: "x64"}}
			var used [2]worker.Status
			var placed [2][]int
			refresh := func(i int) {
				d := &fleet[i]
				d.MaxRunners, d.LastSeen = cfg.Limit(), s.c.clock()
				d.CPUs, d.MemoryMiB = worker.Remaining(cpu[i], memory, available[i], cfg, used[i])
				d.State, d.CapacityKnown = "available", true
				if d.CPUs == 0 || d.MemoryMiB < 512 {
					d.State, d.CapacityKnown = "busy", false
				}
			}
			refresh(0)
			refresh(1)
			ctx := context.Background()
			for progress := true; progress; {
				progress = false
				for i, d := range fleet {
					if !d.CapacityKnown {
						continue
					}
					o := protocol.Offer{Arch: d.Arch, CPUs: d.CPUs, MemoryMiB: d.MemoryMiB, MaxRunners: d.MaxRunners}
					l, err := s.c.ClaimWithFleet(ctx, d.ID, o, func() Fleet { return Fleet{Peers: fleet} })
					if err != nil {
						t.Fatal(err)
					}
					if l == nil {
						continue
					}
					if l.CPUs < 1 || l.CPUs > o.CPUs || l.MemoryMiB < 3072 || l.MemoryMiB > o.MemoryMiB ||
						(l.CPUs <= 2 && l.MemoryMiB != 3072) || (l.CPUs == 6 && l.MemoryMiB != 12288) {
						t.Fatalf("%s offered %d CPU / %d MiB, got %d CPU / %d MiB", d.ID, o.CPUs, o.MemoryMiB, l.CPUs, l.MemoryMiB)
					}
					placed[i] = append(placed[i], l.CPUs)
					used[i].ActiveVMs++
					used[i].AllocatedCPUs += l.CPUs
					used[i].AllocatedMemoryMiB += l.MemoryMiB
					refresh(i)
					progress = true
				}
			}

			// Coordinator probes up to four JIT registrations every five seconds.
			// Poll once more to catch duplicate readiness messages.
			offset := 0
			var signals [3]int
			for i := range signals {
				s.now = s.now.Add(5 * time.Second)
				offset = s.c.pollSmart(ctx, offset)
				signals[i] = len(s.signals)
			}
			if signals[1] != signals[2] {
				t.Fatal("additional signals at or after the route collection deadline")
			}
			if len(s.signals) == 0 || s.signals[0] != "preparing" {
				t.Fatal("missing preparation signal")
			}
			ready := s.signals[1:]
			slices.Sort(ready)
			slices.Sort(s.labels)
			if !slices.Equal(ready, s.labels) || len(ready) != s.c.Active() || len(ready) > tc.jobs {
				t.Fatalf("ready=%d registrations=%d active=%d jobs=%d", len(ready), len(s.labels), s.c.Active(), tc.jobs)
			}
			t.Logf("A=%v B=%v vCPU=%d/%d guestMiB=%d readyAt5s=%d ready=%d/%d uncovered=%d", placed[0], placed[1],
				used[0].AllocatedCPUs+used[1].AllocatedCPUs, cpu[0]+cpu[1],
				used[0].AllocatedMemoryMiB+used[1].AllocatedMemoryMiB, signals[0]-1, len(ready), tc.jobs, tc.jobs-len(ready))
			for i, want := range [][]int{tc.wantA, tc.wantB} {
				slices.Sort(placed[i])
				if !slices.Equal(placed[i], want) {
					t.Errorf("%s: got %v, want %v", fleet[i].ID, placed[i], want)
				}
			}
		})
	}
}
