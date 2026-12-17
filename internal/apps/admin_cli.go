package apps

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/rx1223/sparemill/internal/appsecret"
	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/localui"
	"github.com/rx1223/sparemill/internal/protocol"
)

// cli is served exclusively on the owner-authenticated local management listener.
func (c *control) cli(w http.ResponseWriter, r *http.Request) bool {
	if !strings.HasPrefix(r.URL.Path, "/cli/") {
		return false
	}
	path := strings.TrimPrefix(r.URL.Path, "/cli/")
	var allow string
	switch path {
	case "status", "queue", "devices", "jobs", "invites", "cache":
		allow = "GET"
	case "configure", "invite", "invite-reissue", "invite-revoke", "revoke":
		allow = "POST"
	case "smoke":
		allow = "GET, POST"
	default:
		writeCLIError(w, http.StatusNotFound, errors.New("未知的 Coordinator 命令"))
		return true
	}
	if !slices.Contains(strings.Split(allow, ", "), r.Method) {
		w.Header().Set("Allow", allow)
		writeCLIError(w, http.StatusMethodNotAllowed, errors.New("该命令不支持此 HTTP 方法"))
		return true
	}
	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	switch path {
	case "cache":
		writeCLIJSON(w, 200, map[string]any{"recipes": coordinator.CacheRecipes()})
	case "configure":
		type configRequest struct {
			Repository  string `json:"repository"`
			Token       string `json:"token"`
			AuthMode    string `json:"auth_mode"`
			CPUs        int    `json:"cpus"`
			MemoryMiB   int    `json:"memory_mib"`
			DefaultArch string `json:"default_arch"`
			repositoryOptions
		}
		var in configRequest
		if err := decodeCLIRequest(w, r, &in, false); err != nil {
			writeCLIError(w, http.StatusBadRequest, err)
			break
		}
		var err error
		if in.SmartScheduling != nil && in == (configRequest{repositoryOptions: repositoryOptions{SmartScheduling: in.SmartScheduling}}) {
			err = c.setFirstScheduling(*in.SmartScheduling)
		} else {
			err = c.apply(coordinator.Settings{AuthMode: in.AuthMode, Repository: strings.TrimSpace(in.Repository), GitHubToken: strings.TrimSpace(in.Token), CPUs: in.CPUs, MemoryMiB: in.MemoryMiB, DefaultArch: in.DefaultArch}, true, &in.repositoryOptions)
		}
		if err != nil {
			writeCLIError(w, http.StatusBadRequest, err)
			break
		}
		c.cliStatus(w)
	case "status":
		c.cliStatus(w)
	case "devices":
		writeCLIJSON(w, http.StatusOK, deviceReport(c.reg.Snapshots(time.Now()), ""))
	case "jobs":
		c.serveJobs(w, r)
	case "queue":
		c.cliQueue(ctx, w)
	case "smoke":
		c.cliSmoke(ctx, w, r)
	case "invites":
		writeCLIJSON(w, http.StatusOK, map[string]any{"invites": c.reg.Invitations()})
	case "invite", "invite-reissue", "invite-revoke":
		c.cliInvite(w, r, path)
	case "revoke":
		var in struct {
			ID string `json:"id"`
		}
		if err := decodeCLIRequest(w, r, &in, false); err != nil {
			writeCLIError(w, http.StatusBadRequest, err)
			break
		}
		in.ID = strings.TrimSpace(in.ID)
		if in.ID == "" {
			writeCLIError(w, http.StatusBadRequest, errors.New("请输入要撤销的设备 ID"))
			break
		}
		removed, err := c.reg.Revoke(in.ID)
		if err != nil {
			writeCLIError(w, http.StatusInternalServerError, err)
			break
		}
		writeCLIJSON(w, http.StatusOK, map[string]any{"revoked": removed, "id": in.ID})
	}
	return true
}

func (c *control) cliInvite(w http.ResponseWriter, r *http.Request, command string) {
	c.mu.RLock()
	ready := c.engine != nil && !c.retired
	if command == "invite-reissue" {
		// Reissuance checks the saved address without holding the panel lock,
		// then revalidates the repository before rotating the credential.
		c.mu.RUnlock()
	} else {
		defer c.mu.RUnlock()
	}
	if !ready {
		writeCLIError(w, http.StatusConflict, errors.New("请先保存 GitHub 仓库配置"))
		return
	}
	var issued []deviceapi.IssuedInvite
	var err error
	if command == "invite" {
		var in struct {
			Count      *int     `json:"count"`
			Recipients []string `json:"recipients"`
		}
		if err = decodeCLIRequest(w, r, &in, true); err == nil {
			var names []string
			if names, err = inviteRecipients(in.Count, in.Recipients); err == nil {
				_, issued, err = c.reg.IssueInvitations(names, "", "", false)
			}
		}
	} else {
		var in struct {
			ID string `json:"id"`
		}
		if err = decodeCLIRequest(w, r, &in, false); err == nil {
			if command == "invite-revoke" {
				err = c.reg.RevokeInvite(in.ID)
				if err == nil {
					writeCLIJSON(w, http.StatusOK, map[string]any{"revoked": true, "id": in.ID})
					return
				}
			} else {
				var next deviceapi.IssuedInvite
				_, next, err = c.reissueChecked(r.Context(), in.ID, false)
				issued = []deviceapi.IssuedInvite{next}
			}
		}
	}
	if err != nil {
		writeCLIError(w, http.StatusBadRequest, err)
		return
	}
	result := map[string]any{"invites": issued, "expires_in_seconds": 600}
	if len(issued) == 1 {
		result["code"], result["id"] = issued[0].Code, issued[0].ID
	}
	writeCLIJSON(w, http.StatusOK, result)
}

func deviceReport(hosts []deviceapi.DeviceSnapshot, lang string) map[string]any {
	return map[string]any{"devices": reportedDeviceRows(hosts, lang, nil)}
}

func reportedDeviceRows(hosts []deviceapi.DeviceSnapshot, lang string, active map[string]int) []map[string]any {
	devices := make([]map[string]any, 0, len(hosts))
	for _, h := range hosts {
		var lastSeen *time.Time
		if !h.LastSeen.IsZero() {
			lastSeen = &h.LastSeen
		}
		row := map[string]any{
			"id": h.ID, "name": h.Name, "state": h.State, "arch": h.Arch, "cpus": h.CPUs,
			"memory_mib": h.MemoryMiB, "capacity_known": h.CapacityKnown, "last_seen": lastSeen,
		}
		if h.Sharing != nil {
			row["sharing"] = h.Sharing
			if lang != "" && h.Sharing.Reason != "" {
				row["sharing_reason"] = nativeText(lang, localui.SharingReason(h.Sharing.Reason))
			}
		}
		if active != nil {
			row["active_assignments"] = active[h.ID]
		}
		devices = append(devices, row)
	}
	return devices
}

func (c *control) cliStatus(w http.ResponseWriter) {
	writeCLIJSON(w, http.StatusOK, c.statusReport())
}
func (c *control) statusReport() map[string]any {
	status, _ := c.statusWithRevision()
	return status
}

func (c *control) statusWithRevision() (map[string]any, string) {
	c.mu.RLock()
	// Capture the revision under the same read lock as the editable fields.
	revision := nativeSettingsRevision(c.settings)
	cpus, mem, active := protocol.DefaultCPUs, protocol.DefaultMemoryMiB, 0
	repo := c.settings.Repository
	retry := c.settings.AutoRetryRunnerLoss
	trusted := c.settings.TrustedBranches
	docker := c.settings.Docker
	smart := c.settings.SmartFallback
	scheduling, minimum := c.settings.SmartScheduling, c.settings.SchedulingMinCPUs
	hosted := coordinator.HostedStatus{RunsOn: coordinator.HostedRunsOn}
	if c.engine != nil {
		hosted = c.engine.HostedStatus()
	}
	arch := c.settings.DefaultArch
	mode, slug := c.settings.AuthMode, ""
	if a := c.settings.GitHubApp; a != nil {
		slug = a.Slug
	}
	hasPAT := c.settings.GitHubToken != ""
	configured := c.engine != nil
	if configured {
		cpus, mem, active = c.settings.CPUs, c.settings.MemoryMiB, c.engine.Active()
	}
	c.mu.RUnlock()
	connections, total := c.connections()
	accounts, pools, setup := c.managementViews()
	if c.hub != nil {
		active = total
	}
	return map[string]any{
		"connection_id": repo, "connections": connections,
		"github_connections": accounts, "pools": pools, "github_setup": setup, "keychain_available": appsecret.KeychainAvailable(),
		"auth_mode": mode, "app_slug": slug, "has_pat": hasPAT, "configured": configured, "repository": repo, "default_arch": arch, "cpus": cpus, "memory_mib": mem,
		"smart_scheduling": scheduling, "scheduling_min_cpus": minimum,
		"auto_retry_runner_loss": retry, "trusted_branches": trusted, "docker": docker, "smart_fallback": smart, "smart_fallback_yaml": smartWorkflow(trusted, false), "smart_fallback_matrix_yaml": smartWorkflow(trusted, true),
		"hosted_fallback": hosted.Enabled, "hosted": hosted, "active_leases": active, "device_count": len(c.reg.List()),
	}, revision
}

func (c *control) cliQueue(ctx context.Context, w http.ResponseWriter) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.engine == nil {
		writeCLIError(w, http.StatusConflict, errors.New("请先配置 GitHub 仓库"))
		return
	}
	if c.suspended() {
		writeCLIError(w, http.StatusConflict, errPaused)
		return
	}
	snap, err := c.engine.Queue(ctx)
	if err != nil {
		writeCLIError(w, http.StatusBadGateway, err)
		return
	}
	policy := c.assignedPool()
	writeCLIJSON(w, http.StatusOK, policy.queueReport(snap, policy.eligible(c.reg.Snapshots(time.Now())), c.settings.MinimumCPUs(), c.settings.MemoryMiB, "zh-CN"))
}
func (p runnerPool) queueReport(snap coordinator.QueueSnapshot, hosts []deviceapi.DeviceSnapshot, cpus, mem int, lang string) map[string]any {
	jobs := make([]map[string]any, 0, len(snap.Jobs))
	for _, j := range snap.Jobs {
		reason, label, target := p.queueGuidance(j, hosts, snap.Devices, cpus, mem)
		jobs = append(jobs, map[string]any{
			"id": j.ID, "run_id": j.RunID, "name": j.Name, "workflow": j.Workflow, "url": j.URL,
			"arch": j.Arch, "cpus": j.CPUs, "memory_mib": j.MemoryMiB, "labels": j.Labels, "branch": j.Branch, "event": j.Event, "created_at": j.CreatedAt,
			"reason":       nativeText(lang, reason),
			"action_label": nativeText(lang, label), "action_url": target,
		})
	}
	return map[string]any{
		"required_cpu": cpus, "required_memory_mib": mem,
		"jobs": jobs, "default_branch": snap.DefaultBranch, "observed_at": snap.ObservedAt,
		"truncated": snap.Truncated, "policy_warning": nativeText(lang, snap.PolicyWarning),
	}
}

func (c *control) cliSmoke(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	var run coordinator.SmokeRun
	var err error
	if r.Method == "POST" {
		in := struct {
			Arch string `json:"arch"`
		}{Arch: "auto"}
		if err := decodeCLIRequest(w, r, &in, true); err != nil {
			writeCLIError(w, http.StatusBadRequest, err)
			return
		}
		if in.Arch != "auto" && in.Arch != "arm64" && in.Arch != "x64" {
			writeCLIError(w, http.StatusBadRequest, errors.New("arch 可为 auto、arm64 或 x64"))
			return
		}
		run, err = c.startSmokeRun(ctx, in.Arch)
		if err != nil && !errors.Is(err, errSmokePendingCleanup) {
			writeCLIError(w, http.StatusConflict, err)
			return
		}
	} else {
		c.mu.RLock()
		run = c.smoke.Current()
		if c.engine != nil && !c.suspended() {
			run, err = c.smoke.Refresh(ctx, c.engine)
		}
		c.mu.RUnlock()
		if id := r.URL.Query().Get("check_id"); id != "" && id != run.ID {
			writeCLIError(w, http.StatusConflict, errors.New("当前验收与指定 check_id 不匹配，此次跟踪已结束"))
			return
		}
		if err != nil {
			writeCLIError(w, http.StatusBadGateway, err)
			return
		}
	}
	writeCLIJSON(w, http.StatusOK, c.smokeReport(run, "zh-CN"))
}
func (c *control) smokeReport(run coordinator.SmokeRun, lang string) map[string]any {
	evidence, ok := c.reg.Evidence(run.LeaseID)
	result := map[string]any{
		"status": "no_test", "check_id": run.ID,
		"run_id": run.RunID, "run_url": run.RunURL, "run_conclusion": run.Conclusion,
		"job_id": run.JobID, "job_url": run.JobURL, "job_status": run.JobStatus, "job_conclusion": run.JobConclusion,
		"vm_deleted_at": nil,
	}
	if v := smokeResults(run, evidence, ok); v != nil {
		result["status"], result["label"], result["summary"] = v.Status, nativeText(lang, v.Label), nativeText(lang, v.Summary)
		result["device_name"] = v.DeviceName
		if !v.VMDeletedAt.IsZero() {
			result["vm_deleted_at"] = v.VMDeletedAt
		}
		if lang == "en" {
			for i, s := range v.Stages {
				v.Stages[i].Name = nativeText(lang, s.Name)
				if s.Name != "设备接单" || !s.Seen {
					if stamp, detail, ok := strings.Cut(s.Detail, " · "); ok {
						v.Stages[i].Detail = stamp + " · " + nativeText(lang, detail)
					} else {
						v.Stages[i].Detail = nativeText(lang, s.Detail)
					}
				}
			}
		}
		result["stages"], result["pool"], result["branch"] = v.Stages, run.Pool, run.Branch
	}
	return result
}
