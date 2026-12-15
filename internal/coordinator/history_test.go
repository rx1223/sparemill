package coordinator

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/deviceapi"
)

const historyLeaseID = "e0000000000000000000000000000001"

func TestJobHistorySurvivesRestartAndRecoversFastJob(t *testing.T) {
	f, c := newFixture(t)
	queuedAt := f.now.UTC().Add(-3 * time.Minute)
	job := githubWorkflowJob{
		ID: 205, RunID: 5, Attempt: 2, Name: "Test", Status: "queued", Labels: []string{"local-ci-arm64"},
		CreatedAt: queuedAt, StartedAt: queuedAt.Add(-time.Minute), // provisional while queued
	}
	c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/actions/runs/5/jobs") {
			return queueReply(200, map[string]any{"jobs": []githubWorkflowJob{job}}), nil
		}
		return f.reply(r)
	})
	l, err := c.Claim(context.Background(), "device1", 4, 4096, "arm64")
	if err != nil || l == nil {
		t.Fatalf("claim: %+v, %v", l, err)
	}
	c = f.open() // before any GitHub observation of the actual executing runner
	accepted := f.now.UTC().Add(7 * time.Second)
	receipt := deviceapi.LeaseEvidence{
		LeaseID: l.ID, RunnerID: l.RunnerID, DeviceID: "device1", DeviceName: "Design Mac", Arch: "arm64",
		ClaimedAt: f.now.UTC(), AcceptedAt: accepted, RunnerStartingAt: accepted.Add(40 * time.Second),
	}
	if !c.history.entries[job.ID].Job.StartedAt.IsZero() {
		t.Fatal("queued job's provisional start was persisted")
	}
	started := accepted.Add(60 * time.Second)
	job.Status, job.Conclusion, job.RunnerID, job.RunnerName = "completed", "failure", l.RunnerID, "local-ci-"+l.ID
	job.Workflow, job.StartedAt, job.CompletedAt = "Build & Test", started, started.Add(3*time.Second)
	f.now = started.Add(10 * time.Second)
	c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" {
			t.Fatalf("unexpected mutation %s", r.Method)
		}
		if strings.HasSuffix(r.URL.Path, "/actions/jobs/205") {
			return queueReply(200, job), nil
		}
		return f.reply(r)
	})
	if err := c.reconcileJobs(context.Background(), []deviceapi.LeaseEvidence{receipt}); err != nil {
		t.Fatal(err)
	}
	report := c.JobReport([]deviceapi.LeaseEvidence{receipt})
	if len(report.Jobs) != 1 || report.Unmatched != 0 {
		t.Fatalf("missing ledger entry %#v", report)
	}
	j := report.Jobs[0]
	if j.JobID != 205 || j.Attempt != 2 || j.Workflow != "Build & Test" || j.Device != "Design Mac" || j.Conclusion != "failure" ||
		j.QueueSeconds == nil || *j.QueueSeconds != 247 || j.PrepSeconds == nil || *j.PrepSeconds != 40 ||
		j.RunSeconds == nil || *j.RunSeconds != 3 || j.DeletedAt != nil {
		t.Fatalf("incorrect job timings or identity: %+v", j)
	}
	stale := receipt
	receipt.VMDeletedAt = started.Add(8 * time.Second)
	c.JobReport([]deviceapi.LeaseEvidence{receipt})
	c.JobReport([]deviceapi.LeaseEvidence{stale}) // background snapshot captured before deletion
	c = f.open()
	c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		t.Fatalf("completed history issued unexpected request %s", r.URL)
		return nil, nil
	})
	if err := c.reconcileJobs(context.Background(), []deviceapi.LeaseEvidence{receipt}); err != nil {
		t.Fatal(err)
	}
	report = c.JobReport(nil) // even after the registry has evicted this lease
	if len(report.Jobs) != 1 || report.Jobs[0].DeletedAt == nil || !report.Jobs[0].DeletedAt.Equal(receipt.VMDeletedAt) {
		t.Fatalf("lost late VM deletion after restart: %+v", report)
	}
}

func TestJobHistoryBackfillsAllAttemptsWithActualDeviceAcrossPages(t *testing.T) {
	f, c := newFixture(t)
	now := f.now.UTC()
	ev := deviceapi.LeaseEvidence{LeaseID: historyLeaseID, DeviceName: "Device", RunnerID: 74,
		ClaimedAt: now.Add(-time.Minute), RunnerStartingAt: now.Add(-time.Second)}
	foreign := githubWorkflowJob{ID: 801, RunID: 5, Attempt: 2, Status: "completed",
		Labels: []string{"local-ci-arm64"}, RunnerID: ev.RunnerID + 1, RunnerName: "local-ci-" + ev.LeaseID}
	actual := foreign
	actual.ID, actual.RunnerID, actual.Attempt, actual.Conclusion = 800, ev.RunnerID, 1, "cancelled"
	firstPage := make([]githubWorkflowJob, 100)
	firstPage[0] = foreign
	pages := 0
	c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/actions/runs"):
			if r.URL.Query().Get("status") != "" || !strings.Contains(r.URL.Query().Get("created"), "..") {
				t.Fatalf("unbounded or non-historical query: %v", r.URL)
			}
			return queueReply(200, map[string]any{"workflow_runs": []workflowRun{{ID: 5, Name: "Build"}}}), nil
		case strings.HasSuffix(r.URL.Path, "/actions/runs/5/jobs"):
			pages++
			if r.URL.Query().Get("filter") != "all" {
				t.Fatalf("missed previous run attempts %v", r.URL)
			}
			if r.URL.Query().Get("page") == "1" {
				return queueReply(200, map[string]any{"jobs": firstPage}), nil
			}
			return queueReply(200, map[string]any{"jobs": []githubWorkflowJob{actual}}), nil
		default:
			return f.reply(r)
		}
	})
	if err := c.reconcileJobs(context.Background(), []deviceapi.LeaseEvidence{ev}); err != nil {
		t.Fatal(err)
	}
	report := c.JobReport(nil)
	if pages != 2 || len(report.Jobs) != 1 || len(c.history.entries) != 1 {
		t.Fatalf("wrong owner or pages %d %+v", pages, report)
	}
	j := report.Jobs[0]
	if j.JobID != 800 || j.Attempt != 1 || j.Workflow != "Build" || j.QueueSeconds != nil || j.PrepSeconds != nil ||
		j.RunSeconds != nil || j.DeletedAt != nil || j.Conclusion != "cancelled" {
		t.Fatalf("invented times or lost attempt: %+v", j)
	}
}

func TestJobHistoryPartialConflictingAndOutOfOrderObservations(t *testing.T) {
	f, c := newFixture(t)
	now := f.now.UTC()
	receipt := deviceapi.LeaseEvidence{LeaseID: historyLeaseID, RunnerID: 91, DeviceName: "Desk",
		ClaimedAt: now.Add(-time.Minute), AcceptedAt: now, RunnerStartingAt: now.Add(-time.Second)}
	receipts := []deviceapi.LeaseEvidence{receipt}
	job := githubWorkflowJob{ID: 710, RunID: 108, Status: "in_progress", RunnerName: "local-ci-" + historyLeaseID, StartedAt: now}
	observe := func() { c.history.observe([]githubWorkflowJob{job}, receipts, now) }
	observe()
	job.RunnerName, job.RunnerID = "", receipt.RunnerID
	observe()
	if r := c.JobReport(receipts); len(r.Jobs) != 0 || r.Unmatched != 1 {
		t.Fatalf("combined unconfirmed partial observations: %+v", r)
	}
	job.RunnerName = "local-ci-" + historyLeaseID
	observe()
	job.RunnerName, job.RunnerID, job.Status, job.Conclusion = "", 0, "completed", "success"
	job.CreatedAt, job.StartedAt, job.CompletedAt = now, time.Time{}, now
	observe()
	job.Status, job.Conclusion = "queued", ""
	observe()
	r := c.JobReport(receipts)
	if len(r.Jobs) != 1 || r.Jobs[0].Conclusion != "success" || r.Jobs[0].PrepSeconds != nil ||
		r.Jobs[0].RunSeconds == nil || *r.Jobs[0].RunSeconds != 0 || r.Jobs[0].QueueSeconds == nil || *r.Jobs[0].QueueSeconds != 0 {
		t.Fatalf("lost sparse terminal response or reported invalid timing: %+v", r)
	}
	job.RunnerID, job.RunnerName, job.Status = 92, "local-ci-"+historyLeaseID, "completed"
	observe()
	if r := c.JobReport(receipts); len(r.Jobs) != 0 || r.Unmatched != 1 || r.Conflicts != 1 {
		t.Fatalf("counted conflicting runner identity: %+v", r)
	}
}

func TestDifferentPartialIDsCannotBeReassigned(t *testing.T) {
	f, c := newFixture(t)
	ev := deviceapi.LeaseEvidence{LeaseID: historyLeaseID, RunnerID: 92}
	receipts := []deviceapi.LeaseEvidence{ev}
	job := githubWorkflowJob{ID: 300, RunID: 7, Labels: []string{"local-ci-x64"}, Status: "in_progress", RunnerID: 91}
	observe := func() { c.history.observe([]githubWorkflowJob{job}, receipts, f.now) }
	observe()
	job.RunnerID, job.RunnerName = 0, "local-ci-"+historyLeaseID
	observe()
	job.RunnerID = 92
	observe()
	if r := c.JobReport(receipts); len(r.Jobs) != 0 || r.Conflicts != 1 || r.Unmatched != 1 {
		t.Fatalf("attributed a conflicting runner ID across partial snapshots: %+v", r)
	}
}

func TestUnreadableJobHistoryPreservesFileAndKeepsScheduling(t *testing.T) {
	f, c := newFixture(t)
	damaged := []byte(`{"300":{"Job":{"ID":300}},"700":null,`)
	if err := os.WriteFile(c.history.path, damaged, 0600); err != nil {
		t.Fatal(err)
	}
	c = f.open()
	l, err := c.Claim(context.Background(), "device", 4, 4096, "arm64")
	if err != nil || l == nil {
		t.Fatalf("damaged optional history stopped scheduling: %v", err)
	}
	ev := deviceapi.LeaseEvidence{LeaseID: l.ID, RunnerID: l.RunnerID, DeviceName: "device"}
	c.history.observe([]githubWorkflowJob{{
		ID: 456, RunID: 7, RunnerID: l.RunnerID, RunnerName: "local-ci-" + l.ID, Status: "completed",
	}}, []deviceapi.LeaseEvidence{ev}, f.now)
	r := c.JobReport(nil)
	if !strings.Contains(r.Warning, "仅在内存") || len(r.Jobs) != 1 || r.Jobs[0].JobID != 456 {
		t.Fatalf("missing memory-only warning or partial damaged data read: %+v", r)
	}
	data, err := os.ReadFile(c.history.path)
	if err != nil || string(data) != string(damaged) {
		t.Fatalf("overwrote unreadable history: %q %v", data, err)
	}
}
