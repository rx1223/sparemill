package coordinator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rx1223/sparemill/internal/store"
)

// HostedSample is a completed execution on a standard GitHub-hosted Linux VM.
// Never use it as proof of a local assignment or as a retry candidate.
type HostedSample struct {
	JobID, RunID, Attempt, RunnerID   int64
	Workflow, Name, Arch, Conclusion  string
	CreatedAt, StartedAt, CompletedAt time.Time
	Route                             bool
}

func hostedSample(j githubWorkflowJob) (HostedSample, bool) {
	// A self-hosted runner can advertise ubuntu-latest as well. Require
	// GitHub's actual assignment and exclude multi-label/custom machines.
	if j.ID <= 0 || j.RunID <= 0 || j.RunnerID <= 0 || j.RunnerGroupName != "GitHub Actions" ||
		len(j.Labels) != 1 || leaseNameID(j.RunnerName) != "" ||
		j.Status != "completed" || j.Conclusion == "" || j.Conclusion == "skipped" ||
		j.StartedAt.IsZero() || !j.CompletedAt.After(j.StartedAt) ||
		strings.TrimSpace(j.Workflow) == "" || strings.TrimSpace(j.Name) == "" ||
		len(j.Workflow) > 1024 || len(j.Name) > 1024 {
		return HostedSample{}, false
	}
	var arch string
	switch strings.ToLower(j.Labels[0]) {
	case "ubuntu-latest", "ubuntu-22.04", "ubuntu-24.04", "ubuntu-26.04":
		arch = "x64"
	case "ubuntu-22.04-arm", "ubuntu-24.04-arm", "ubuntu-26.04-arm":
		arch = "arm64"
	default:
		return HostedSample{}, false
	}
	return HostedSample{
		JobID: j.ID, RunID: j.RunID, Attempt: j.Attempt, RunnerID: j.RunnerID,
		Workflow: j.Workflow, Name: j.Name, Arch: arch, Conclusion: j.Conclusion,
		CreatedAt: j.CreatedAt.UTC(), StartedAt: j.StartedAt.UTC(), CompletedAt: j.CompletedAt.UTC(),
		Route: routeName.MatchString(j.Name),
	}, true
}

const (
	maxHostedSamples    = 4096
	hostedPagesPerBatch = 4
	hostedRefresh       = 15 * time.Minute
)

type hostedIndex struct {
	Samples []HostedSample
	// A successful filter=all scan covers every attempt up to this number.
	// A rerun has a higher attempt even if it reuses the original run ID.
	Scanned  map[int64]hostedScan
	LastSync time.Time
	Partial  bool
}

type hostedScan struct {
	Attempt   int64
	Truncated bool
}

type hostedJournal struct {
	mu                                 sync.RWMutex
	index                              hostedIndex
	path                               string
	loadFailed, saveFailed, syncFailed bool

	// Admission only makes non-blocking deliveries of already-fetched jobs.
	// The sole background sampler owns the cursor and all disk/network I/O.
	inbox  chan []HostedSample
	cursor hostedCursor
}

func (h *hostedJournal) open(dir, repo string) {
	h.path = filepath.Join(dir, "hosted-samples-"+strings.ReplaceAll(strings.ToLower(repo), "/", "!")+".json")
	h.inbox = make(chan []HostedSample, 16)
	index := &hostedIndex{}
	if err := store.Load(h.path, &index); err != nil || index == nil || len(index.Samples) > maxHostedSamples || len(index.Scanned) > maxTrackedJobs {
		h.loadFailed = true
		return
	}
	h.index = *index
}

func (c *Coordinator) hostedSamples() ([]HostedSample, time.Time, bool, bool) {
	h := &c.comparisons
	h.mu.RLock()
	defer h.mu.RUnlock()
	return slices.Clone(h.index.Samples), h.index.LastSync, h.index.Partial || h.index.LastSync.IsZero(),
		h.loadFailed || h.saveFailed || h.syncFailed
}

func samplesForRun(runID int64, workflow string, jobs []githubWorkflowJob) []HostedSample {
	var rows []HostedSample
	for _, j := range jobs {
		if j.RunID != runID {
			continue
		}
		j.Workflow = cmp.Or(j.Workflow, workflow)
		if workflow != "" && j.Workflow != workflow {
			continue
		}
		if row, ok := hostedSample(j); ok {
			rows = append(rows, row)
		}
	}
	return rows
}

func (h *hostedJournal) offer(run workflowRun, jobs []githubWorkflowJob) {
	if rows := samplesForRun(run.ID, run.Name, jobs); len(rows) != 0 {
		select {
		case h.inbox <- rows:
		default: // The completed-run scan can recover dropped pages.
		}
	}
}

// Only workflows with a recent verified local execution need comparisons.
// Read the same proof as JobReport without mutating receipts or holding the
// history lock during a GitHub request.
func (c *Coordinator) localWorkflows(now time.Time) map[string]bool {
	workflows := map[string]bool{}
	from := now.AddDate(0, 0, -30)
	h := &c.history
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, e := range h.entries {
		j, ev := e.Job, e.Evidence
		if !e.Conflict && e.ObservedPair && ev.LeaseID != "" && ev.RunnerID > 0 &&
			ev.RunnerID == j.RunnerID && j.RunnerName == "local-ci-"+ev.LeaseID &&
			j.Workflow != "" && j.Status == "completed" && j.CompletedAt.After(from) && !j.CompletedAt.After(now) {
			workflows[j.Workflow] = true
		}
	}
	return workflows
}

func (c *Coordinator) maintainComparisons(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for ctx.Err() == nil {
		c.syncComparisons(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (c *Coordinator) syncComparisons(ctx context.Context) {
	h := &c.comparisons
	now := c.clock().UTC()
	workflows := c.localWorkflows(now)
	h.mu.RLock()
	index, failed, dirty := h.index, h.syncFailed, h.saveFailed
	h.mu.RUnlock()
	var rows []HostedSample
	for n := len(h.inbox); n > 0; n-- {
		rows = append(rows, (<-h.inbox)...)
	}
	if len(workflows) > 0 && !now.Before(h.cursor.retry) && (index.Partial || !now.Before(index.LastSync.Add(hostedRefresh))) {
		batch, cancel := context.WithTimeout(ctx, 25*time.Second)
		// Conserve completed-run coverage across restart and job reruns.
		index.Scanned = maps.Clone(index.Scanned)
		if index.Scanned == nil {
			index.Scanned = make(map[int64]hostedScan)
		}
		err := c.scanComparisons(batch, now, workflows, index.Scanned, &rows)
		cancel()
		if ctx.Err() != nil {
			return
		}
		failed, dirty = err != nil, true
		index.Partial = failed || !h.cursor.done || h.cursor.truncated
		if failed {
			h.cursor.retry = now.Add(hostedRefresh)
		} else if h.cursor.done {
			index.LastSync = now
			h.cursor = hostedCursor{retry: now.Add(hostedRefresh)}
		}
		if len(index.Scanned) > maxTrackedJobs {
			ids := slices.Sorted(maps.Keys(index.Scanned))
			for _, id := range ids[:len(ids)-maxTrackedJobs] {
				delete(index.Scanned, id)
			}
		}
	}
	// Queue reads, moving page boundaries and backfill can overlap.
	// Preserve one row per job ID, preferring its earliest observed attempt.
	from := now.AddDate(0, 0, -30)
	seen := make(map[int64]HostedSample, len(index.Samples))
	for _, row := range index.Samples {
		if row.CompletedAt.After(from) && !row.CompletedAt.After(now) {
			seen[row.JobID] = row
		}
	}
	for _, row := range rows {
		if !workflows[row.Workflow] || !row.CompletedAt.After(from) || row.CompletedAt.After(now) {
			continue
		}
		if old, ok := seen[row.JobID]; !ok || (row.Attempt > 0 && row.Attempt < old.Attempt) {
			seen[row.JobID] = row
		}
	}
	if len(workflows) == 0 && len(index.Scanned) > 0 {
		index.Scanned = nil
		index.LastSync = time.Time{}
		h.cursor = hostedCursor{}
		dirty = true
	}
	kept := slices.SortedFunc(maps.Values(seen), func(a, b HostedSample) int {
		if n := b.CompletedAt.Compare(a.CompletedAt); n != 0 {
			return n
		}
		return cmp.Compare(b.JobID, a.JobID)
	})
	if len(kept) >= maxHostedSamples {
		kept = kept[:maxHostedSamples]
		index.Partial = true
	}
	if !dirty && slices.Equal(index.Samples, kept) {
		return
	}
	index.Samples = kept
	// Never overwrite a journal that could not be loaded. The UI still
	// receives recent samples in memory and a warning until recovery.
	saveFailed := !h.loadFailed && store.Save(h.path, index) != nil
	h.mu.Lock()
	h.index, h.saveFailed, h.syncFailed = index, saveFailed, failed
	h.mu.Unlock()
}

type hostedRun struct {
	ID      int64
	Attempt int64 `json:"run_attempt"`
	Name    string
}

type hostedCursor struct {
	retry                 time.Time
	window                string
	page, jobPage         int
	runs                  []hostedRun
	last, done, truncated bool
}

// An independent private-repository read avoids taking the lease-renewal
// privacy lock. GitHub API requests share authentication and rate backoff
// with this repository's main client, but never take the scheduler lock.
func (c *Coordinator) scanComparisons(ctx context.Context, now time.Time, workflows map[string]bool, scanned map[int64]hostedScan, rows *[]HostedSample) error {
	if c.api.deferOptionalReads() {
		return errRateLimited
	}
	if _, err := c.repository(ctx); err != nil {
		return err
	}
	b := &c.comparisons.cursor
	if b.page == 0 {
		b.window = url.QueryEscape(now.AddDate(0, 0, -30).Format(time.RFC3339) + ".." + now.Format(time.RFC3339))
		b.page, b.jobPage = 1, 1
	}
	for budget := 0; budget < hostedPagesPerBatch; budget++ {
		if c.api.deferOptionalReads() {
			return errRateLimited
		}
		if len(b.runs) == 0 {
			var result struct {
				Runs  []hostedRun `json:"workflow_runs"`
				Total int         `json:"total_count"`
			}
			path := fmt.Sprintf("/actions/runs?status=completed&created=%s&per_page=100&page=%d", b.window, b.page)
			if err := c.api.request(ctx, "GET", path, nil, &result); err != nil {
				return err
			}
			for _, run := range result.Runs {
				if run.ID <= 0 || !workflows[run.Name] {
					continue
				}
				if prior, ok := scanned[run.ID]; ok && prior.Attempt >= run.Attempt {
					b.truncated = b.truncated || prior.Truncated
					continue
				}
				b.runs = append(b.runs, run)
			}
			b.last = len(result.Runs) < 100 || b.page >= 10
			b.truncated = b.truncated || result.Total > 1000 || (b.page >= 10 && len(result.Runs) == 100 && result.Total == 0)
			b.page++
		} else {
			run := b.runs[0]
			var result struct{ Jobs []githubWorkflowJob }
			path := fmt.Sprintf("/actions/runs/%d/jobs?filter=all&per_page=100&page=%d", run.ID, b.jobPage)
			err := c.api.request(ctx, "GET", path, nil, &result)
			if err != nil && !errors.Is(err, apiStatus(404)) {
				return err
			}
			*rows = append(*rows, samplesForRun(run.ID, run.Name, result.Jobs)...)
			if len(result.Jobs) == 100 && b.jobPage < 10 {
				b.jobPage++
				continue
			}
			// Do not keep fetching the first 1000 jobs of a large run.
			// Preserve the gap flag until it leaves the window or is rerun.
			truncated := len(result.Jobs) == 100
			b.truncated = b.truncated || truncated || err != nil
			if err == nil {
				scanned[run.ID] = hostedScan{Attempt: run.Attempt, Truncated: truncated}
			}
			b.runs, b.jobPage = b.runs[1:], 1
		}
		if b.last && len(b.runs) == 0 {
			b.done = true
			break
		}
	}
	return nil
}
