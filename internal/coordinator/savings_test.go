package coordinator

import (
	"fmt"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/deviceapi"
)

func TestSavingsUsesVerifiedJobsOnceAcrossRestarts(t *testing.T) {
	f, c := newFixture(t)
	now := f.now.UTC()
	var jobs []githubWorkflowJob
	var receipts []deviceapi.LeaseEvidence
	add := func(arch, conclusion string, run time.Duration) {
		id := int64(len(jobs) + 1)
		lease := fmt.Sprintf("%032x", id)
		jobs = append(jobs, githubWorkflowJob{
			ID: id, RunID: 42, Attempt: id, Workflow: "Tests", Name: "unit", Status: "completed", Conclusion: conclusion,
			CreatedAt: now.Add(-time.Hour), StartedAt: now.Add(-run), CompletedAt: now,
			RunnerID: 100 + id, RunnerName: "local-ci-" + lease, Labels: []string{"sparemill"},
		})
		receipts = append(receipts, deviceapi.LeaseEvidence{
			LeaseID: lease, RunnerID: 100 + id, Repository: "owner/repo", Arch: arch,
			AcceptedAt: now.Add(-30 * time.Minute), RunnerStartingAt: now.Add(-10 * time.Minute),
		})
	}
	add("x64", "failure", time.Second)
	add("x64", "success", time.Second)
	add("arm64", "success", time.Minute)
	add("arm64", "success", time.Minute+time.Millisecond)
	add("arm64", "success", time.Minute)
	jobs[4].RunnerName = "GitHub Actions 1"
	add("x64", "success", time.Minute)
	receipts[5].Repository = "another/repo"
	add("x64", "success", time.Minute)
	receipts[6].RunnerID++
	add("x64", "success", time.Minute)
	other := jobs[7]
	other.RunnerID++

	// Observe the same jobs multiple times, including repeated receipt reads.
	c.history.observe(jobs, nil, now)
	c.history.observe(jobs, nil, now)
	c.history.observe([]githubWorkflowJob{other}, nil, now)
	r := c.JobReport(receipts)
	if len(r.Jobs) != 4 || r.Conflicts != 1 || r.Unmatched != 3 {
		t.Fatalf("unexpected source ledger: %d rows, %d conflicts, %d unmatched", len(r.Jobs), r.Conflicts, r.Unmatched)
	}
	s := r.Savings
	if s.Jobs != 4 || s.Excluded != 0 || s.Minutes != 5 || s.X64Minutes != 2 || s.ARM64Minutes != 3 ||
		s.EstimatedUSD != 0.027 || s.X64USDPerMinute != 0.006 || s.ARM64USDPerMinute != 0.005 {
		t.Fatalf("wrong job attribution, rounding or price: %+v", s)
	}
	if c.JobReport(receipts).Savings != s || f.open().JobReport(nil).Savings != s {
		t.Fatal("re-reading the receipt or restarting changed the estimate")
	}
}

func TestSavingsBoundariesAndExclusions(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	from := now.Add(-30 * 24 * time.Hour)
	base := JobRecord{
		Status: "completed", Conclusion: "success", Arch: "x64",
		StartedAt: timestamp(now.Add(-time.Minute)), CompletedAt: timestamp(now),
	}
	jobs := make([]JobRecord, maxTrackedJobs)
	for i := 0; i < 12; i++ {
		jobs[i] = base
	}
	jobs[1].StartedAt, jobs[1].CompletedAt = timestamp(from.Add(-time.Second)), timestamp(from)
	jobs[2].StartedAt, jobs[2].CompletedAt = timestamp(from.Add(-time.Second)), timestamp(from.Add(time.Second))
	jobs[3].Status = "in_progress"
	jobs[4].Arch = ""
	jobs[5].StartedAt = nil
	jobs[6].StartedAt = timestamp(now.Add(time.Minute))
	jobs[7].StartedAt = timestamp(now)
	jobs[8].CompletedAt = nil
	jobs[9].CompletedAt = timestamp(now.Add(time.Second))
	jobs[10].Conclusion = "skipped"
	jobs[11].Conclusion = ""
	s := estimateSavings(jobs, now)
	if s.WindowStart != from || s.WindowEnd != now || s.WindowDays != 30 || s.HistoryLimit != maxTrackedJobs || !s.HistoryAtLimit ||
		s.Jobs != 2 || s.Excluded != 8 || s.Minutes != 2 || s.EstimatedUSD != 0.012 {
		t.Fatalf("unexpected window or handling of incomplete jobs: %+v", s)
	}
}
