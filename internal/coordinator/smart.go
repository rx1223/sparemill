package coordinator

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/githubapp"
)

const (
	smartScanInterval  = 12 * time.Second
	smartIdleGrace     = 2 * time.Minute
	smartSignalWarning = "未能确认智能兜底信号已发布。任务可能改用 GitHub 托管。请检查网络和 GitHub App 或令牌的提交状态读写权限。"
	maxSmartGrants     = 16 // bound unexpired speculative leases across this repository
)

var (
	routeName       = regexp.MustCompile(`(^| / )sparemill-route-v([12])-[a-z0-9]{1,16}-([1-9][0-9]?)-([1-9][0-9]{1,2})$`)
	smartJITLabel   = regexp.MustCompile(`^sparemill-jit-[1-9][0-9]*-[1-9][0-9]*-[1-9][0-9]*-[0-9a-f]{16}$`)
	errStatusAccess = errors.New("无法发布智能兜底就绪信号。请检查网络和 GitHub App 的提交状态读写权限。")
)

// Only the route job runs before the decision. No business job is dispatched
// twice. A late JIT is intentionally useless outside its one random label.
type smartRoute struct {
	run      workflowRun
	job      githubWorkflowJob
	slots    int
	Deadline time.Time
}

func (s *smartRoute) key() string {
	return smartKey(s.job)
}

func (s *smartRoute) short() bool {
	return s.Deadline.Sub(s.job.StartedAt) == 15*time.Second
}

func smartKey(job githubWorkflowJob) string {
	return fmt.Sprintf("sparemill/route/%d/%d/%d", job.RunID, job.Attempt, job.ID)
}

func (s *smartRoute) label(random string) string {
	return fmt.Sprintf("sparemill-jit-%d-%d-%d-%s", s.run.ID, s.job.Attempt, s.job.ID, random)
}

type smartLease struct {
	JobID      int64
	Label, SHA string
	Deadline   time.Time
	Announced  bool
	Short      bool `json:",omitempty"` // original 15s grant, never a long route nearing expiry
}

type smartGrant struct {
	Deadline  time.Time
	Count     int
	Preparing bool
	Closed    bool
}

// Store these independently of reservations. Finishing or losing a lease
// must not grant another slot on the next scan, even after a restart.
func (c *Coordinator) canReserveSmart(r *smartRoute) bool {
	grant := c.state.SmartGrants[r.key()]
	if !c.settings.SmartFallback || !c.clock().Before(r.Deadline) || grant.Closed || grant.Count >= r.slots {
		return false
	}
	total := 0
	for _, grant := range c.state.SmartGrants {
		if c.clock().Before(grant.Deadline) {
			total += grant.Count
		}
	}
	return total < maxSmartGrants
}

func (c *Coordinator) matchSmartRoute(r workflowRun, j githubWorkflowJob, arch string) *smartRoute {
	if !c.settings.SmartFallback || arch == "" || !ValidArchPolicy(arch) || r.ID <= 0 || j.ID <= 0 || j.RunID != r.ID || j.Attempt < 1 ||
		j.Status != "in_progress" || j.Conclusion != "" || len(j.Labels) != 1 || j.Labels[0] != "ubuntu-latest" || j.StartedAt.IsZero() ||
		!validHead(r.HeadBranch) || !commitSHA.MatchString(r.HeadSHA) || !r.Actor.validUser() ||
		r.Repository.ID <= 0 || r.Repository.ID != r.HeadRepository.ID || !strings.EqualFold(r.Repository.FullName, c.settings.Repository) {
		return nil
	}
	// Older v1 callers force reruns to hosted. Only a fresh v2 routing
	// job opts a later attempt into local preparation.
	version := "1"
	if j.Attempt > 1 {
		if !r.TriggeringActor.validUser() {
			return nil
		}
		version = "2"
	}
	m := routeName.FindStringSubmatch(j.Name)
	if m == nil || m[2] != version {
		return nil
	}
	slots, _ := strconv.Atoi(m[3])
	seconds, _ := strconv.Atoi(m[4])
	now := c.clock()
	deadline := j.StartedAt.Add(time.Duration(seconds) * time.Second)
	if slots > maxSmartGrants || seconds < 15 || seconds > 300 || now.Before(j.StartedAt) || !now.Before(deadline) {
		return nil
	}
	return &smartRoute{run: r, job: j, slots: slots, Deadline: deadline}
}

// A rerun needs both the original event's trust and a verified writer
// requesting the rerun. Share the lookup when they are the same person.
func (c *Coordinator) trustSmartRoute(ctx context.Context, route *smartRoute, checks *trustChecks) bool {
	if reason, err := c.verifyTrust(ctx, route.run, checks); err != nil || reason != "" {
		return false
	}
	if route.job.Attempt == 1 {
		return true
	}
	reason, err := c.verifyWriter(ctx, route.run.TriggeringActor, checks)
	return err == nil && reason == ""
}

// Called only after policyReason has passed. The hosted routing job is not
// itself a queued self-hosted job, so supply only separate, expiring permits.
func (c *Coordinator) addSmartRoutes(ctx context.Context, r workflowRun, jobs []githubWorkflowJob, arch string, d *demand) {
	for _, j := range jobs {
		route := c.matchSmartRoute(r, j, arch)
		if route == nil || d.queued[route.key()] != nil {
			continue
		}
		if !c.trustSmartRoute(ctx, route, &d.trust) {
			return
		}
		d.queued[route.key()] = &poolDemand{key: route.key(), smart: route, arch: arch, cpus: c.settings.MinimumCPUs(), memoryMiB: c.settings.MemoryMiB, count: route.slots, oldest: j.StartedAt}
	}
}

// The scan can be stale, or the workflow can have been cancelled, retried,
// merged or lost access while a device was waiting for a free slot.
func (c *Coordinator) recheckRoute(ctx context.Context, route *smartRoute, branch string) bool {
	if !c.settings.SmartFallback || !c.clock().Before(route.Deadline) {
		return false
	}
	var live retryRun
	if c.api.request(ctx, "GET", fmt.Sprintf("/actions/runs/%d", route.run.ID), nil, &live) != nil ||
		live.Status != "in_progress" || live.Attempt != route.job.Attempt || live.ID != route.run.ID ||
		live.HeadSHA != route.run.HeadSHA || live.Actor != route.run.Actor || live.Event != route.run.Event || live.HeadBranch != route.run.HeadBranch ||
		(live.Attempt > 1 && live.TriggeringActor != route.run.TriggeringActor) ||
		c.policyReason(live.workflowRun, branch) != "" {
		return false
	}
	var job githubWorkflowJob
	if c.api.request(ctx, "GET", fmt.Sprintf("/actions/jobs/%d", route.job.ID), nil, &job) != nil {
		return false
	}
	check := c.matchSmartRoute(live.workflowRun, job, c.settings.DefaultArch)
	if check == nil || check.key() != route.key() || check.job.Name != route.job.Name || !check.Deadline.Equal(route.Deadline) {
		return false
	}
	return c.trustSmartRoute(ctx, check, &trustChecks{}) && c.CheckSmartFallback(ctx) == nil && ctx.Err() == nil && c.clock().Before(route.Deadline)
}

// Keep the normal CI token and both optional permissions isolated. The App
// administrator may have granted Contents read after the original pairing.
func (c *Coordinator) smartAPIs() (status, branch *githubAPI, err error) {
	g := &c.api
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.appErr != nil || (c.settings.AuthMode == "app" && g.app == nil) {
		return nil, nil, errStatusAccess
	}
	if g.app == nil {
		return g, g, nil
	}
	s, ok := g.app.(*githubapp.Source)
	if !ok {
		return nil, nil, errStatusAccess
	}
	if c.smartSource != s {
		c.smartSource = s
		c.smartAPI = &githubAPI{base: g.base, client: g.client, app: s.StatusSource()}
		c.smartBranch = &githubAPI{base: g.base, client: g.client, app: s.BranchSource()}
	}
	return c.smartAPI, c.smartBranch, nil
}

// CheckSmartFallback validates the optional App authority without writing a
// test status on a user's commit. A PAT has no non-mutating write probe.
func (c *Coordinator) CheckSmartFallback(ctx context.Context) error {
	api, branch, err := c.smartAPIs()
	if err != nil {
		return err
	}
	if api != &c.api {
		if _, err := api.app.Token(ctx); err != nil {
			return errStatusAccess
		}
		if _, err := branch.app.Token(ctx); err != nil {
			return errors.New(missingBranchAccess)
		}
	}
	return nil
}

func (c *Coordinator) maintainSmart(ctx context.Context, reg *deviceapi.Registry) {
	// Once per five ticks check all pending grants, once check recent starts,
	// and otherwise check only new handoffs for short routes. Intermediate
	// ticks are local-only without matching authenticated progress.
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var offset, tick int
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			tick = (tick + 1) % 5
			window, stop := context.WithTimeout(ctx, 10*time.Second)
			if tick == 0 {
				offset = c.pollSmart(window, offset)
			} else if reg != nil {
				c.pollRecentStarts(window, reg.Evidence, tick != 2)
			}
			stop()
		}
	}
}

// Stage evidence only changes when we ask GitHub, never whether we
// advertise readiness. Use the same online, idle, label and live-job checks.
// A short handoff is eligible for additional probes only during seconds 1–3.
func (c *Coordinator) pollRecentStarts(ctx context.Context, evidence func(string) (deviceapi.LeaseEvidence, bool), shortOnly bool) {
	if !c.settings.SmartFallback {
		return
	}
	now := c.clock()
	c.mu.Lock()
	pending := make(map[string]reservation)
	for id, r := range c.state.Reservations {
		if r.smartPending(now) && (!shortOnly || r.Smart.Short) && !c.state.SmartGrants[r.Pool].Closed {
			pending[id] = r
		}
	}
	c.mu.Unlock()
	checked := 0
	for id, r := range pending {
		if ctx.Err() != nil || checked >= 4 {
			return
		}
		e, ok := evidence(id)
		if !ok || e.LeaseID != id || e.DeviceID != r.Device || e.RunnerID != r.RunnerID || !e.VMDeletedAt.IsZero() || !e.RunnerInterruptedAt.IsZero() || e.RunnerStartingAt.IsZero() {
			continue
		}
		prep, age := e.RunnerStartingAt.Sub(e.ClaimedAt), c.clock().Sub(e.RunnerStartingAt)
		if prep < 0 || prep > 10*time.Second || age < time.Second || age >= 8*time.Second || shortOnly && age >= 4*time.Second {
			continue
		}
		checked++
		c.probeSmart(ctx, id)
	}
}

// Poll only pending reservations. Slow GitHub responses must not block the
// ordinary queue lock, renewals, or cleanups. Rotate through at most 4 per tick.
func (c *Coordinator) pollSmart(ctx context.Context, offset int) int {
	if !c.settings.SmartFallback {
		return 0
	}
	c.mu.Lock()
	now := c.clock()
	var ids []string
	for id, r := range c.state.Reservations {
		if r.smartPending(now) && !c.state.SmartGrants[r.Pool].Closed {
			ids = append(ids, id)
		}
	}
	c.mu.Unlock()
	if len(ids) == 0 {
		return 0
	}
	sort.Strings(ids)
	for i := 0; i < min(len(ids), 4) && ctx.Err() == nil; i++ {
		id := ids[offset%len(ids)]
		offset++
		c.probeSmart(ctx, id)
	}
	return offset % len(ids)
}

func (r reservation) smartPending(now time.Time) bool {
	return r.Smart != nil && !r.Smart.Announced && r.RunnerID > 0 && !r.Finished && now.Before(r.Expires) && now.Before(r.Smart.Deadline)
}

func (c *Coordinator) probeSmart(ctx context.Context, id string) {
	c.mu.Lock()
	r := c.state.Reservations[id]
	grant, ok := c.state.SmartGrants[r.Pool]
	c.mu.Unlock()
	if !r.smartPending(c.clock()) || !ok || grant.Closed || ctx.Err() != nil {
		return
	}
	ctx, stop := context.WithTimeout(ctx, r.Smart.Deadline.Sub(c.clock()))
	defer stop()
	if !r.Smart.Short && !grant.Preparing {
		c.signalSmart(ctx, id, true)
	}
	var runner struct {
		ID     int64
		Status string
		Busy   *bool
		Labels []struct{ Name string }
	}
	if c.api.request(ctx, "GET", fmt.Sprintf("/actions/runners/%d", r.RunnerID), nil, &runner) != nil ||
		runner.ID != r.RunnerID || runner.Busy == nil || *runner.Busy || !r.smartPending(c.clock()) {
		return
	}
	// A ready short grant can go straight to the real signal. Only send
	// the advisory after confirming that this runner still needs to start.
	preparing := r.Smart.Short && !grant.Preparing && runner.Status == "offline"
	if runner.Status != "online" && !preparing {
		return
	}
	for _, l := range runner.Labels {
		if l.Name == r.Smart.Label {
			// Another shard may have made the gate release the matrix
			// while this VM was starting. Don't advertise unused capacity.
			var job githubWorkflowJob
			if c.api.request(ctx, "GET", fmt.Sprintf("/actions/jobs/%d", r.Smart.JobID), nil, &job) != nil || smartKey(job) != r.Pool {
				return
			}
			if job.Status == "in_progress" && job.Conclusion == "" {
				c.signalSmart(ctx, id, preparing)
			} else if job.Status == "completed" {
				c.mu.Lock()
				_ = c.updateLedger(func(next *ledger) {
					if g, ok := next.SmartGrants[r.Pool]; ok {
						g.Closed = true
						next.SmartGrants[r.Pool] = g
					}
				})
				c.mu.Unlock()
			}
			return
		}
	}
}

// Journal intent before POST. An ambiguous timeout must not cause an
// additional status, even if the service restarts. Missing signals go hosted.
func (c *Coordinator) signalSmart(ctx context.Context, id string, preparing bool) {
	api, _, err := c.smartAPIs()
	if err != nil {
		return
	}
	if _, err = c.privateBranch(ctx, false); err != nil {
		return
	}
	c.mu.Lock()
	r := c.state.Reservations[id]
	grant, ok := c.state.SmartGrants[r.Pool]
	if !r.smartPending(c.clock()) || !ok || grant.Closed || preparing && grant.Preparing || ctx.Err() != nil {
		c.mu.Unlock()
		return
	}
	desc := r.Smart.Label
	err = c.updateLedger(func(next *ledger) {
		if preparing {
			desc = "preparing"
			grant.Preparing = true
			next.SmartGrants[r.Pool] = grant
		} else {
			s := *r.Smart
			s.Announced = true
			r.Smart = &s
			next.Reservations[id] = r
		}
	})
	c.mu.Unlock()
	if err != nil || ctx.Err() != nil || !c.clock().Before(r.Smart.Deadline) {
		return
	}
	err = api.request(ctx, "POST", "/statuses/"+r.Smart.SHA, map[string]string{"state": "success", "context": r.Pool, "description": desc}, nil)
	// Never expose the HTTP response, repository URL, or commit SHA. Keep
	// this advisory separate from scheduling and clear it on the next
	// successful signal. A failed POST is still consumed by the journal.
	c.mu.Lock()
	c.smartSignalFailed = err != nil
	c.mu.Unlock()
}
