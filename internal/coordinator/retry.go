// Device loss is independent of a failed test. Require a local interruption
// and corroborating evidence from the same attempt before requesting a rerun.
package coordinator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/store"
)

type retryRecord struct {
	ArmedAt, LostAt, ConfirmedAt, IssuedAt time.Time
	Status, Detail                         string
	InterruptedStep                        int
	Generic                                bool `json:",omitempty"`
	AutoArch                               bool `json:",omitempty"`
}

func (r retryRecord) holds() bool {
	return r.Status == "submitting" || r.Status == "submitted" || r.Status == "unknown"
}

func (r retryRecord) finished() bool {
	return r.Status == "closed" || r.Status == "skipped" || r.Status == "rejected"
}

func (r retryRecord) state(status, detail string) retryRecord {
	r.Status, r.Detail = status, detail
	return r
}

// Called when an applied configuration starts with retries disabled. Preserve
// already issued intents across opt-out, but never revive an old unissued
// outage when an administrator enables the option again.
func (h *jobHistory) disableUnsubmitted() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.loadErr != nil {
		return
	}
	changed := false
	for id, e := range h.entries {
		r := e.Retry
		if r.ArmedAt.IsZero() || r.holds() || r.finished() {
			continue
		}
		if !r.LostAt.IsZero() || !e.Evidence.RunnerInterruptedAt.IsZero() {
			e.Retry = r.state("skipped", "自动重试已关闭，此次中断需手动重跑。")
		} else {
			e.Retry = retryRecord{}
		}
		h.entries[id] = e
		changed = true
	}
	if changed {
		h.saveErr = store.Save(h.path, h.entries)
	}
}

type retryJob struct {
	githubWorkflowJob
	CheckURL string `json:"check_run_url"`
	Steps    []retryStep
}

type retryStep struct {
	Number             int
	Status, Conclusion string
}

func (j retryJob) hasFailedStep() bool {
	for _, step := range j.Steps {
		if step.Conclusion == "failure" || step.Conclusion == "timed_out" {
			return true
		}
	}
	return false
}

func (j retryJob) interruptedStep(number int) bool {
	for _, step := range j.Steps {
		if step.Number == number && number > 0 && (step.Conclusion == "cancelled" || (step.Status == "in_progress" && step.Conclusion == "")) {
			return true
		}
	}
	return false
}

// GitHub can omit all terminal steps on a disconnected runner. In that case
// only an Actions service annotation on this exact job can resolve the cause.
// Fine-grained PATs need no Checks permission for the ordinary step path.
const runnerLossMessage = "The self-hosted runner lost communication with the server. Verify the machine is running and has a healthy network connection. Anything in your workflow that terminates the runner process, starves it for CPU/Memory, or blocks its network access can cause this error."

func (c *Coordinator) hasLossAnnotation(ctx context.Context, j retryJob) (bool, error) {
	prefix := c.api.base + "/check-runs/"
	id, err := strconv.ParseInt(strings.TrimPrefix(j.CheckURL, prefix), 10, 64)
	if err != nil || id <= 0 || j.CheckURL != prefix+strconv.FormatInt(id, 10) {
		return false, nil
	}
	var annotations []struct {
		Level                string `json:"annotation_level"`
		Path, Title, Message string
	}
	path := fmt.Sprintf("/check-runs/%d/annotations?per_page=100", id)
	if err := c.api.request(ctx, "GET", path, nil, &annotations); err != nil {
		if !errors.Is(err, errRateLimited) && (errors.Is(err, apiStatus(403)) || errors.Is(err, apiStatus(404))) {
			return false, nil
		}
		return false, err
	}
	if len(annotations) >= 100 {
		return false, nil
	}
	found := false
	for _, a := range annotations {
		if a.Level == "failure" {
			if a.Path != ".github" || a.Title != "" || a.Message != runnerLossMessage {
				return false, nil
			}
			found = true
		}
	}
	return found, nil
}

type retryRun struct {
	workflowRun
	Status, Conclusion string
	Attempt            int64 `json:"run_attempt"`
}

// The history file is already repository-scoped. A persisted submitting entry
// may represent a successful POST with a lost response. Never resend that POST.
func (h *jobHistory) saveRetry(e historyEntry, next retryRecord) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	current, ok := h.entries[e.Job.ID]
	if !ok || current.Retry != e.Retry || (current.Conflict && !e.Retry.holds()) || h.loadErr != nil {
		return false, h.loadErr
	}
	if next == current.Retry {
		return true, nil
	}
	previous := current
	current.Retry = next
	h.entries[e.Job.ID] = current
	if err := store.Save(h.path, h.entries); err != nil {
		h.entries[e.Job.ID] = previous
		h.saveErr = err
		return false, err
	}
	h.saveErr = nil
	return true, nil
}

// The caller holds claimMu, so a fresh registration cannot race the fence.
func (c *Coordinator) retryBlocksDevice(device, arch string) bool {
	h := &c.history
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, e := range h.entries {
		if !e.Retry.holds() || (device != "" && e.Evidence.DeviceID != device) {
			continue
		}
		// Generic Auto retries overlap both host architectures. Keep the
		// interrupted device out even if it reports a different architecture.
		if e.Retry.AutoArch || arch == AutoArch || e.Evidence.Arch == arch {
			return true
		}
	}
	return false
}

// Observe GitHub before unregistering an expired registration: unregistering
// can change the upstream job status. A normal Finish never enters here.
func (c *Coordinator) observeLeaseLoss(ctx context.Context, lease string, r reservation) error {
	h := &c.history
	var match historyEntry
	h.mu.Lock()
	for _, e := range h.entries {
		if e.Conflict || e.Retry.ArmedAt.IsZero() || e.Retry.ArmedAt.After(r.Expires) || e.Retry.holds() || e.Retry.finished() || !e.Retry.ConfirmedAt.IsZero() {
			continue
		}
		if e.Job.RunnerName == "local-ci-"+lease && e.Job.RunnerID == r.RunnerID && r.RunnerID > 0 && e.Evidence.DeviceID == r.Device && e.Evidence.LeaseID == lease {
			if match.Job.ID != 0 {
				h.mu.Unlock()
				return nil
			}
			match = e
		}
	}
	h.mu.Unlock()
	if match.Job.ID == 0 {
		return nil
	}
	return c.confirmRunnerLoss(ctx, match, r.Expires)
}

func (c *Coordinator) retryJob(ctx context.Context, e historyEntry) (retryJob, bool, error) {
	var j retryJob
	err := c.api.request(ctx, "GET", fmt.Sprintf("/actions/jobs/%d", e.Job.ID), nil, &j)
	if err != nil {
		return j, false, err
	}
	pool, reason, matching := queueLabels(j.Labels)
	valid := j.ID == e.Job.ID && j.RunID == e.Job.RunID && j.Attempt == 1 && j.RunnerID > 0 && j.RunnerID == e.Job.RunnerID && j.RunnerID == e.Evidence.RunnerID &&
		j.RunnerName == "local-ci-"+e.Evidence.LeaseID && e.Evidence.DeviceID != "" && e.ObservedPair && !e.Conflict &&
		matching && reason == "" && runnerHashes[e.Evidence.Arch] != "" && (pool.Arch == "" || pool.Arch == e.Evidence.Arch)
	return j, valid, nil
}

func (c *Coordinator) confirmRunnerLoss(ctx context.Context, e historyEntry, lost time.Time) error {
	next := e.Retry
	if next.LostAt.IsZero() {
		next.LostAt = lost.UTC()
		next = next.state("checking", "设备已失联，正在核对 GitHub 是否仍在执行原任务。")
		saved, err := c.history.saveRetry(e, next)
		if err != nil || !saved {
			return err
		}
		e.Retry = next
	}
	j, valid, err := c.retryJob(ctx, e)
	if err != nil {
		return err
	}
	if !valid || j.StartedAt.IsZero() || j.StartedAt.After(lost) {
		next = next.state("skipped", "未确认设备中断后原任务仍在执行，保留结果，需手动重跑。")
	} else if j.hasFailedStep() {
		next = next.state("skipped", "设备中断时 GitHub 已记录步骤失败或超时，保留原始结果。")
	} else if j.Status == "in_progress" {
		next.ConfirmedAt = c.clock().UTC()
		for _, step := range j.Steps {
			if step.Status == "in_progress" && step.Conclusion == "" {
				next.InterruptedStep = step.Number
				break
			}
		}
		next = next.state("watching", "已在设备中断后确认 GitHub 仍在执行原任务，等待原运行结束。")
	} else if j.failedAfterLoss(lost) {
		// The job API may have been unavailable before GitHub closed the
		// attempt. A cancelled step alone cannot attribute its failure.
		confirmed, err := c.hasLossAnnotation(ctx, j)
		if err != nil {
			return err
		}
		if confirmed {
			next.ConfirmedAt = c.clock().UTC()
			next = next.state("watching", "GitHub 已确认原任务因 Runner 断线而中断。")
		} else {
			next = next.state("skipped", "GitHub 未确认执行步骤中断或 Runner 断线，需手动核对结果。")
		}
	} else {
		next = next.state("skipped", "未确认设备中断后原任务仍在执行，保留结果，需手动重跑。")
	}
	_, err = c.history.saveRetry(e, next)
	return err
}

func (j retryJob) failedAfterLoss(lost time.Time) bool {
	return j.Status == "completed" && j.Conclusion == "failure" && !j.CompletedAt.IsZero() && !j.CompletedAt.Before(lost.Truncate(time.Second))
}

type deviceSnapshots func(time.Time) []deviceapi.DeviceSnapshot

func (c *Coordinator) reconcileRetries(ctx context.Context, devices deviceSnapshots) error {
	h := &c.history
	h.mu.Lock()
	var pending []historyEntry
	for _, e := range h.entries {
		r := e.Retry
		if r.holds() || (c.settings.AutoRetryRunnerLoss && !e.Conflict && !r.finished() && !r.ArmedAt.IsZero() && (!r.LostAt.IsZero() || !e.Evidence.RunnerInterruptedAt.IsZero())) {
			pending = append(pending, e)
		}
	}
	h.mu.Unlock()
	sort.Slice(pending, func(i, j int) bool { return pending[i].Job.ID < pending[j].Job.ID })
	var errs []error
	for _, e := range pending {
		if ctx.Err() != nil {
			return errors.Join(append(errs, ctx.Err())...)
		}
		if err := c.processRetry(ctx, e, devices); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (c *Coordinator) processRetry(ctx context.Context, e historyEntry, devices deviceSnapshots) error {
	r := e.Retry
	set := func(phase, msg string) error { _, err := c.history.saveRetry(e, r.state(phase, msg)); return err }
	if r.holds() {
		return c.reconcileIssued(ctx, e)
	}
	lost := r.LostAt
	if lost.IsZero() {
		lost = e.Evidence.RunnerInterruptedAt
	}
	if lost.Before(r.ArmedAt) || c.clock().Sub(lost) > 24*time.Hour {
		return set("skipped", "中断不在本次自动重试的观测窗口内，需手动重跑。")
	}
	if r.ConfirmedAt.IsZero() {
		return c.confirmRunnerLoss(ctx, e, lost)
	}
	if e.Job.Status != "completed" {
		return nil
	}
	if e.Job.Conclusion != "failure" {
		return set("skipped", "原任务没有以失败结束，保留 GitHub 结果。")
	}

	// Read the exact attempt's final steps, not the newest job with the same
	// display name. Explicit code/test failures take precedence over loss.
	j, valid, err := c.retryJob(ctx, e)
	if err != nil {
		return err
	}
	if !valid || !j.failedAfterLoss(lost) {
		return set("skipped", "无法确认属于原设备的中断任务，需手动重跑。")
	}
	if j.hasFailedStep() {
		return set("skipped", "GitHub 记录了执行步骤失败或超时，保留原始失败结果。")
	}
	if !j.interruptedStep(r.InterruptedStep) {
		confirmed, err := c.hasLossAnnotation(ctx, j)
		if err != nil {
			return err
		}
		if !confirmed {
			return set("skipped", "GitHub 未确认执行步骤中断或 Runner 断线，需手动核对结果。")
		}
	}

	// Serialize the final spare-capacity check and journal commit with Claim,
	// preventing the original device from getting a fresh registration in between.
	c.claimMu.Lock()
	defer c.claimMu.Unlock()
	pool, _, _ := queueLabels(j.Labels)
	arch := cmp.Or(pool.Arch, c.settings.DefaultArch)
	if !MatchesArch(arch, e.Evidence.Arch) {
		return set("skipped", "仓库默认架构已更改，原任务需在核对架构后手动重跑。")
	}
	cpus, memory := pool.resources(c.settings.MinimumCPUs(), c.settings.MemoryMiB)
	if c.retryBlocksDevice("", arch) || !c.hasSpareHost(e, devices(c.clock()), arch, cpus, memory) {
		return set("waiting", "等待另一台已开启共享、架构匹配且资源足够的设备。")
	}
	branch, err := c.privateBranch(ctx, true)
	if err != nil {
		return err
	}
	var run retryRun
	if err = c.api.request(ctx, "GET", fmt.Sprintf("/actions/runs/%d", e.Job.RunID), nil, &run); err != nil {
		return err
	}
	if run.ID != e.Job.RunID || run.Attempt != 1 || c.policyReason(run.workflowRun, branch) != "" {
		return set("skipped", "GitHub 运行身份或尝试次数已变化，保留当前运行。")
	}
	if run.Status != "completed" {
		return nil
	}
	if run.Conclusion != "failure" {
		return set("skipped", "原工作流未以失败结束，保留 GitHub 结果。")
	}
	if run.requiresTrust(branch) {
		reason, err := c.verifyTrust(ctx, run.workflowRun, &trustChecks{})
		if err != nil {
			return err
		}
		if reason != "" {
			return set("skipped", reason)
		}
	}
	// The pool may have changed while GitHub was verifying the run.
	if !c.hasSpareHost(e, devices(c.clock()), arch, cpus, memory) {
		return set("waiting", "等待另一台已开启共享、架构匹配且资源足够的设备。")
	}
	next := r.state("submitting", "已记录本次重试意图，正在向 GitHub 提交。")
	next.Generic = pool.Arch == ""
	next.AutoArch = arch == AutoArch
	next.IssuedAt = c.clock().UTC()
	saved, err := c.history.saveRetry(e, next)
	if err != nil || !saved {
		return err
	}
	e.Retry = next
	err = c.api.request(ctx, "POST", fmt.Sprintf("/actions/jobs/%d/rerun", e.Job.ID), nil, nil)
	var status apiStatus
	switch {
	case err == nil:
		next = next.state("submitted", "已向 GitHub 请求从头重跑一次，等待另一台设备接单。")
	case errors.Is(err, errRateLimited):
		// GitHub refused this request, or the local client never sent it.
		next.IssuedAt = time.Time{}
		next = next.state("waiting", "GitHub 暂时限制请求，正在等待下次重试。")
	case errors.As(err, &status) && status >= 400 && status < 500 && status != 408:
		next = next.state("rejected", fmt.Sprintf("GitHub 拒绝重跑（HTTP %d），请检查 Actions 写入权限或手动查看运行。", status))
	default:
		next = next.state("unknown", "GitHub 重跑请求结果待确认，为防止重复执行将只核对运行状态。")
	}
	_, err = c.history.saveRetry(e, next)
	return err
}

func (c *Coordinator) hasSpareHost(e historyEntry, devices []deviceapi.DeviceSnapshot, arch string, cpus, memory int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	occupied := make(map[string]int)
	for _, lease := range c.state.Reservations {
		// Even with spare slots elsewhere, a registration on the original
		// device could still receive the rerun until it is unregistered.
		if lease.Device == e.Evidence.DeviceID {
			return false
		}
		occupied[lease.Device]++
	}
	for _, d := range devices {
		if d.ID == "" || d.ID == e.Evidence.DeviceID || !MatchesArch(arch, d.Arch) || (c.settings.Docker && !d.Docker) {
			continue
		}
		// Heartbeats already report remaining CPU and memory. Older Runners
		// omit MaxRunners and can accept only a single lease.
		if occupied[d.ID] < max(1, d.MaxRunners) && d.State == "available" && d.CapacityKnown && d.CPUs >= cpus && d.MemoryMiB >= memory {
			return true
		}
	}
	return false
}

func (c *Coordinator) reconcileIssued(ctx context.Context, e historyEntry) error {
	r := e.Retry
	var run retryRun
	err := c.api.request(ctx, "GET", fmt.Sprintf("/actions/runs/%d", e.Job.RunID), nil, &run)
	switch {
	case err == nil && run.ID == e.Job.RunID && run.Attempt > 2:
		r = r.state("closed", fmt.Sprintf("第 2 次尝试已结束，GitHub 已进入第 %d 次尝试。", run.Attempt))
	case err == nil && run.ID == e.Job.RunID && run.Attempt == 2 && run.Status == "completed":
		r = r.state("closed", fmt.Sprintf("重跑已结束（尝试 %d，%s）。", run.Attempt, run.Conclusion))
	case err == nil && run.ID == e.Job.RunID && run.Attempt == 2:
		device, err := c.verifiedTakeover(ctx, e)
		if err != nil || device == "" {
			return err
		}
		r = r.state("closed", fmt.Sprintf("第 2 次尝试已由另一台设备 %s 接手。", device))
	case err == nil && run.ID == e.Job.RunID && run.Attempt == 1 && run.Status == "completed" && c.clock().Sub(r.IssuedAt) >= 30*time.Minute:
		r = r.state("closed", "GitHub 在 30 分钟后仍只有原尝试，已恢复原设备接单，请手动核对运行。")
	case errors.Is(err, apiStatus(404)) && c.clock().Sub(r.IssuedAt) >= 24*time.Hour:
		r = r.state("closed", "GitHub 已超过一天无法找到此运行，请手动核对。")
	default:
		return err
	}
	_, saveErr := c.history.saveRetry(e, r)
	return saveErr
}

// Display names need not be unique. Release the original host only when
// GitHub lists a single target of that name in attempt two and the local
// registration history proves it is running on a different device.
func (c *Coordinator) verifiedTakeover(ctx context.Context, original historyEntry) (string, error) {
	if original.Job.Name == "" {
		return "", nil
	}
	h := &c.history
	h.mu.Lock()
	var match historyEntry
	for _, e := range h.entries {
		if e.Job.RunID == original.Job.RunID && e.Job.Attempt == 2 && e.Job.Name == original.Job.Name &&
			(e.Job.Status == "in_progress" || e.Job.Status == "completed") && !e.Conflict && e.ObservedPair &&
			e.Evidence.DeviceID != "" && e.Evidence.DeviceID != original.Evidence.DeviceID && e.Job.RunnerID > 0 &&
			e.Job.RunnerID == e.Evidence.RunnerID && e.Job.RunnerName == "local-ci-"+e.Evidence.LeaseID {
			match = e
			break
		}
	}
	h.mu.Unlock()
	if match.Job.ID == 0 {
		return "", nil
	}
	count := 0
	verified := false
	seen := map[int64]bool{}
	for page := 1; ; page++ {
		var result struct {
			Total int `json:"total_count"`
			Jobs  []githubWorkflowJob
		}
		path := fmt.Sprintf("/actions/runs/%d/attempts/2/jobs?per_page=100&page=%d", original.Job.RunID, page)
		if err := c.api.request(ctx, "GET", path, nil, &result); err != nil {
			return "", err
		}
		for _, j := range result.Jobs {
			if j.ID <= 0 || seen[j.ID] {
				return "", nil
			}
			seen[j.ID] = true
			if j.Name == original.Job.Name {
				count++
				verified = j.ID == match.Job.ID && j.RunID == original.Job.RunID && j.Attempt == 2 &&
					j.RunnerName == match.Job.RunnerName && j.RunnerID == match.Job.RunnerID &&
					(j.Status == "in_progress" || j.Status == "completed")
			}
		}
		if len(seen) == result.Total {
			break
		}
		if count > 1 || len(result.Jobs) < 100 || len(seen) > result.Total {
			return "", nil
		}
	}
	if count != 1 || !verified {
		return "", nil
	}
	return cmp.Or(match.Evidence.DeviceName, match.Evidence.DeviceID), nil
}
