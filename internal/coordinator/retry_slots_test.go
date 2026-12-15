package coordinator

import (
	"strconv"
	"testing"
	"time"
)

func TestOutageRetrySpareSlotsAndDocker(t *testing.T) {
	for _, tt := range []struct {
		name                          string
		limit, occupied               int
		sourceRegistered, needsDocker bool
		hasDocker, submit             bool
	}{
		{name: "spare second slot", limit: 2, occupied: 1, submit: true},
		{name: "all slots occupied", limit: 2, occupied: 2},
		{name: "legacy runner already occupied", occupied: 1},
		{name: "legacy runner idle", submit: true},
		{name: "original registration still present", limit: 2, sourceRegistered: true},
		{name: "legacy runner without Docker", needsDocker: true},
		{name: "Docker on second slot", limit: 2, occupied: 1, needsDocker: true, hasDocker: true, submit: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newOutage(t, true)
			f.c.settings.Docker = tt.needsDocker
			f.reap(false)
			f.finish("failure", "cancelled")
			f.distinctHost()
			f.slots[0].MaxRunners = tt.limit
			f.slots[0].Docker = tt.hasDocker
			until := f.clock.Add(time.Minute)
			for i := range tt.occupied {
				f.c.state.Reservations["other-"+strconv.Itoa(i)] = reservation{Device: "second", Arch: "arm64", Expires: until}
			}
			if tt.sourceRegistered {
				f.c.state.Reservations["new-source"] = reservation{Device: "first", Arch: "arm64", Expires: until}
			}
			f.tick()
			f.tick()
			if tt.submit {
				if f.posts != 1 || !f.c.retryBlocksDevice("first", "arm64") || f.c.retryBlocksDevice("second", "arm64") {
					t.Fatalf("expected one retry fenced to a different device, posts=%d retry=%+v", f.posts, f.entry().Retry)
				}
			} else if f.posts != 0 || f.entry().Retry.Status != "waiting" {
				t.Fatalf("expected no retry until eligible, posts=%d retry=%+v", f.posts, f.entry().Retry)
			}
		})
	}
}
