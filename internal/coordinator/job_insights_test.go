package coordinator

import (
	"fmt"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/deviceapi"
)

func TestJobReportTimingMediansAndRunningEstimate(t *testing.T) {
	f, c := newFixture(t)
	now := f.now.UTC()
	var jobs []githubWorkflowJob
	var receipts []deviceapi.LeaseEvidence
	add := func(name, arch string, wait, setup, duration time.Duration) {
		id := int64(len(jobs) + 1)
		lease := fmt.Sprintf("%032x", id)
		completed := now.Add(-time.Hour)
		started := completed.Add(-duration)
		jobs = append(jobs, githubWorkflowJob{
			ID: id, RunID: id, Attempt: 1, Workflow: "CI", Name: name, Status: "completed", Conclusion: "success",
			StartedAt: started, CreatedAt: started.Add(-wait), CompletedAt: completed,
			RunnerID: 100 + id, RunnerName: "local-ci-" + lease,
		})
		receipts = append(receipts, deviceapi.LeaseEvidence{
			LeaseID: lease, RunnerID: 100 + id, Repository: "owner/repo", Arch: arch,
			AcceptedAt: started.Add(-setup), RunnerStartingAt: started,
		})
	}
	for _, seconds := range []int{20, 10, 60, 1} {
		add("build", "arm64", time.Minute, 5*time.Second, time.Duration(seconds)*time.Second)
	}
	for _, seconds := range []int{45, 35, 300} {
		add("test", "x64", 20*time.Second, 12*time.Second, time.Duration(seconds)*time.Second)
	}
	// A failed job, different architecture and different workflow don't
	// change the build's (10 + 20) / 2 = 15s median.
	add("build", "arm64", time.Hour, time.Minute, 55*time.Second)
	jobs[7].Conclusion = "failure"
	add("build", "x64", time.Hour, time.Minute, 56*time.Second)
	add("build", "arm64", time.Hour, time.Minute, 50*time.Second)
	jobs[9].Workflow = "Release"
	add("build", "arm64", time.Hour, time.Minute, 80*time.Second)
	jobs[10].Status, jobs[10].Conclusion, jobs[10].StartedAt = "in_progress", "", now.Add(-8*time.Second)
	add("build", "x64", time.Hour, time.Minute, 80*time.Second)
	jobs[11].Status, jobs[11].Conclusion, jobs[11].StartedAt = "in_progress", "", now.Add(-8*time.Second)
	c.history.observe(jobs, nil, now)
	report := c.JobReport(receipts)
	a := report.Insights
	if a.MinimumSamples != 3 || a.LongestWait == nil || a.LongestRun == nil || a.LongestSetup == nil ||
		a.LongestWait.Name != "build" || a.LongestWait.MedianSeconds != 60 || a.LongestWait.Samples != 4 ||
		a.LongestRun.Name != "test" || a.LongestRun.MedianSeconds != 45 || a.LongestRun.Samples != 3 ||
		a.LongestSetup.Name != "test" || a.LongestSetup.MedianSeconds != 12 {
		t.Fatalf("unexpected bottlenecks: %+v", a)
	}
	unknown, running := report.Jobs[0], report.Jobs[1]
	if unknown.EstimateSamples != 1 || unknown.EstimatedRemainingSeconds != nil ||
		running.EstimateSamples != 4 || running.EstimatedRemainingSeconds == nil || *running.EstimatedRemainingSeconds != 7 {
		t.Fatalf("unexpected estimates: %+v, %+v", unknown, running)
	}
	f.now = now.Add(time.Minute)
	running = c.JobReport(nil).Jobs[1]
	if running.EstimatedRemainingSeconds == nil || *running.EstimatedRemainingSeconds != 0 || running.Status != "in_progress" {
		t.Fatalf("expected past median with job still running: %+v", running)
	}
	f.now = now.AddDate(0, 0, 30)
	r := c.JobReport(nil)
	if r.Insights.LongestRun != nil || r.Insights.LongestSetup != nil || r.Insights.LongestWait != nil ||
		r.Jobs[1].EstimateSamples != 0 || r.Jobs[1].EstimatedRemainingSeconds != nil {
		t.Fatal("expected no estimate or findings after samples expired")
	}
}

func TestRetryObservationNeedsUnambiguousConsecutiveAttempts(t *testing.T) {
	now := time.Now().UTC()
	failed := JobRecord{
		JobID: 1, RunID: 3, Attempt: 1, Workflow: "Build", Name: "tests", Arch: "arm64",
		Status: "completed", Conclusion: "failure",
		StartedAt: timestamp(now.Add(-time.Minute)), CompletedAt: timestamp(now.Add(-30 * time.Second)),
	}
	passed := failed
	passed.JobID, passed.Attempt, passed.Conclusion = 2, 2, "success"
	passed.StartedAt, passed.CompletedAt = timestamp(now.Add(-20*time.Second)), timestamp(now)
	recoveries := func(rows ...JobRecord) int {
		return analyzeJobs(rows, now.Add(-time.Hour), now).PassedOnRetry
	}
	if recoveries(passed, failed) != 1 || recoveries(failed, failed, passed) != 0 || recoveries(failed, passed, passed) != 0 {
		t.Fatal("ambiguous or missing retry attribution")
	}
	for _, change := range []func(*JobRecord){
		func(j *JobRecord) { j.Attempt++ },
		func(j *JobRecord) { j.Arch = "x64" },
		func(j *JobRecord) { j.RunID++ },
		func(j *JobRecord) { j.Workflow = "other" },
		func(j *JobRecord) { j.Conclusion = "failure" },
		func(j *JobRecord) { j.StartedAt = failed.StartedAt },
	} {
		other := passed
		change(&other)
		if recoveries(failed, other) != 0 {
			t.Fatalf("attributed unrelated success %+v", other)
		}
	}
}
