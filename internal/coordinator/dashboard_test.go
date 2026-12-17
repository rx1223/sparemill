package coordinator

import (
	"fmt"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/protocol"
)

func TestDashboardUsesTheSameShardAndDeduplicatesCopiedResults(t *testing.T) {
	now := time.Date(2026, 5, 6, 12, 0, 0, 0, time.Local)
	job := func(id int64, name string, seconds int) JobRecord {
		return JobRecord{JobID: id, RunID: 1, Attempt: 1, Workflow: "Build", Name: name, Status: "completed", Conclusion: "success", CreatedAt: timestamp(now.Add(-10 * time.Minute)), StartedAt: timestamp(now.Add(-9 * time.Minute)), CompletedAt: timestamp(now.Add(-9*time.Minute + time.Duration(seconds)*time.Second))}
	}
	a, b := job(10, "suite (1/8)", 100), job(11, "suite (2/8)", 200)
	fail := job(12, "suite (3/8)", 1)
	fail.Conclusion = "failure"
	all := []JobRecord{a, b, fail}
	hosted := func(id, run int64, name string, seconds int) HostedSample {
		j := job(id, name, seconds)
		return HostedSample{JobID: id, RunID: run, RunnerID: id + 500, Attempt: 1, Workflow: j.Workflow, Name: name, CreatedAt: *j.CreatedAt, StartedAt: *j.StartedAt, CompletedAt: *j.CompletedAt, Conclusion: "success", Arch: "x64"}
	}
	route := hosted(14, 1, "route", 121)
	route.Route = true
	carry := route
	carry.JobID = 22
	carry.Attempt = 2
	sibling := hosted(15, 1, "suite (4/8)", 85)
	retry := hosted(16, 1, fail.Name, 89)
	retry.Attempt = 2
	retry.StartedAt = now.Add(-120 * time.Second)
	retry.CompletedAt = now.Add(-31 * time.Second)
	ref := hosted(17, 2, a.Name, 60)
	ref2 := hosted(18, 1, a.Name, 140)
	ref3 := hosted(19, 2, b.Name, 200)
	ref3.Arch = "arm64"
	unrelated := hosted(20, 1, "security checks", 150)
	otherWorkflow := ref
	otherWorkflow.JobID, otherWorkflow.Workflow = 21, "Release"
	copiedRetry := retry
	copiedRetry.JobID, copiedRetry.Attempt = 23, 3
	samples := []HostedSample{carry, route, sibling, copiedRetry, retry, retry, ref, ref2, ref3, unrelated, otherWorkflow}
	d := buildDashboard(all, samples, now, now, false, false)
	if d.LocalJobs != 3 || d.HostedJobs != 5 || d.TodayHosted != 5 || d.TodayLocal != 3 || *d.LocalPercent != 37.5 ||
		d.HostedAfterFailure != 1 || d.ComparableLocal != 2 || d.ComparableHosted != 3 || len(d.Comparisons) != 2 {
		t.Fatalf("bad populations: %+v", d)
	}
	if d.RouteJobs != 1 || d.RouteMinutes != 3 || d.MatchedMinutes != 6 || *d.EstimatedUSD != .032 || *d.RouteUSD != .018 || *d.NetUSD != .014 ||
		d.HostedMinutes != 12 || *d.HostedMinutesUSD != .068 {
		t.Fatalf("bad cost or rounding: %+v", d)
	}
	if *d.Local.Run.P50 != 150 || *d.Local.Run.P95 != 200 || *d.WeightedRunChange != 0 || *d.WeightedTotalChange != 0 ||
		d.Local.Cleanup.Samples != 0 || d.Local.Setup.P50 != nil || *d.Local.Total.P50 != 210 {
		t.Fatalf("bad timing: %+v", d)
	}
	// A cloud-only run belongs to the month, not the routed comparison.
	r := d.Routed
	if r == nil || r.Routed != nil || r.HostedJobs != 3 || r.ComparableLocal != 1 || *r.NetUSD != 0 || r.HostedAfterFailure != 1 {
		t.Fatalf("invalid route subset: %+v", r)
	}
	// A second workflow had a local execution before adopting route, then
	// ran exclusively on GitHub. Both its overhead and siblings still count.
	older := job(30, "publish", 100)
	older.Workflow, older.RunID = "Publish", 3
	fee, fallback := hosted(31, 4, "route", 61), hosted(32, 4, older.Name, 95)
	fee.Workflow, fee.Route, fallback.Workflow = older.Workflow, true, older.Workflow
	r = buildDashboard(append(all, older), append(samples, fee, fallback), now, now, false, false).Routed
	if r == nil || r.RouteMinutes != 5 || r.HostedJobs != 4 || r.LocalJobs != 3 || *r.NetUSD != -.012 {
		t.Fatalf("missing hosted-only workflow: %+v", r)
	}
}

func TestDashboardMissingDataIsNotFreeOrInstant(t *testing.T) {
	now := time.Now()
	j := JobRecord{JobID: 51, RunID: 12, Workflow: "W", Name: "J", Status: "completed", Conclusion: "success", StartedAt: timestamp(now.Add(-time.Second)), CompletedAt: timestamp(now)}
	d := buildDashboard([]JobRecord{j}, nil, now, time.Time{}, true, true)
	if d.NetUSD != nil || d.LocalPercent != nil || d.LocalJobs != 1 || d.Local.Run.P50 != nil || !d.Partial || !d.SyncFailed || len(d.Health) != 1 {
		t.Fatal(d)
	}
	ref := HostedSample{RunID: 12, JobID: 52, RunnerID: 57, Workflow: "W", Name: "J", Arch: "x64", Conclusion: "success", StartedAt: *j.StartedAt, CompletedAt: now}
	overhead := ref
	overhead.JobID, overhead.Name, overhead.Route = 53, "route", true
	overhead.StartedAt = now.Add(-61 * time.Second)
	expired := ref
	expired.JobID, expired.StartedAt, expired.CompletedAt = 54, now.UTC().AddDate(0, 0, -31), now.UTC().AddDate(0, 0, -30)
	d = buildDashboard([]JobRecord{j}, []HostedSample{ref, overhead, expired}, now, now, false, false)
	if d.HostedJobs != 1 || *d.NetUSD != -.006 || d.Local.Total.P50 != nil || d.WeightedTotalChange != nil || *d.Local.Run.P50 != 1 {
		t.Fatal(d)
	}
}

func TestPoolMetricsAndHealthKeepCapacityAndUsageSeparate(t *testing.T) {
	f, c := newFixture(t)
	now := f.now
	c.state.Reservations = map[string]reservation{"r": {Device: "online", Expires: now.Add(time.Minute), RunnerID: 71}}
	alloc := map[string]PoolUsage{}
	c.AddAllocations(alloc, []deviceapi.LeaseEvidence{
		{DeviceID: "online", LeaseID: "r", RunnerID: 71, CPUs: 2, MemoryMiB: 2048, Repository: c.settings.Repository},
		{DeviceID: "online", LeaseID: "r", RunnerID: 71, CPUs: 5, MemoryMiB: 8192, Repository: "other/repo"},
		{DeviceID: "online", LeaseID: "retired", RunnerID: 73, CPUs: 5, MemoryMiB: 8192, Repository: c.settings.Repository},
	})
	var d Dashboard
	d.SetPool([]deviceapi.DeviceSnapshot{
		{ID: "online", State: "available", LastSeen: now, CapacityKnown: true, CPUs: 1, MemoryMiB: 1024, Sharing: &protocol.Sharing{MaxCPUs: 6, MaxMemoryMiB: 8192}},
		{ID: "paused", State: "paused", LastSeen: now},
		{ID: "disk", State: "waiting_for_disk", LastSeen: now},
		{ID: "stale", State: "unknown", CPUs: 7},
	}, alloc, now)
	if p := d.Pool; p.Online != 3 || p.Devices != 4 || p.Reporting != 1 || p.FreeCPUs != 1 || p.FreeMemoryMiB != 1024 || p.MaxCPUs != 6 || p.UsedCPUs != 2 || p.UsedMemoryMiB != 2048 {
		t.Fatal(p)
	}
	d.ObserveGitHub(fmt.Errorf("%w: %w", errRateLimited, apiStatus(403)))
	d.ObserveGitHub(apiStatus(401))
	d.ObserveGitHub(apiStatus(401))
	if len(d.Health) != 4 || d.Health[0].Code != "disk" || d.Health[1].Code != "offline" || d.Health[2].Code != "github_sync" || d.Health[3].Code != "github_auth" {
		t.Fatal(d.Health)
	}
}

func TestDashboardKeepsVerifiedExecutionAndCleanupOnce(t *testing.T) {
	f, c := newFixture(t)
	now := f.now
	ev := deviceapi.LeaseEvidence{Repository: c.settings.Repository, DeviceID: "d", LeaseID: historyLeaseID, RunnerID: 15, Arch: "arm64", AcceptedAt: now.Add(-150 * time.Second), RunnerStartingAt: now.Add(-132 * time.Second)}
	j := githubWorkflowJob{ID: 21, RunID: 5, Attempt: 1, RunnerID: 15, RunnerName: "local-ci-" + historyLeaseID, CreatedAt: now.Add(-time.Hour), StartedAt: now.Add(-120 * time.Second), CompletedAt: now.Add(-60 * time.Second), Status: "completed", Conclusion: "success", Workflow: "w", Name: "test"}
	copied := j
	copied.ID, copied.Attempt = 22, 2
	c.history.observe([]githubWorkflowJob{copied, j}, []deviceapi.LeaseEvidence{ev}, now)
	f.now = now.Add(11 * time.Minute)
	before := c.JobReport(nil)
	if len(before.Jobs) != 1 || before.Savings.Jobs != 1 || before.Jobs[0].JobID != 21 || before.Dashboard.LocalJobs != 1 || before.Jobs[0].CleanupSeconds != nil || len(before.Dashboard.Health) != 1 || before.Dashboard.Health[0] != (HealthIssue{"cleanup", 1}) {
		t.Fatal(before)
	}
	ev.VMDeletedAt = j.CompletedAt.Add(7 * time.Second)
	r := c.JobReport([]deviceapi.LeaseEvidence{ev})
	if *r.Jobs[0].CleanupSeconds != 7 || *r.Dashboard.Local.Cleanup.P95 != 7 || *r.Dashboard.Local.Setup.P50 != 18 || len(r.Dashboard.Health) != 0 {
		t.Fatal(r)
	}
	for i := int64(1); i <= maxTrackedJobs; i++ {
		c.history.entries[i] = c.history.entries[j.ID]
	}
	if report := c.JobReport(nil); !report.Savings.HistoryAtLimit || len(report.Jobs) != 1 {
		t.Fatal("deduplication hid a full local journal")
	}
}
