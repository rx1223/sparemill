package coordinator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

type QueueJob struct {
	ID, RunID, WorkflowID int64
	Name, Workflow, URL   string
	Arch, PolicyReason    string
	CPUs, MemoryMiB       int
	Docker                bool
	Branch, Event         string
	Labels                []string
	CreatedAt             time.Time
	pool                  string
}

// Occupied counts all current reservations on this device for the repository.
// Busy means GitHub has assigned a job to at least one of those registrations.
type LeaseState struct {
	Arch     string
	Busy     bool
	Retiring bool
	Occupied int
}

type QueueSnapshot struct {
	DefaultBranch string
	DefaultArch   string
	ObservedAt    time.Time
	Jobs          []QueueJob
	Devices       map[string]LeaseState
	Truncated     bool
	PolicyWarning string
}

const policyPageBudget = 12
const maxQueueJobs = 200
const maxScanBatchPages = 80

type policyView struct {
	observed    time.Time
	defaultArch string
	jobs        []QueueJob
	truncated   bool
	warning     string
}

// Only jobs explicitly targeting SpareMill belong on its dashboard. A
// misspelled pool or extra label is visible without supplying scheduler demand.
func queueLabels(labels []string) (pool poolSpec, reason string, local bool) {
	for _, label := range labels {
		lower := strings.ToLower(label)
		if lower != "sparemill" && !strings.HasPrefix(lower, "sparemill-") && !strings.HasPrefix(lower, "local-ci-") {
			continue
		}
		if len(labels) != 1 {
			return poolSpec{}, "工作流请求了多个标签。普通任务只需 sparemill，指定架构或规格时单独填写对应标签。", true
		}
		// The routing step has already assigned this label to exactly one
		// registration. It isn't a misspelled pool, or fresh demand.
		if smartJITLabel.MatchString(lower) {
			return poolSpec{}, "", false
		}
		if spec, ok := parsePoolLabel(lower); ok {
			return spec, "", true
		}
		return poolSpec{}, "没有对应的余力设备池。使用 sparemill 或有效的架构、CPU 与内存标签。", true
	}
	return poolSpec{}, "", false
}

type queueBatch struct {
	branch, arch string
	started      time.Time
	cancel       context.CancelFunc
	done         chan struct{}
	cursor       *queueCursor
	demand       demand
	err          error
}

// Caller holds claimMu. The worker only fills its own batch; it never
// publishes data or persists job history after a configuration change.
func (c *Coordinator) resetScan() {
	if c.pendingScan != nil {
		c.pendingScan.cancel()
		c.pendingScan = nil
	}
	c.scanCursor = nil
	c.permits = nil
	c.nextScan = time.Time{}
}

func (c *Coordinator) startScan(branch string) *queueBatch {
	// The HTTP client limits each read to 15s. Yield between pages within 8s
	// when possible so a slow repository can publish verified demand early.
	// The hard deadline also bounds a read orphaned by its first caller.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	b := &queueBatch{
		branch: branch, arch: c.settings.DefaultArch, started: c.clock(),
		cancel: cancel, done: make(chan struct{}), cursor: c.scanCursor,
	}
	b.demand = demand{queued: make(map[string]*poolDemand), busy: make(map[int64]bool), truncated: b.cursor != nil}
	if b.cursor == nil {
		b.cursor = newQueueCursor()
	}
	b.demand.blocked = b.cursor.blocked
	c.scanCursor = nil
	c.pendingScan = b
	go func() {
		defer close(b.done)
		defer cancel()
		yieldAt := time.Now().Add(8 * time.Second)
		for pages := 0; pages < maxScanBatchPages && time.Now().Before(yieldAt); pages++ {
			b.err = b.cursor.step(ctx, c, b.branch, b.arch, &b.demand)
			if b.err != nil || b.cursor.complete() {
				break
			}
		}
		if b.err == nil && !b.demand.observed {
			b.err = b.demand.warning
		}
	}()
	return b
}

// A poll waits only for its own deadline. The next poll can collect the
// same batch, and a large sweep resumes at its next unvisited REST page.
// Only fresh pages grant permits. Registrations and publishing are serialized.
func (c *Coordinator) refreshQueue(ctx context.Context) error {
	branch, err := c.privateBranch(ctx, false)
	if err != nil {
		if ctx.Err() == nil {
			c.resetScan()
		}
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	b := c.pendingScan
	if (b != nil && b.branch != branch) || (b == nil && c.queue.DefaultBranch != branch) {
		c.resetScan()
		b = nil
	}
	if c.clock().Before(c.nextScan) {
		return c.scanErr
	}
	if b == nil {
		b = c.startScan(branch)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-b.done:
	}
	c.pendingScan = nil
	now := c.clock()
	c.permits, c.excluded = nil, nil
	c.queue = QueueSnapshot{DefaultBranch: branch, DefaultArch: b.arch, ObservedAt: now}
	c.scanErr = b.err
	c.nextScan = now.Add(scanInterval)
	if !b.cursor.complete() {
		c.scanCursor = b.cursor
	}
	if b.err != nil {
		return b.err
	}
	d := b.demand
	if !now.Before(b.started.Add(scanInterval)) {
		// A caller may have abandoned a completed batch long ago. Read fresh
		// data before using it to issue credentials or display an empty queue.
		c.resetScan()
		return c.refreshQueue(ctx)
	}
	c.nextScan = b.started.Add(scanInterval)
	if c.settings.SmartFallback {
		c.nextScan = b.started.Add(smartScanInterval)
		c.warmScan.record(b.cursor, now)
	}
	if c.scanCursor != nil {
		d.truncated = true
		if len(d.queued) == 0 {
			c.nextScan = now // The next poll can immediately advance an empty slice.
		} else if resumeAt := now.Add(12 * time.Second); resumeAt.Before(c.nextScan) {
			c.nextScan = resumeAt
		}
	}
	// Persist job IDs before a newly created ephemeral runner can take a short job.
	c.history.observe(d.history, nil, now)
	c.excluded = d.excluded
	for pool := range d.blocked {
		delete(d.queued, pool)
	}
	for i, job := range d.jobs {
		if job.PolicyReason == "" && d.blocked[job.pool] {
			d.jobs[i].PolicyReason = "同一标签有未通过策略检查的排队任务。请先取消该任务或调整工作流标签。"
		}
	}
	c.queue.Jobs = d.jobs
	c.queue.Truncated = d.truncated
	if d.warning != nil {
		c.queue.PolicyWarning = d.warning.Error()
	}
	priorBusy := c.busy
	c.busy = make(map[int64]bool)
	c.permits = d.queued
	c.mu.Lock()
	defer c.mu.Unlock()
	// Route grants remain consumed through the deadline, even after cleanup.
	for key, g := range c.state.SmartGrants {
		if p := c.permits[key]; p != nil && p.smart != nil {
			p.count -= g.Count
		}
	}
	for _, r := range c.state.Reservations {
		if r.Finished {
			continue
		}
		// A one-job JIT already seen executing cannot take a queued job on
		// another page, even if the current batch does not mention it.
		if priorBusy[r.RunnerID] || d.busy[r.RunnerID] {
			c.busy[r.RunnerID] = true
			continue
		}
		if pool := c.permits[cmp.Or(r.Pool, r.Arch)]; pool != nil && pool.smart == nil {
			pool.count--
		}
	}
	return nil
}

// Queue includes diagnostic-only rows for unsupported runs. Only the
// eligible-run scan feeds permits; supplemental HTTP requests run outside
// the scheduler and lease locks and can never create capacity.
func (c *Coordinator) Queue(ctx context.Context) (QueueSnapshot, error) {
	c.claimMu.Lock()
	if err := c.refreshQueue(ctx); err != nil {
		c.claimMu.Unlock()
		return QueueSnapshot{}, err
	}
	snapshot := c.queue
	candidates := c.excluded
	snapshot.Jobs = slices.Clone(snapshot.Jobs)
	snapshot.Devices = make(map[string]LeaseState)
	c.mu.Lock()
	if c.smartSignalFailed {
		snapshot.PolicyWarning = strings.TrimSpace(snapshot.PolicyWarning + " " + smartSignalWarning)
	}
	now := c.clock()
	for _, r := range c.state.Reservations {
		// ClaimOffer also counts finished registrations pending GitHub
		// unregistration. A fresh heartbeat alone cannot release that slot.
		if now.Before(r.Expires) {
			d := snapshot.Devices[r.Device]
			if d.Occupied == 0 {
				d.Arch = r.Arch
			} else if d.Arch != r.Arch {
				d.Arch = ""
			}
			d.Occupied++
			d.Busy = d.Busy || (!r.Finished && c.busy[r.RunnerID])
			d.Retiring = d.Retiring || r.Finished
			snapshot.Devices[r.Device] = d
		}
	}
	c.mu.Unlock()
	c.claimMu.Unlock()

	if len(candidates) > 0 {
		p := c.inspectPolicyJobs(ctx, candidates, snapshot)
		snapshot.Jobs = append(snapshot.Jobs, p.jobs...)
		snapshot.Truncated = snapshot.Truncated || p.truncated
		snapshot.PolicyWarning = strings.TrimSpace(snapshot.PolicyWarning + " " + p.warning)
	}
	sort.SliceStable(snapshot.Jobs, func(i, j int) bool {
		if snapshot.Jobs[i].CreatedAt.Equal(snapshot.Jobs[j].CreatedAt) {
			return snapshot.Jobs[i].ID < snapshot.Jobs[j].ID
		}
		return snapshot.Jobs[i].CreatedAt.Before(snapshot.Jobs[j].CreatedAt)
	})
	for i := range snapshot.Jobs {
		snapshot.Jobs[i].Labels = slices.Clone(snapshot.Jobs[i].Labels)
		snapshot.Jobs[i].Docker = c.settings.Docker
	}
	// The extra REST reads may span a visibility check performed by Maintain.
	if _, err := c.privateBranch(ctx, false); err != nil {
		return QueueSnapshot{}, err
	}
	return snapshot, nil
}

func (c *Coordinator) inspectPolicyJobs(ctx context.Context, runs []workflowRun, snapshot QueueSnapshot) policyView {
	c.policyMu.Lock()
	defer c.policyMu.Unlock()
	if c.policy.observed.Equal(snapshot.ObservedAt) && c.policy.defaultArch == snapshot.DefaultArch {
		return c.policy
	}
	v := policyView{observed: snapshot.ObservedAt, defaultArch: snapshot.DefaultArch}
	seen := map[int64]bool{}
	budget := policyPageBudget
	remaining := maxQueueJobs - len(snapshot.Jobs)
scan:
	for _, run := range runs {
		reason := c.policyReason(run, snapshot.DefaultBranch)
		for page := 1; ; page++ {
			if budget <= 0 || len(v.jobs) >= remaining {
				v.truncated = true
				break scan
			}
			budget--
			jobs, err := c.jobPage(ctx, run.ID, page)
			if errors.Is(err, apiStatus(404)) {
				break
			} // Run removed since the queue observation.
			if err != nil {
				v.truncated = true
				v.warning = fmt.Sprintf("部分非调度范围工作流的任务暂时无法读取：%v", err)
				break scan
			}
			for _, job := range jobs {
				if job.ID <= 0 || seen[job.ID] {
					continue
				}
				item, ok := c.queueJob(run, job, snapshot.DefaultArch)
				if !ok {
					continue
				}
				if len(v.jobs) >= remaining {
					v.truncated = true
					break scan
				}
				seen[job.ID] = true
				item.PolicyReason = strings.TrimSpace(reason + " " + item.PolicyReason)
				v.jobs = append(v.jobs, item)
			}
			if len(jobs) < 100 {
				break
			}
		}
	}
	if ctx.Err() == nil && !v.observed.Before(c.policy.observed) {
		c.policy = v
	}
	return v
}
