package apps

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/deviceapi"
)

// Native windows poll local snapshots frequently. Share the slower GitHub read
// between windows and never make a UI status poll wait for a remote response.
type nativeObservation struct {
	mu      sync.Mutex
	engine  *coordinator.Coordinator
	pending chan struct{}
	checked time.Time
	queue   coordinator.QueueSnapshot
	err     error
}

func (c *control) observeNative(ctx context.Context, e *coordinator.Coordinator, force bool) (coordinator.QueueSnapshot, error) {
	n := &c.native
	n.mu.Lock()
	if n.engine != e {
		n.engine = e
		n.pending = nil
		n.checked = time.Time{}
		n.queue = coordinator.QueueSnapshot{}
		n.err = nil
	}
	if n.pending == nil && (force || time.Since(n.checked) >= 30*time.Second) {
		done := make(chan struct{})
		n.pending = done
		go func() {
			defer close(done)
			// Queue observations also write history. Keep the old engine from
			// writing over the new engine's journal during a credentials change.
			c.mu.RLock()
			defer c.mu.RUnlock()
			if c.suspended() || c.engine != e {
				n.mu.Lock()
				if n.pending == done {
					n.pending = nil
					n.err = errChanged
					n.checked = time.Time{}
				}
				n.mu.Unlock()
				return
			}
			parent := c.ctx
			if parent == nil {
				parent = context.Background()
			}
			scope, cancel := context.WithTimeout(parent, 30*time.Second)
			defer cancel()
			if c.smoke != nil {
				if run := c.smoke.Current(); run.ID != "" && !run.Done() {
					_, _ = c.smoke.Refresh(scope, e)
				}
			}
			snap, err := e.Queue(scope)
			n.mu.Lock()
			defer n.mu.Unlock()
			if n.engine != e || n.pending != done {
				return
			}
			n.pending = nil
			n.checked = time.Now()
			n.err = err
			if err == nil {
				n.queue = snap
			}
		}()
	}
	pending := n.pending
	snap, err := n.queue, n.err
	n.mu.Unlock()
	if !force || pending == nil {
		return snap, err
	}
	select {
	case <-ctx.Done():
		return snap, ctx.Err()
	case <-pending:
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.engine != e {
		return coordinator.QueueSnapshot{}, errors.New("Repository configuration changed")
	}
	return n.queue, n.err
}

// Use the same heartbeats, pool membership and VM requirements as the
// scheduler. This describes devices, not the number of concurrent slots.
// A blocked host may still have spare CPU and memory.
func nativeReadiness(eligible []deviceapi.DeviceSnapshot, s coordinator.Settings) map[string]any {
	blockers := make(map[string]string)
	for _, d := range eligible {
		switch {
		case d.State != "available":
			blockers[d.ID] = d.State
		case !d.CapacityKnown:
			blockers[d.ID] = "unknown"
		case s.DefaultArch == "":
			blockers[d.ID] = "pending_arch"
		case !coordinator.MatchesArch(s.DefaultArch, d.Arch):
			blockers[d.ID] = "different_arch"
		case s.Docker && !d.Docker:
			blockers[d.ID] = "docker_required"
		case !canAcceptVM(d, s.DefaultArch, s.MinimumCPUs(), s.MemoryMiB, s.Docker):
			blockers[d.ID] = "insufficient_resources"
		}
	}
	return map[string]any{"members": len(eligible), "ready": len(eligible) - len(blockers), "blockers": blockers}
}

// Include only the nonsecret repository settings sent by the native editor.
// Heartbeats, queue activity and changes to other repositories are unrelated.
func nativeSettingsRevision(s coordinator.Settings) string {
	return fmt.Sprintf("%q/%q/%q/%d/%d/%t/%t/%t/%t/%t/%t/%d",
		s.Repository, s.AuthMode, s.DefaultArch, s.CPUs, s.MemoryMiB,
		s.AutoRetryRunnerLoss, s.TrustedBranches, s.Docker, s.HostedFallback, s.SmartFallback, s.SmartScheduling, s.SchedulingMinCPUs)
}

// Revocation applies across the entire Coordinator. Count by device ID, even
// when two Macs have the same name. Omit the count if any engine is unknown.
func (c *control) deviceAssignments(engine *coordinator.Coordinator) map[string]int {
	counts := make(map[string]int)
	if c.hub == nil {
		if engine != nil {
			engine.AddActiveByDevice(counts)
		}
		return counts
	}
	for _, repo := range c.hub.snapshot().Repositories {
		if repo.Settings.Repository == "" {
			continue
		}
		e := repo.panel.routing.Load()
		if e == nil {
			return nil
		}
		e.AddActiveByDevice(counts)
	}
	return counts
}

// A status poll may report availability, never the invitation itself.
type desktopInvite struct {
	deviceapi.Invitation
	CopyAvailable bool `json:"can_copy"`
}

func (c *control) DesktopSnapshot(lang string) (any, map[string]any) {
	status, revision := c.statusWithRevision()
	status["configuration_revision"] = revision
	if v, ok := status["hosted"].(coordinator.HostedStatus); ok {
		v.Error = nativeText(lang, v.Error)
		status["hosted"] = v
	}
	if setup, ok := status["github_setup"].(appStatus); ok {
		setup.Error = nativeText(lang, setup.Error)
		status["github_setup"] = setup
	}
	c.mu.RLock()
	engine, settings, address := c.engine, c.settings, c.inviteAddress
	paused := c.suspended()
	c.mu.RUnlock()
	devices := c.reg.Snapshots(time.Now())
	policy := c.assignedPool()
	eligible := policy.eligible(devices)
	status["recommended_arch"] = preferredArch(eligible, settings.MinimumCPUs(), settings.MemoryMiB, settings.Docker)
	c.mu.RLock()
	setup := c.setupStatusLocked()
	c.mu.RUnlock()
	status["app_setup"], status["app_setup_error"], status["app_repository"] = setup.Stage, nativeText(lang, setup.Error), setup.Repository
	status["address"] = address
	invites := []desktopInvite{}
	for _, i := range c.reg.Invitations() {
		invites = append(invites, desktopInvite{i, i.CanCopy})
	}
	data := map[string]any{
		"cache":   map[string]any{"recipes": coordinator.CacheRecipes()},
		"devices": map[string]any{"devices": reportedDeviceRows(devices, lang, c.deviceAssignments(engine))},
		"invites": map[string]any{"invites": invites},
	}
	if c.smoke != nil {
		data["smoke"] = c.smokeReport(c.smoke.Current(), lang)
	}
	if engine != nil {
		if !paused {
			data["readiness"] = nativeReadiness(eligible, settings)
		}
		c.mu.RLock()
		if c.retired || c.engine != engine {
			c.mu.RUnlock()
			return status, data
		}
		receipts := c.reg.LeaseHistory()
		report := engine.JobReport(receipts)
		c.mu.RUnlock()
		c.dashboardPool(&report, engine, eligible, receipts)
		report.Warning = nativeText(lang, report.Warning)
		for i := range report.Jobs {
			report.Jobs[i].RetryDetail = nativeText(lang, report.Jobs[i].RetryDetail)
		}
		data["jobs"] = report
		if paused {
			return status, data
		}
		snap, err := c.observeNative(c.ctx, engine, false)
		report.Dashboard.ObserveGitHub(err)
		data["jobs"] = report
		queue := policy.queueReport(snap, eligible, settings.MinimumCPUs(), settings.MemoryMiB, lang)
		if err != nil {
			queue["warning"] = nativeText(lang, err.Error())
		}
		data["queue"] = queue
	}
	return status, data
}

func (c *control) DesktopAction(ctx context.Context, action string, f map[string]string, lang string) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	c.mu.RLock()
	engine, settings := c.engine, c.settings
	paused := c.suspended()
	c.mu.RUnlock()
	switch action {
	case "app-cancel":
		return nil, c.cancelSetup()
	case "app-connect":
		url, err := c.startAppSetup(ctx, f["repository"], f["workflow_read"] == "true")
		return map[string]string{"url": url}, err
	case "first-scheduling":
		enabled, err := nativeBool(f, "enabled")
		if err != nil || enabled == nil {
			return nil, errors.New("Invalid setting")
		}
		return nil, c.setFirstScheduling(*enabled)
	case "configure":
		cpus, e := strconv.Atoi(f["cpus"])
		if e != nil {
			return nil, errors.New("Invalid CPU count")
		}
		mem, e := strconv.Atoi(f["memory_mib"])
		if e != nil {
			return nil, errors.New("Invalid memory size")
		}
		retry, e := nativeBool(f, "auto_retry_runner_loss")
		if e != nil {
			return nil, e
		}
		trusted, e := nativeBool(f, "trusted_branches")
		if e != nil {
			return nil, e
		}
		docker, e := nativeBool(f, "docker")
		if e != nil {
			return nil, e
		}
		hosted, e := nativeBool(f, "hosted_fallback")
		if e != nil {
			return nil, e
		}
		smart, e := nativeBool(f, "smart_fallback")
		if e != nil {
			return nil, e
		}
		scheduling, e := nativeBool(f, "smart_scheduling")
		if e != nil {
			return nil, e
		}
		options := &repositoryOptions{AutoRetryRunnerLoss: retry, TrustedBranches: trusted, Docker: docker, HostedFallback: hosted, SmartFallback: smart, SmartScheduling: scheduling}
		if raw, ok := f["scheduling_min_cpus"]; ok {
			options.SchedulingMinCPUs, e = parseSchedulingMinimum(raw)
			if e != nil {
				return nil, e
			}
		}
		// Older windows omit the revision. Compare the editor's original
		// snapshot and apply under one lock so a concurrent CLI edit cannot
		// silently restore an old branch policy (or other repository setting).
		c.mu.Lock()
		defer c.mu.Unlock()
		if rev, ok := f["revision"]; ok && rev != nativeSettingsRevision(c.settings) {
			if lang == "en" {
				return nil, errors.New("Repository settings changed elsewhere. Reload before saving.")
			}
			return nil, errors.New("仓库设置已在别处更改，请重新载入后再保存。")
		}
		return nil, c.applyLocked(coordinator.Settings{AuthMode: f["auth_mode"], Repository: f["repository"], GitHubToken: strings.TrimSpace(f["token"]), CPUs: cpus, MemoryMiB: mem, DefaultArch: f["default_arch"]}, true, options)
	// Existing devices and invites outlive the last repository.
	case "revoke":
		if f["id"] == "" {
			return nil, errors.New("请输入要撤销的设备 ID")
		}
		ok, e := c.reg.Revoke(f["id"])
		return map[string]bool{"revoked": ok}, e
	case "invite-revoke":
		return nil, c.reg.RevokeInvite(f["id"])
	case "invite-copy":
		if id := f["id"]; id != "" {
			issued := c.reg.PanelBatch(id)
			if len(issued) == 1 && issued[0].ID == id {
				return map[string]string{"id": id, "text": issued[0].Text()}, nil
			}
		}
		return nil, errors.New("此邀请已失效或无法再次复制，请检查邀请状态")
	case "jobs", "devices", "invites":
		return nil, nil
	}
	if engine == nil {
		return nil, errors.New("请先配置 GitHub 仓库")
	}
	switch action {
	case "queue":
		if paused {
			return nil, errPaused
		}
		_, e := c.observeNative(ctx, engine, true)
		return nil, e
	case "smoke":
		if paused {
			return c.smokeReport(c.smoke.Current(), lang), nil
		}
		v, e := c.smoke.Refresh(ctx, engine)
		return c.smokeReport(v, lang), e
	case "smoke-run":
		arch := f["arch"]
		if arch == "" {
			arch = "auto"
		}
		if arch != "auto" && arch != "x64" && arch != "arm64" {
			return nil, errors.New("Invalid architecture")
		}
		run, e := c.startSmokeRun(ctx, arch)
		if errors.Is(e, errSmokePendingCleanup) {
			e = nil
		}
		return c.smokeReport(run, lang), e
	case "jobs-export":
		c.mu.RLock()
		defer c.mu.RUnlock()
		if c.retired || c.engine != engine {
			return nil, errChanged
		}
		b, e := jobCSV(engine.JobReport(c.reg.LeaseHistory()))
		return map[string]any{"content": string(b)}, e
	case "check-address", "setup-serve":
		return c.inviteNetworkAction(ctx, action, f["address"], f["confirmed"] == "true", lang)
	case "suggest-address":
		return map[string]string{"address": c.suggestInviteAddress(ctx)}, nil
	case "invite", "invite-reissue":
		var issued []deviceapi.IssuedInvite
		if action == "invite-reissue" {
			_, i, e := c.reissueChecked(ctx, f["id"], true)
			if e != nil {
				return nil, e
			}
			issued = []deviceapi.IssuedInvite{i}
		} else {
			var names []string
			for _, line := range strings.Split(f["recipients"], "\n") {
				if v := strings.TrimSpace(line); v != "" {
					names = append(names, v)
				}
			}
			var count *int
			if raw := f["count"]; raw != "" {
				n, e := strconv.Atoi(raw)
				if e != nil {
					return nil, errors.New("请填写 1–50 之间的邀请份数")
				}
				count = &n
			}
			names, e := inviteRecipients(count, names)
			if e != nil {
				return nil, e
			}
			_, issued, e = c.makePanelInvites(ctx, f["mode"], f["address"], f["arch"], names)
			if e != nil {
				return nil, e
			}
		}
		type issuedRow struct {
			deviceapi.IssuedInvite
			Text string `json:"text"`
		}
		rows := make([]issuedRow, 0, len(issued))
		for _, i := range issued {
			rows = append(rows, issuedRow{i, i.Text()})
		}
		return map[string]any{"invites": rows}, nil
	case "smoke-setup":
		info, e := engine.SmokeWorkflow(ctx)
		if e != nil {
			return nil, e
		}
		v := workflowSetupLinks(info, nil)
		return map[string]any{"status": info.Status, "branch": info.Branch, "template": v.Template, "file_url": v.FileURL, "new_file_url": v.NewFileURL, "actions_url": v.ActionsURL}, nil
	case "workflow-catalog":
		page := 1
		if raw := f["page"]; raw != "" {
			var e error
			page, e = strconv.Atoi(raw)
			if e != nil {
				return nil, errors.New("工作流页码无效")
			}
		}
		catalog, e := engine.WorkflowCatalog(ctx, page)
		if e != nil {
			return nil, e
		}
		files := make([]map[string]any, 0, len(catalog.Files))
		for _, i := range catalog.Files {
			files = append(files, map[string]any{"id": i.ID, "name": i.Name, "path": i.Path})
		}
		return map[string]any{"workflows": files, "page": page, "has_next": catalog.More, "branch": catalog.Branch}, nil
	case "workflow-review":
		id, e := strconv.ParseInt(f["id"], 10, 64)
		if e != nil {
			return nil, errors.New("工作流编号无效")
		}
		if len(f["source"]) > coordinator.MaxWorkflowBytes {
			return nil, errors.New("工作流内容过大或格式不正确")
		}
		review, e := engine.WorkflowReview(ctx, id, f["source"])
		if e != nil {
			return nil, e
		}
		ready := readyPools(c.eligibleDevices(time.Now()), settings)
		rows := make([]map[string]any, 0, len(review.Jobs))
		for _, j := range review.Jobs {
			row := workflowRow(j, settings.DefaultArch, ready)
			name := j.Name
			if name == "" {
				name = j.Key
			}
			rows = append(rows, map[string]any{"name": name, "key": j.Key, "current": j.Before,
				"recommended": j.Replacement(row.Suggested.Label), "routing": j.Routing(row.Suggested.Label), "reason": nativeText(lang, j.Problem)})
		}
		return map[string]any{"name": review.File.Name, "path": review.File.Path, "view_url": review.ViewURL, "edit_url": review.EditURL, "warning": nativeText(lang, review.Notice), "jobs": rows}, nil
	default:
		return nil, errors.New("Unknown Coordinator command")
	}
}
