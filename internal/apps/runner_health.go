package apps

import (
	"errors"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/worker"
)

// Use the existing one-shot resume loop so manual recovery, shutdown, settings
// writes and automatic cleanup all share the same action barrier. The final
// retry is beyond Multipass's 15-minute interrupted launch window.
var cleanupDelays = [...]time.Duration{30 * time.Second, 2 * time.Minute, 13 * time.Minute}

// Check the filesystem on failure only, outside mu. A timer never grants
// permission to share or to delete an instance without a fresh ownership check.
func (a *runnerApp) repairable(err error) bool {
	return err != nil && a.host.retryCleanup != nil && a.ctx.Err() == nil &&
		!errors.Is(err, worker.ErrMultipassAccessDenied) && worker.CanRetryCleanup(a.dir)
}

// Callers below hold mu. An update that is already waiting for cleanup may
// proceed after it succeeds, but a committed restart cannot start another task.
func (a *runnerApp) cleanupIdleLocked() bool {
	return !a.closed && !a.updateReady && a.phase == "" && !a.claiming && len(a.activeLeases) == 0 &&
		a.status.ActiveVMs == 0 && a.status.RunningCount == 0 && a.status.WarmVMs == 0
}

func (a *runnerApp) scheduleCleanupLocked() {
	if a.cleanupIdleLocked() && a.cleanupAttempts < len(cleanupDelays) {
		a.cleanupRetryAt = time.Now().Add(cleanupDelays[a.cleanupAttempts])
	}
}

func (a *runnerApp) cleanupPendingLocked() bool {
	return a.recoveryFailed && !a.cleanupRetryAt.IsZero() && a.cleanupAttempts < len(cleanupDelays) &&
		a.host.retryCleanup != nil && a.cleanupIdleLocked()
}

func (a *runnerApp) cleanupDueLocked(now time.Time) bool {
	return a.cleanupPendingLocked() && !now.Before(a.cleanupRetryAt)
}

func (a *runnerApp) nextWakeLocked() (time.Time, bool) {
	if a.cleanupPendingLocked() {
		return a.cleanupRetryAt, true
	}
	return a.nextResumeLocked()
}

// Health is also copied to IT. Include counts and fixed codes only. A paused
// or draining team is deliberately excluded from connection warnings.
type runnerHealth struct {
	Unreachable int        `json:"unreachable"`
	Denied      int        `json:"denied"`
	DiskBlocked bool       `json:"disk_blocked"`
	Cleanup     string     `json:"cleanup,omitempty"`
	RetryAt     *time.Time `json:"retry_at,omitempty"`
	RetryNumber int        `json:"retry_number,omitempty"`
	RetryLimit  int        `json:"retry_limit,omitempty"`
}

func (s runnerSnapshot) health(at time.Time, attempts int) runnerHealth {
	h := runnerHealth{DiskBlocked: s.Activity == protocol.WaitingForDisk}
	for _, c := range s.Connections {
		if c.Paused || c.Draining {
			continue
		}
		switch c.CoordinatorState {
		case "access_denied":
			h.Denied++
		case "unreachable", "unexpected_response":
			h.Unreachable++
		}
	}
	if v := s.VMCapacity; v != nil && (v.OfferState == protocol.WaitingForDisk ||
		v.DiskKnown && v.Additional == 0 && v.Limit == "disk") {
		h.DiskBlocked = true
	}
	switch {
	case s.phase == "recover" && attempts > 0:
		h.Cleanup, h.RetryNumber, h.RetryLimit = "retrying", attempts, len(cleanupDelays)
	case s.phase == "" && s.State == "error":
		h.Cleanup = "manual"
		if !at.IsZero() {
			next := at.UTC()
			h.Cleanup, h.RetryAt, h.RetryNumber, h.RetryLimit = "scheduled", &next, attempts+1, len(cleanupDelays)
		}
	}
	return h
}
