package coordinator

import (
	"context"
	"fmt"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
)

type runListPage struct {
	TotalCount        int           `json:"total_count"`
	Runs              []workflowRun `json:"workflow_runs"`
	etag, ifNoneMatch string
}

type warmScanState struct {
	checked       time.Time
	etag          string
	running       map[int64]bool
	queuedShortID int64
	watchUntil    time.Time
}

func (w *warmScanState) record(s *queueCursor, now time.Time) {
	w.checked, w.etag, w.running = now, s.runningTag, s.runningIDs
	// Do not extend the watch on every sweep of a stuck hosted job.
	if s.queuedShortID != w.queuedShortID {
		w.queuedShortID = s.queuedShortID
		w.watchUntil = now.Add(smartScanInterval)
	}
}

// During the 12s queue cache lifetime, a prepared guest can notice a new
// workflow run before a short route expires. At most two conditional checks
// per cache lifetime across the whole repository, independent of pool size.
// An unchanged run list can still hide a queued-to-running transition.
// Only a previously seen short marker gets a targeted read within the same
// timeout. Neither response supplies a permit or reusable trust decision.
func (c *Coordinator) warmRunChanged(ctx context.Context, offer protocol.Offer) bool {
	now := c.clock()
	w := &c.warmScan
	if !c.settings.SmartFallback || c.settings.Docker || !MatchesArch(c.settings.DefaultArch, offer.Arch) ||
		c.settings.MinimumCPUs() > protocol.DefaultCPUs || c.settings.MemoryMiB != protocol.DefaultMemoryMiB ||
		offer.CPUs < protocol.DefaultCPUs || offer.MemoryMiB < protocol.DefaultMemoryMiB ||
		c.scanCursor != nil || c.pendingScan != nil || c.queue.Truncated || w.running == nil ||
		!now.Before(c.nextScan) || now.Sub(w.checked) < 4*time.Second || c.api.deferOptionalReads() {
		return false
	}
	for _, p := range c.permits {
		if p.count > 0 {
			return false
		}
	}
	w.checked = now
	probe, stop := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer stop()
	page := runListPage{ifNoneMatch: w.etag}
	if c.api.request(probe, "GET", "/actions/runs?status=in_progress&per_page=100&page=1", nil, &page) != nil {
		return false
	}
	for _, r := range page.Runs {
		if r.ID > 0 && !w.running[r.ID] {
			return true
		}
	}
	if w.queuedShortID == 0 || !now.Before(w.watchUntil) || c.api.deferOptionalReads() || probe.Err() != nil {
		return false
	}
	var job githubWorkflowJob
	path := fmt.Sprintf("/actions/jobs/%d", w.queuedShortID)
	return c.api.request(probe, "GET", path, nil, &job) == nil && job.ID == w.queuedShortID &&
		job.Status == "in_progress" && job.Conclusion == ""
}
