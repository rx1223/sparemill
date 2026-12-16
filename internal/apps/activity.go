package apps

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/deviceapi"
)

type stage struct {
	Name   string `json:"name"`
	Detail string `json:"detail"`
	Seen   bool   `json:"seen"`
}
type smokeView struct {
	Steps                                        []coordinator.SmokeStep
	Label, Summary, Pool, Branch, RunURL, JobURL string
	Status, DeviceName                           string
	VMDeletedAt                                  time.Time
	RunID, JobID                                 int64
	Stages                                       []stage
}

func smokeResults(run coordinator.SmokeRun, evidence deviceapi.LeaseEvidence, found bool) *smokeView {
	if run.ID == "" {
		return nil
	}
	matched := found && run.LeaseID != "" && evidence.LeaseID == run.LeaseID && run.RunnerID > 0 && evidence.RunnerID == run.RunnerID
	if !matched {
		evidence = deviceapi.LeaseEvidence{}
	}
	v := &smokeView{Status: "running", DeviceName: evidence.DeviceName, VMDeletedAt: evidence.VMDeletedAt, Pool: run.Pool, Branch: run.Branch, RunURL: run.RunURL, RunID: run.RunID, JobURL: run.JobURL, JobID: run.JobID, Steps: run.Steps}
	jobDone := run.JobStatus == "completed"
	githubOK := run.Status == "completed" && run.Conclusion == "success" && jobDone && run.JobConclusion == "success"
	proven := matched && !evidence.AcceptedAt.IsZero() && !evidence.VMCreatedAt.IsZero() && !evidence.VMDeletedAt.IsZero()
	if run.Done() {
		v.Status = "failed"
	}
	switch {
	case githubOK && proven:
		v.Status = "passed"
		v.Label = "全程通过"
		v.Summary = "GitHub 测试成功，执行它的设备已确认删除本次 VM。"
	case run.Error != "":
		v.Label = "需要检查"
		v.Summary = run.Error
	case run.Status == "failed" || run.Status == "unknown":
		v.Label = "需要检查"
		v.Summary = "请检查 GitHub 运行记录与工作流配置。"
	case run.Status == "completed" && !githubOK:
		v.Label = "验收未通过"
		v.Summary = fmt.Sprintf("GitHub 运行结果：%s。", run.Conclusion)
	case githubOK && matched && !evidence.VMDeletedAt.IsZero():
		v.Status = "incomplete"
		v.Label = "设备记录不完整"
		v.Summary = "VM 已报告删除，仍缺少本次接单或创建记录。"
	case githubOK:
		v.Status = "pending_cleanup"
		v.Label = "GitHub 已通过 · 待设备确认"
		v.Summary = "需收到执行此 job 的 Runner 对同一台 VM 的回收记录。旧版或断线设备可能无法提供。"
	case run.JobStatus == "in_progress":
		v.Label = "测试执行中"
	case run.RunID > 0:
		v.Label = "等待 GitHub 调度"
	default:
		v.Label = "等待 GitHub 确认提交"
	}
	add := func(name string, at time.Time, detail string) {
		if !at.IsZero() {
			detail = stamp(at) + " · " + detail
		} else {
			detail = "尚未确认"
		}
		v.Stages = append(v.Stages, stage{name, detail, !at.IsZero()})
	}
	add("提交测试", run.StartedAt, "Coordinator 发起请求")
	accepted := "等待 GitHub 报告实际执行设备"
	if matched {
		accepted = evidence.DeviceName
	}
	add("设备接单", evidence.AcceptedAt, accepted)
	add("创建临时 VM", evidence.VMCreatedAt, "设备核验 VM 归属")
	add("准备启动 GitHub runner", evidence.RunnerStartingAt, "来宾环境已准备")
	jobText := run.JobStatus
	if jobDone {
		jobText = run.JobConclusion
	}
	if jobText == "" {
		jobText = "等待分派"
	}
	if jobDone && !run.JobCompletedAt.IsZero() {
		jobText = stamp(run.JobCompletedAt) + " · " + jobText
	}
	v.Stages = append(v.Stages, stage{"执行 GitHub job", jobText, jobDone || run.JobStatus == "in_progress"})
	add("删除 VM", evidence.VMDeletedAt, "设备完成删除并核对实例列表")
	return v
}

func (c *control) startSmoke(ctx context.Context, choice string) error {
	_, err := c.startSmokeRun(ctx, choice)
	return err
}

var errSmokePendingCleanup = errors.New("上次测试正在等待设备的 VM 删除回执，请稍后再发起新测试")

func (c *control) startSmokeRun(ctx context.Context, choice string) (coordinator.SmokeRun, error) {
	c.smokeAction.Lock()
	defer c.smokeAction.Unlock()
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.suspended() {
		return coordinator.SmokeRun{}, errPaused
	}
	if c.hub != nil && c.hub.updatePending() {
		return coordinator.SmokeRun{}, errUpdatePending
	}
	if c.engine == nil {
		return coordinator.SmokeRun{}, errors.New("请先配置 GitHub 仓库")
	}
	previous := c.smoke.Current()
	if previous.ID != "" && !previous.Done() {
		return previous, nil
	}
	if previous.Conclusion == "success" && previous.JobConclusion == "success" && time.Since(previous.JobCompletedAt) < 3*time.Minute {
		ev, ok := c.reg.Evidence(previous.LeaseID)
		if !ok || ev.RunnerID != previous.RunnerID || previous.RunnerID <= 0 || ev.VMDeletedAt.IsZero() {
			return previous, errSmokePendingCleanup
		}
	}
	if c.hub != nil {
		c.hub.poolGate.RLock()
		defer c.hub.poolGate.RUnlock()
	}
	policy := c.assignedPool()
	hosts := policy.eligible(c.reg.Snapshots(time.Now()))
	if policy.ID != allDevices {
		if len(hosts) == 0 {
			return previous, errPoolEmpty
		}
		if (choice == "arm64" || choice == "x64") && !slices.ContainsFunc(hosts, func(h deviceapi.DeviceSnapshot) bool { return h.Arch == choice }) {
			return previous, errors.New("此 Runner 池暂无设备报告所选架构，请检查成员或选择其他架构")
		}
	}
	pool, err := smokePool(choice, hosts, c.settings)
	if err != nil {
		return previous, err
	}
	return c.smoke.Start(ctx, c.engine, pool)
}
func (c *control) activity(ctx context.Context) activityView {
	hosts := c.reg.Snapshots(time.Now())
	v := activityView{Devices: deviceRows(hosts)}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.engine == nil {
		return v
	}
	v.Repo = c.settings.Repository
	v.Active = c.engine.Active()
	v.CPU = c.settings.MinimumCPUs()
	v.Memory = c.settings.MemoryMiB
	if c.suspended() {
		v.QueueError = errPaused.Error()
		return v
	}
	// Queue and run status have independent caches and can succeed independently.
	type result struct {
		run coordinator.SmokeRun
		err error
	}
	updates := make(chan result, 1)
	go func() { run, err := c.smoke.Refresh(ctx, c.engine); updates <- result{run, err} }()
	snap, err := c.engine.Queue(ctx)
	if err != nil {
		v.QueueError = err.Error()
	}
	if !snap.ObservedAt.IsZero() {
		v.Observed = stamp(snap.ObservedAt)
	}
	v.Branch = snap.DefaultBranch
	v.Truncated = snap.Truncated
	v.PolicyWarning = snap.PolicyWarning
	policy := c.assignedPool()
	hosts = policy.eligible(hosts)
	for _, j := range snap.Jobs {
		reason, label, target := policy.queueGuidance(j, hosts, snap.Devices, v.CPU, v.Memory)
		v.Jobs = append(v.Jobs, jobRow{Arch: j.Arch, CPUs: j.CPUs, MemoryMiB: j.MemoryMiB, ID: j.ID, Name: j.Name, Workflow: j.Workflow, URL: j.URL, Labels: strings.Join(j.Labels, ", "), Created: stamp(j.CreatedAt), Reason: reason, Branch: j.Branch, Event: j.Event, ActionLabel: label, ActionURL: target})
	}
	u := <-updates
	if u.err != nil {
		v.SmokeError = u.err.Error()
	}
	if u.run.ID == "" {
		u.run = c.smoke.Current()
	}
	ev, ok := c.reg.Evidence(u.run.LeaseID)
	v.Smoke = smokeResults(u.run, ev, ok)
	return v
}

func (c *control) serveActivity(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	v := c.activity(ctx)
	if r.URL.Path == "/monitor" {
		if arch := r.URL.Query().Get("arch"); arch == "arm64" || arch == "x64" {
			v.DeviceArch = arch
			var filtered []deviceRow
			for _, d := range v.Devices {
				if d.Arch == arch {
					filtered = append(filtered, d)
				}
			}
			v.Devices = filtered
		}
		_ = monitorPage.ExecuteTemplate(w, "page", v)
		return
	}
	_ = monitorPage.ExecuteTemplate(w, "activity", v)
}

func queueAction(j coordinator.QueueJob, hosts []deviceapi.DeviceSnapshot, leases map[string]coordinator.LeaseState, cpu, mem int) (string, string) {
	if j.CPUs > 0 {
		cpu, mem = j.CPUs, j.MemoryMiB
	}
	if j.PolicyReason != "" || !coordinator.ValidArchPolicy(j.Arch) {
		if j.WorkflowID > 0 {
			return "查看此工作流的配置", fmt.Sprintf("/workflows/connect?id=%d", j.WorkflowID)
		}
		return "选择要检查的工作流", "/workflows/connect"
	}
	for _, h := range hosts {
		if canAcceptVM(h, j.Arch, cpu, mem, j.Docker) {
			if _, full := fullHost(h, leases); !full {
				return "查看 GitHub 排队进度", j.URL
			}
		}
	}
	for _, h := range hosts {
		if coordinator.MatchesArch(j.Arch, h.Arch) {
			target := "/monitor#devices"
			if j.Arch != coordinator.AutoArch {
				target = "/monitor?arch=" + j.Arch + "#devices"
			}
			return "查看 " + archLabel(j.Arch) + " 设备状态", target
		}
	}
	target := "/#invite-devices"
	if j.Arch != coordinator.AutoArch {
		target = "/?invite_arch=" + j.Arch + "#invite-devices"
	}
	return "邀请一台 " + archLabel(j.Arch) + " 设备", target
}
