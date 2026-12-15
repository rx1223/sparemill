package coordinator

import (
	"context"
	"testing"

	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/store"
)

func TestOriginalDeviceCannotTakePendingRerunAfterRestart(t *testing.T) {
	f, c := newFixture(t)
	c.history.entries[42] = historyEntry{
		Job:      githubWorkflowJob{ID: 42, RunID: 9, Attempt: 1},
		Evidence: deviceapi.LeaseEvidence{DeviceID: "original", Arch: "arm64"},
		Retry:    retryRecord{Status: "submitted", IssuedAt: f.now},
	}
	if err := store.Save(c.history.path, c.history.entries); err != nil {
		t.Fatal(err)
	}
	// The old request remains outstanding even if an admin restarts with
	// retries disabled and the original device reconnects first.
	c = f.open()
	ctx := context.Background()
	lease, err := c.Claim(ctx, "original", 4, 4096, "arm64")
	if err != nil || lease != nil || f.registrations != 0 {
		t.Fatalf("original device received a registration: %v, %v", lease != nil, err)
	}
	lease, err = c.Claim(ctx, "replacement", 4, 4096, "arm64")
	if err != nil || lease == nil || f.registrations != 1 || c.state.Reservations[lease.ID].Device != "replacement" {
		t.Fatalf("spare device failed to receive the outstanding job: %v, %v", lease != nil, err)
	}
}
