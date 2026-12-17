package coordinator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/store"
)

const maxTrackedJobs = 1024 // separate quotas for confirmed jobs and unconfirmed candidates

// The source of truth for job identity and runtime is GitHub. The independent
// device journal supplies the host name and VM events for that registration.
type historyEntry struct {
	Job          githubWorkflowJob
	Evidence     deviceapi.LeaseEvidence
	FirstSeen    time.Time
	Conflict     bool
	ObservedPair bool
	Retry        retryRecord
}

type jobHistory struct {
	autoRetry bool
	mu        sync.Mutex
	path      string
	entries   map[int64]historyEntry
	checked   map[int64]time.Time
	loadErr   error // disable disk writes if the previous journal could not be read
	saveErr   error
	syncErr   error
	lastSync  time.Time
	// The single background reconciler owns backfill and its cursor.
	backfill runBackfill
}

func historyFile(dir, repo string) string {
	return filepath.Join(dir, "job-history-"+strings.ReplaceAll(strings.ToLower(repo), "/", "!")+".json")
}

func (h *jobHistory) open(dir, repo string) {
	h.path = historyFile(dir, repo)
	h.entries = make(map[int64]historyEntry)
	h.checked = make(map[int64]time.Time)
	entries := make(map[int64]historyEntry)
	h.loadErr = store.Load(h.path, &entries)
	if h.loadErr == nil && entries == nil {
		h.loadErr = errors.New("历史任务文件无效")
	}
	if h.loadErr == nil {
		h.entries = entries
	}

}

func watchJob(j githubWorkflowJob) bool {
	_, _, local := queueLabels(j.Labels)
	return local || runnerLeaseName.MatchString(j.RunnerName)
}

func leaseNameID(name string) string {
	if runnerLeaseName.MatchString(name) {
		return strings.TrimPrefix(name, "local-ci-")
	}
	return ""
}

// mergeJob keeps previously observed runner identity across sparse completion
// responses. A different positive assignment poisons the attribution.
func mergeJob(e historyEntry, j githubWorkflowJob, now time.Time) historyEntry {
	prev := e.Job
	// GitHub can include a provisional start on a queued job.
	if j.Status != "in_progress" && j.Status != "completed" {
		j.StartedAt = time.Time{}
	}
	if j.Status != "completed" {
		j.CompletedAt, j.Conclusion = time.Time{}, ""
	}
	if prev.ID == 0 {
		e.FirstSeen = now.UTC()
	} else {
		if j.RunID != prev.RunID || (prev.Attempt > 0 && j.Attempt > 0 && prev.Attempt != j.Attempt) ||
			(prev.RunnerID > 0 && j.RunnerID > 0 && j.RunnerID != prev.RunnerID) ||
			(prev.RunnerName != "" && j.RunnerName != "" && j.RunnerName != prev.RunnerName) {
			e.Conflict = true
			return e
		}
		// A concurrent queue scan can have an older in-flight snapshot.
		if prev.Status == "completed" && j.Status != "completed" || prev.Status == "in_progress" && j.Status == "queued" {
			return e
		}
	}
	// Retain partial identities to detect later conflicts. Only a complete
	// pair observed together may authorize attributing a job to its device.
	e.ObservedPair = e.ObservedPair || (j.RunnerID > 0 && j.RunnerName != "")
	j.RunnerID = cmp.Or(j.RunnerID, prev.RunnerID)
	j.RunnerName = cmp.Or(j.RunnerName, prev.RunnerName)
	if j.Workflow == "" {
		j.Workflow = prev.Workflow
	}
	if j.Name == "" {
		j.Name = prev.Name
	}
	if j.Attempt <= 0 {
		j.Attempt = prev.Attempt
	}
	if j.CreatedAt.IsZero() {
		j.CreatedAt = prev.CreatedAt
	}
	if j.StartedAt.IsZero() {
		j.StartedAt = prev.StartedAt
	}
	if j.CompletedAt.IsZero() {
		j.CompletedAt = prev.CompletedAt
	}
	if j.Conclusion == "" {
		j.Conclusion = prev.Conclusion
	}
	j.Labels = nil         // eligibility is checked on input; no workflow payload or logs are persisted
	j.RunnerGroupName = "" // the comparison sampler consumes this before local history
	e.Job = j
	return e
}

func (h *jobHistory) observe(jobs []githubWorkflowJob, receipts []deviceapi.LeaseEvidence, now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.path == "" {
		return
	}
	changed := false
	for _, j := range jobs {
		if j.ID <= 0 || j.RunID <= 0 {
			continue
		}
		old, known := h.entries[j.ID]
		if !known && !watchJob(j) {
			continue
		}
		e := mergeJob(old, j, now)
		if h.autoRetry && e.Retry.ArmedAt.IsZero() && !e.Conflict && e.Job.Status == "in_progress" && j.Status == "in_progress" && j.Attempt == 1 && j.RunnerID > 0 && runnerLeaseName.MatchString(j.RunnerName) {
			e.Retry.ArmedAt = now.UTC()
		}
		if !known || !reflect.DeepEqual(e, old) {
			h.entries[j.ID] = e
			changed = true
		}
	}
	if len(receipts) > 0 {
		byLease := make(map[string]deviceapi.LeaseEvidence, len(receipts))
		for _, ev := range receipts {
			byLease[ev.LeaseID] = ev
		}
		for id, e := range h.entries {
			ev, ok := byLease[leaseNameID(e.Job.RunnerName)]
			if !e.Conflict && e.ObservedPair && ok && ev.RunnerID > 0 && ev.RunnerID == e.Job.RunnerID {
				// A UI read and the sampler can take overlapping registry
				// snapshots. Never roll back a receipt already persisted.
				ev.AcceptedAt = cmp.Or(e.Evidence.AcceptedAt, ev.AcceptedAt)
				ev.VMCreatedAt = cmp.Or(e.Evidence.VMCreatedAt, ev.VMCreatedAt)
				ev.RunnerStartingAt = cmp.Or(e.Evidence.RunnerStartingAt, ev.RunnerStartingAt)
				ev.RunnerInterruptedAt = cmp.Or(e.Evidence.RunnerInterruptedAt, ev.RunnerInterruptedAt)
				ev.VMDeletedAt = cmp.Or(e.Evidence.VMDeletedAt, ev.VMDeletedAt)
				if ev == e.Evidence {
					continue
				}
				e.Evidence = ev
				h.entries[id] = e
				changed = true
			}
		}
	}
	if changed {
		h.trim()
	}
	// Retry a failed atomic save even if the next observation is a duplicate.
	if h.loadErr == nil && (changed || h.saveErr != nil) {
		h.saveErr = store.Save(h.path, h.entries)
	}
}

func (h *jobHistory) trim() {
	if len(h.entries) <= maxTrackedJobs {
		return
	}
	ids := slices.Sorted(maps.Keys(h.entries))
	slices.Reverse(ids)
	sort.SliceStable(ids, func(i, j int) bool { return h.entries[ids[i]].FirstSeen.After(h.entries[ids[j]].FirstSeen) })
	counts := map[bool]int{}
	for _, id := range ids {
		verified := !h.entries[id].Conflict && h.entries[id].Evidence.LeaseID != ""
		counts[verified]++
		r := h.entries[id].Retry
		activeLoss := !r.finished() && (!r.LostAt.IsZero() || (!r.ArmedAt.IsZero() && !h.entries[id].Evidence.RunnerInterruptedAt.IsZero()))
		if counts[verified] > maxTrackedJobs && !r.holds() && !activeLoss {
			delete(h.entries, id)
			delete(h.checked, id)
		}
	}
}

func (h *jobHistory) candidates(now time.Time) []githubWorkflowJob {
	h.mu.Lock()
	defer h.mu.Unlock()
	var jobs []githubWorkflowJob
	for id, e := range h.entries {
		interval := scanInterval
		if e.Conflict {
			continue
		}
		if e.Job.Status == "completed" {
			// A final response may arrive before runner details or timing.
			// Retry sparse terminal records gently for a bounded period.
			fullyObserved := e.Evidence.LeaseID != "" && e.Job.Conclusion != "" &&
				!e.Job.StartedAt.IsZero() && !e.Job.CreatedAt.IsZero() && !e.Job.CompletedAt.IsZero()
			foreignRunner := e.Job.RunnerName != "" && leaseNameID(e.Job.RunnerName) == ""
			if foreignRunner || fullyObserved || !now.Before(e.FirstSeen.Add(24*time.Hour)) {
				continue
			}
			interval = 10 * time.Minute
		}
		if e.Job.Status != "completed" && !now.Before(e.FirstSeen.Add(30*24*time.Hour)) {
			continue
		}
		if !now.Before(h.checked[id].Add(interval)) {
			jobs = append(jobs, e.Job)
		}
	}
	sort.Slice(jobs, func(i, j int) bool {
		a, b := h.checked[jobs[i].ID], h.checked[jobs[j].ID]
		if a.Equal(b) {
			return jobs[i].ID < jobs[j].ID
		}
		return a.Before(b)
	})
	return jobs[:min(len(jobs), 12)]
}

func (h *jobHistory) markChecked(id int64, now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.checked[id] = now
}

// MaintainJobs is independent of job scheduling and admin page requests. Queue
// candidates are durable, so fast jobs can be queried after their runner exits.
// Historical receipts remain visible after pool changes. Retry capacity
// must come from the current repository's eligible devices only.
func (c *Coordinator) MaintainJobs(ctx context.Context, reg *deviceapi.Registry, eligible deviceSnapshots) {
	// Slow historical reads must never hold up runner-loss retries. Join this
	// repository's sampler before switching, pausing or deleting its settings.
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.maintainComparisons(ctx)
	}()
	defer func() { <-done }()
	if !c.settings.AutoRetryRunnerLoss {
		c.history.disableUnsubmitted()
	}
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		receipts := c.receipts(reg.LeaseHistory())
		loop, cancel := context.WithTimeout(ctx, 25*time.Second)
		err := c.reconcileJobs(loop, receipts)
		cancel()
		retryCtx, stopRetry := context.WithTimeout(ctx, 25*time.Second)
		retryErr := c.reconcileRetries(retryCtx, eligible)
		stopRetry()
		err = errors.Join(err, retryErr)
		c.history.mu.Lock()
		c.history.syncErr = err
		if err == nil && len(receipts) > 0 {
			c.history.lastSync = c.clock().UTC()
		}
		c.history.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (c *Coordinator) reconcileJobs(ctx context.Context, receipts []deviceapi.LeaseEvidence) error {
	now := c.clock()
	h := &c.history
	h.observe(nil, receipts, now)
	if len(receipts) == 0 {
		return nil
	}
	candidates := h.candidates(now)
	if len(candidates) > 0 {
		if _, err := c.privateBranch(ctx, false); err != nil {
			return err
		}
	}
	for _, candidate := range candidates {
		var job githubWorkflowJob
		path := fmt.Sprintf("/actions/jobs/%d", candidate.ID)
		err := c.api.request(ctx, "GET", path, nil, &job)
		if errors.Is(err, apiStatus(404)) {
			// Deleted or not yet visible. Give other candidates priority.
			h.markChecked(candidate.ID, now.Add(10*time.Minute))
			continue
		}
		h.markChecked(candidate.ID, now)
		if err != nil {
			return err
		}
		if job.ID != candidate.ID || job.RunID != candidate.RunID {
			return errors.New("GitHub 返回的 job 编号与待核验记录不匹配")
		}
		h.observe([]githubWorkflowJob{job}, receipts, now)
	}
	return c.discoverJobs(ctx, receipts, now)
}

// A runner can be assigned a different job than the one that triggered its VM.
// For a recent unresolved teardown, inspect nearby runs including all attempts.
// Bound requests per cycle and resume from the previous page even on busy repos.
type runBackfill struct {
	retry, newest time.Time
	from, until   time.Time
	page, jobPage int
	runs          []workflowRun
	last          bool
}

func (c *Coordinator) discoverJobs(ctx context.Context, receipts []deviceapi.LeaseEvidence, now time.Time) error {
	h := &c.history
	b := &h.backfill
	h.mu.Lock()
	verified := make(map[string]bool)
	for _, e := range h.entries {
		if !e.Conflict && e.Evidence.LeaseID != "" {
			verified[e.Evidence.LeaseID] = true
		}
	}
	h.mu.Unlock()
	var from, until, newest time.Time
	unresolved := make(map[string]int64)
	for _, e := range receipts {
		lastEvent := cmp.Or(e.VMDeletedAt, e.RunnerStartingAt)
		if verified[e.LeaseID] || e.RunnerID <= 0 || e.ClaimedAt.IsZero() || lastEvent.IsZero() || now.Sub(lastEvent) > 24*time.Hour {
			continue
		}
		unresolved[e.LeaseID] = e.RunnerID
		if lastEvent.After(newest) {
			newest = lastEvent
		}
		if from.IsZero() || e.ClaimedAt.Before(from) {
			from = e.ClaimedAt
		}
		end := cmp.Or(e.VMDeletedAt, now)
		if end.After(until) {
			until = end
		}
	}
	if from.IsZero() {
		*b = runBackfill{}
		return nil
	}
	if now.Before(b.retry) && !newest.After(b.newest) {
		return nil
	}
	if _, err := c.privateBranch(ctx, false); err != nil {
		return err
	}
	if b.page == 0 {
		*b = runBackfill{from: from.Add(-24 * time.Hour), until: until.Add(time.Minute), newest: newest, page: 1, jobPage: 1}
	}
	for budget := 0; budget < 8; budget++ {
		if len(b.runs) == 0 {
			if b.last {
				*b = runBackfill{retry: now.Add(10 * time.Minute), newest: b.newest}
				return nil
			}
			var result struct {
				Runs []workflowRun `json:"workflow_runs"`
			}
			window := b.from.UTC().Format(time.RFC3339) + ".." + b.until.UTC().Format(time.RFC3339)
			path := fmt.Sprintf("/actions/runs?created=%s&per_page=100&page=%d", url.QueryEscape(window), b.page)
			if err := c.api.request(ctx, "GET", path, nil, &result); err != nil {
				return err
			}
			b.last = len(result.Runs) < 100 || b.page >= 10
			b.page++
			b.runs = result.Runs
			continue
		}
		run := b.runs[0]
		var result struct{ Jobs []githubWorkflowJob }
		path := fmt.Sprintf("/actions/runs/%d/jobs?filter=all&per_page=100&page=%d", run.ID, b.jobPage)
		err := c.api.request(ctx, "GET", path, nil, &result)
		if err != nil && !errors.Is(err, apiStatus(404)) {
			return err
		}
		c.comparisons.offer(run, result.Jobs)
		var observed []githubWorkflowJob
		for _, job := range result.Jobs {
			if job.RunID != run.ID || job.RunnerID <= 0 || unresolved[leaseNameID(job.RunnerName)] != job.RunnerID {
				continue
			}
			job.Workflow = cmp.Or(job.Workflow, run.Name)
			observed = append(observed, job)
		}
		h.observe(observed, receipts, now)
		if len(result.Jobs) < 100 {
			b.runs = b.runs[1:]
			b.jobPage = 1
		} else {
			b.jobPage++
		}
	}
	return nil
}
