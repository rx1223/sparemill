package coordinator

import (
	"path/filepath"
	"sort"
	"time"

	"github.com/rx1223/sparemill/internal/deviceapi"
)

type JobRecord struct {
	JobID                     int64      `json:"job_id"`
	RunID                     int64      `json:"run_id"`
	Attempt                   int64      `json:"run_attempt,omitempty"`
	URL                       string     `json:"url"`
	Workflow                  string     `json:"workflow"`
	Name                      string     `json:"name"`
	Device                    string     `json:"device"`
	Arch                      string     `json:"arch"`
	CPUs                      int        `json:"cpus,omitempty"`
	MemoryMiB                 int        `json:"memory_mib,omitempty"`
	Status                    string     `json:"status"`
	Conclusion                string     `json:"conclusion,omitempty"`
	CreatedAt                 *time.Time `json:"created_at,omitempty"`
	StartedAt                 *time.Time `json:"started_at,omitempty"`
	CompletedAt               *time.Time `json:"completed_at,omitempty"`
	QueueSeconds              *int64     `json:"created_to_start_seconds"`
	PrepSeconds               *int64     `json:"vm_preparation_seconds"`
	RunSeconds                *int64     `json:"job_run_seconds"`
	EstimateSamples           int        `json:"estimate_samples"`
	EstimatedRemainingSeconds *int64     `json:"estimated_remaining_seconds"`
	DeletedAt                 *time.Time `json:"vm_deleted_at"`
	CleanupSeconds            *int64     `json:"cleanup_seconds"`
	RetryStatus               string     `json:"retry_status,omitempty"`
	RetryDetail               string     `json:"retry_detail,omitempty"`
}

func (j JobRecord) PastMedian() bool {
	return j.EstimatedRemainingSeconds != nil && *j.EstimatedRemainingSeconds == 0
}

type JobReport struct {
	Dashboard Dashboard     `json:"dashboard"`
	Jobs      []JobRecord   `json:"jobs"`
	Savings   SavingsReport `json:"savings"`
	Insights  JobInsights   `json:"insights"`
	Unmatched int           `json:"unmatched_leases"`
	Conflicts int           `json:"identity_conflicts"`
	LastSync  *time.Time    `json:"last_synced_at"`
	Warning   string        `json:"warning,omitempty"`
}

func intervalSeconds(start, end time.Time) *int64 {
	if start.IsZero() || end.IsZero() || end.Before(start) {
		return nil
	}
	seconds := int64(end.Sub(start) / time.Second)
	return &seconds
}

func timestamp(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	utc := t.UTC()
	return &utc
}

// JobReport reads the retained observations locally so history and CSV stay
// available while a host is offline or GitHub has rate-limited the sampler.
func (c *Coordinator) JobReport(receipts []deviceapi.LeaseEvidence) JobReport {
	receipts = c.receipts(receipts)
	h := &c.history
	now := c.clock()
	h.observe(nil, receipts, now)
	h.mu.Lock()
	r := JobReport{Jobs: []JobRecord{}, LastSync: timestamp(h.lastSync)}
	if h.loadErr != nil {
		r.Warning = "无法读取 " + filepath.Base(h.path) + "。当前仅在内存中记录新任务，退出后会丢失。请恢复文件后重启 Coordinator。"
	}
	if h.saveErr != nil {
		r.Warning = "任务记录尚未写入磁盘，Coordinator 将重试。"
	}
	if h.syncErr != nil {
		r.Warning += "GitHub 任务记录同步暂未完成，将重试。"
	}
	matched := map[string]bool{}
	// A rerun can assign a new job ID to an unchanged result. Retain the
	// earliest attempt per execution so a single-use runner is not billed twice.
	seen := make(map[executionIdentity]int)
	verifiedEntries := 0
	delayedCleanup := 0
	window := now.UTC().AddDate(0, 0, -30)
	historyError, syncError := h.loadErr != nil || h.saveErr != nil, h.syncErr
	for _, entry := range h.entries {
		if entry.Conflict {
			r.Conflicts++
			continue
		}
		ev := entry.Evidence
		if ev.LeaseID != "" {
			verifiedEntries++
		}
		j := entry.Job
		if !entry.ObservedPair || ev.LeaseID == "" || ev.RunnerID <= 0 || ev.RunnerID != j.RunnerID || j.RunnerName != "local-ci-"+ev.LeaseID {
			continue
		}
		matched[ev.LeaseID] = true
		row := JobRecord{
			JobID: j.ID, RunID: j.RunID, Attempt: j.Attempt, URL: c.jobURL(j.RunID, j.ID),
			Workflow: j.Workflow, Name: j.Name, Device: ev.DeviceName, Arch: ev.Arch,
			CPUs: ev.CPUs, MemoryMiB: ev.MemoryMiB,
			RetryStatus: entry.Retry.Status, RetryDetail: entry.Retry.Detail,
			Status: j.Status, Conclusion: j.Conclusion, DeletedAt: timestamp(ev.VMDeletedAt),
			CreatedAt: timestamp(j.CreatedAt), StartedAt: timestamp(j.StartedAt), CompletedAt: timestamp(j.CompletedAt),
			PrepSeconds: intervalSeconds(ev.AcceptedAt, ev.RunnerStartingAt),
		}
		if j.Status == "in_progress" || j.Status == "completed" {
			row.QueueSeconds = intervalSeconds(j.CreatedAt, j.StartedAt)
		}
		if j.Status == "completed" {
			row.RunSeconds = intervalSeconds(j.StartedAt, j.CompletedAt)
			row.CleanupSeconds = intervalSeconds(j.CompletedAt, ev.VMDeletedAt)
			if c.settings.AutoRetryRunnerLoss && j.Attempt == 1 && j.Conclusion == "failure" && row.RetryStatus == "" &&
				entry.Retry.LostAt.IsZero() && ev.RunnerInterruptedAt.IsZero() {
				row.RetryStatus, row.RetryDetail = "no_loss", "未记录设备中断，保留本次失败结果。"
			}
		}
		if j.Status == "completed" && !j.StartedAt.IsZero() && !j.CompletedAt.IsZero() {
			key := executionIdentity{j.RunID, j.RunnerID, j.Name, j.StartedAt.UnixNano(), j.CompletedAt.UnixNano()}
			if i, ok := seen[key]; ok {
				if earlierExecution(row.Attempt, row.JobID, r.Jobs[i].Attempt, r.Jobs[i].JobID) {
					r.Jobs[i] = row
				}
				continue
			}
			seen[key] = len(r.Jobs)
		}
		if j.Status == "completed" && ev.VMDeletedAt.IsZero() && j.CompletedAt.After(window) && now.Sub(j.CompletedAt) > 10*time.Minute {
			delayedCleanup++
		}
		r.Jobs = append(r.Jobs, row)
	}
	h.mu.Unlock()
	for _, ev := range receipts {
		if !matched[ev.LeaseID] {
			r.Unmatched++
		}
	}
	sort.Slice(r.Jobs, func(i, j int) bool { return r.Jobs[i].JobID > r.Jobs[j].JobID })
	r.Savings = estimateSavings(r.Jobs, now)
	r.Savings.HistoryAtLimit = verifiedEntries >= maxTrackedJobs
	r.Insights = analyzeJobs(r.Jobs, r.Savings.WindowStart, r.Savings.WindowEnd)
	samples, synced, partial, failed := c.hostedSamples()
	r.Dashboard = buildDashboard(r.Jobs, samples, now, synced, partial || r.Savings.HistoryAtLimit || historyError || r.Conflicts > 0, failed)
	if historyError || r.Conflicts > 0 {
		r.Dashboard.Health = append(r.Dashboard.Health, HealthIssue{"history", max(1, r.Conflicts)})
	}
	if delayedCleanup > 0 {
		r.Dashboard.Health = append(r.Dashboard.Health, HealthIssue{"cleanup", delayedCleanup})
	}
	r.Dashboard.ObserveGitHub(syncError)
	return r
}
