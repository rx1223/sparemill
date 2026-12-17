package coordinator

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/deviceapi"
)

func comparisonJob(now time.Time) githubWorkflowJob {
	return githubWorkflowJob{
		ID: 18, RunID: 12, Attempt: 1, Name: "tests (2)", Workflow: "Build",
		RunnerName: "GitHub Actions 56", RunnerID: 56, RunnerGroupName: "GitHub Actions",
		Labels: []string{"ubuntu-latest"}, Status: "completed", Conclusion: "success",
		CreatedAt: now.Add(-2 * time.Minute), StartedAt: now.Add(-time.Minute), CompletedAt: now,
	}
}

func seedComparison(c *Coordinator) {
	local := comparisonJob(c.clock())
	local.ID, local.RunID = 24, 14
	local.RunnerName, local.RunnerGroupName = "local-ci-"+historyLeaseID, "Default"
	local.Labels = []string{"sparemill"}
	c.history.observe([]githubWorkflowJob{local}, []deviceapi.LeaseEvidence{{LeaseID: historyLeaseID, RunnerID: local.RunnerID, DeviceName: "Desk", Arch: "arm64"}}, c.clock())
}

func TestHostedSampleRequiresStandardAssignment(t *testing.T) {
	job := comparisonJob(time.Now().UTC())
	if got, ok := hostedSample(job); !ok || got.Arch != "x64" || got.RunnerID != job.RunnerID || got.Route || got.Attempt != 1 {
		t.Fatal(got, ok)
	}
	for _, change := range []func(*githubWorkflowJob){
		func(j *githubWorkflowJob) { j.RunnerGroupName = "Default" },
		func(j *githubWorkflowJob) { j.RunnerID = 0 },
		func(j *githubWorkflowJob) { j.RunnerName = "local-ci-" + historyLeaseID },
		func(j *githubWorkflowJob) { j.Labels = []string{"ubuntu-latest", "self-hosted"} },
		func(j *githubWorkflowJob) { j.Labels = []string{"ubuntu-slim"} },
		func(j *githubWorkflowJob) { j.Labels = []string{"windows-latest"} },
		func(j *githubWorkflowJob) { j.Labels = []string{"ubuntu-24.04-16core"} },
		func(j *githubWorkflowJob) { j.Status = "in_progress" },
		func(j *githubWorkflowJob) { j.Conclusion = "skipped" },
		func(j *githubWorkflowJob) { j.StartedAt = j.CompletedAt },
		func(j *githubWorkflowJob) { j.Workflow = "" },
	} {
		j := job
		change(&j)
		if _, ok := hostedSample(j); ok {
			t.Errorf("incorrect hosted attribution: %+v", j)
		}
	}
	job.Labels = []string{"ubuntu-24.04-arm"}
	job.Name = "route / sparemill-route-v1-main-8-300"
	if got, ok := hostedSample(job); !ok || got.Arch != "arm64" || !got.Route {
		t.Fatal(got, ok)
	}
}

func TestHostedSamplePrivacyAndRateBackoff(t *testing.T) {
	f, c := newFixture(t)
	ctx := context.Background()
	count := 0
	c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		count++
		if strings.HasSuffix(r.URL.Path, "/actions/runs") {
			resp := queueReply(http.StatusTooManyRequests, nil)
			resp.Header.Set("Retry-After", "120")
			return resp, nil
		}
		return f.reply(r)
	})
	c.syncComparisons(ctx)
	if count != 0 {
		t.Fatal("queried before local evidence")
	}
	seedComparison(c)
	f.private = false
	c.syncComparisons(ctx)
	if count != 1 {
		t.Fatal("read actions for non-private repository")
	}
	if rows, at, partial, failed := c.hostedSamples(); len(rows) > 0 || !at.IsZero() || !partial || !failed {
		t.Fatal(rows, at, partial, failed)
	}
	f.private = true
	f.now = f.now.Add(hostedRefresh)
	c.syncComparisons(ctx)
	c.syncComparisons(ctx)
	if count != 3 || c.api.retryAfter.Before(time.Now().Add(90*time.Second)) {
		t.Fatal("ignored limited response", count)
	}
	f.now = f.now.Add(hostedRefresh)
	c.syncComparisons(ctx)
	if count != 3 {
		t.Fatal("ignored shared rate backoff", count)
	}
}

func TestHostedSampleAllAttemptsAndPersistence(t *testing.T) {
	f, c := newFixture(t)
	ctx := context.Background()
	seedComparison(c)
	old := comparisonJob(f.now)
	rerun := old
	rerun.ID, rerun.Attempt = 19, 2
	repeated := old
	repeated.Attempt = 2
	unrelated := old
	unrelated.ID, unrelated.RunID = 20, 100
	old.Workflow = "" // resolved from the run when jobs omit workflow_name
	attempt := int64(1)
	pages := 0
	api := transport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" {
			t.Fatal("unexpected write", r.Method)
		}
		q := r.URL.Query()
		switch strings.TrimPrefix(r.URL.Path, "/repos/owner/repo") {
		case "/actions/runs":
			if q.Get("status") != "completed" || !strings.Contains(q.Get("created"), "..") {
				t.Fatal(r.URL)
			}
			runs := []hostedRun{{ID: 12, Name: "Build", Attempt: attempt}, {ID: 13, Name: "Other", Attempt: 1}}
			return queueReply(200, map[string]any{"workflow_runs": runs}), nil
		case "/actions/runs/12/jobs":
			pages++
			if q.Get("filter") != "all" {
				t.Fatal("attempts missing", r.URL)
			}
			if q.Get("page") == "1" {
				first := make([]githubWorkflowJob, 100)
				first[0], first[1] = old, unrelated
				return queueReply(200, map[string]any{"jobs": first}), nil
			}
			jobs := []githubWorkflowJob{old}
			if attempt == 2 {
				jobs = append(jobs, repeated, rerun)
			}
			return queueReply(200, map[string]any{"jobs": jobs}), nil
		default:
			return f.reply(r)
		}
	})
	c.api.client.Transport = api
	c.syncComparisons(ctx)
	rows, at, partial, failed := c.hostedSamples()
	if pages != 2 || len(rows) != 1 || rows[0].JobID != 18 || rows[0].Workflow != "Build" || partial || failed || !at.Equal(f.now) {
		t.Fatal(rows, at, partial, failed, pages)
	}
	rows[0].Name = "modified"
	if again, _, _, _ := c.hostedSamples(); again[0].Name != old.Name {
		t.Fatal("sample mutated externally")
	}
	data, err := os.ReadFile(c.comparisons.path)
	if err != nil || strings.Contains(string(data), old.RunnerName) || strings.Contains(string(data), "controller-secret") {
		t.Fatal("unnecessary material persisted", err)
	}
	c = f.open()
	c.api.client.Transport = api
	c.syncComparisons(ctx)
	f.now = f.now.Add(hostedRefresh)
	c.syncComparisons(ctx)
	if pages != 2 {
		t.Fatal("redundant reads on restart", pages)
	}
	attempt = 2
	f.now = f.now.Add(hostedRefresh)
	c.syncComparisons(ctx)
	if rows, _, _, _ := c.hostedSamples(); pages != 4 || len(rows) != 2 || rows[0].Attempt != 2 || rows[1].Attempt != 1 {
		t.Fatal("incorrect retry attribution", rows, pages)
	}
	if r := c.JobReport(nil); len(r.Jobs) != 1 || r.Jobs[0].JobID != 24 || len(c.history.entries) != 1 {
		t.Fatal("comparison altered local history")
	}
	var alternate hostedJournal
	alternate.open(f.dir, "owner/other")
	if len(alternate.index.Samples) > 0 {
		t.Fatal("crossed repository boundaries")
	}
	f.now = f.now.AddDate(0, 0, 30)
	c.syncComparisons(ctx)
	if rows, _, _, _ := c.hostedSamples(); len(rows) != 0 {
		t.Fatal("stale data", rows)
	}
}

func TestHostedSampleBoundedScanAndLiveCapture(t *testing.T) {
	f, c := newFixture(t)
	seedComparison(c)
	ctx := context.Background()
	gets := 0
	c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		gets++
		switch path := strings.TrimPrefix(r.URL.Path, "/repos/owner/repo"); path {
		case "":
			return f.reply(r)
		case "/actions/runs":
			runs := make([]hostedRun, hostedPagesPerBatch+1)
			for i := range runs {
				runs[i] = hostedRun{int64(11 + i), 1, "Build"}
			}
			return queueReply(200, map[string]any{"workflow_runs": runs}), nil
		default:
			var id int64
			if _, err := fmt.Sscanf(path, "/actions/runs/%d/jobs", &id); err != nil {
				t.Fatal(err)
			}
			j := comparisonJob(f.now)
			j.RunID, j.ID = id, 100*id
			return queueReply(200, map[string]any{"jobs": []githubWorkflowJob{j}}), nil
		}
	})
	c.syncComparisons(ctx)
	if rows, at, partial, failed := c.hostedSamples(); gets != 1+hostedPagesPerBatch || len(rows) != hostedPagesPerBatch-1 || !partial || failed || !at.IsZero() {
		t.Fatal("bad progress", rows, at, partial, failed, gets)
	}
	f.now = f.now.Add(time.Minute)
	c.syncComparisons(ctx)
	rows, at, partial, failed := c.hostedSamples()
	if len(rows) != hostedPagesPerBatch+1 || partial || failed || !at.Equal(f.now) {
		t.Fatal(rows, at, partial, failed)
	}
	requests := gets
	j := comparisonJob(f.now)
	for i := 0; i < cap(c.comparisons.inbox)+2; i++ {
		c.observeJobPage(workflowRun{ID: j.RunID, Name: j.Workflow}, []githubWorkflowJob{j}, "arm64", "", nil, map[int64]bool{}, &demand{})
	}
	c.syncComparisons(ctx)
	if rows, _, _, _ := c.hostedSamples(); gets != requests || !slices.ContainsFunc(rows, func(s HostedSample) bool { return s.JobID == j.ID }) {
		t.Fatal("live page capture failed", gets, rows)
	}
}

func TestHostedSamplesReserveLiveQuota(t *testing.T) {
	f, c := newFixture(t)
	seedComparison(c)
	calls := 0
	c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Path != "/repos/owner/repo" {
			t.Fatalf("spent reserved quota on analytics: %s", r.URL)
		}
		resp, err := f.reply(r)
		resp.Header.Set("X-RateLimit-Remaining", "92")
		resp.Header.Set("X-RateLimit-Reset", fmt.Sprint(time.Now().Add(time.Hour).Unix()))
		return resp, err
	})
	c.syncComparisons(context.Background())
	if calls != 1 {
		t.Fatal("expected one private-repository read", calls)
	}
	if _, err := c.privateBranch(context.Background(), true); err != nil || calls != 2 {
		t.Fatal("quota reservation blocked a live read", err)
	}
}

func TestHostedSamplesRetentionAndInvalidJournal(t *testing.T) {
	f, c := newFixture(t)
	seedComparison(c)
	c.comparisons.cursor.retry = f.now.Add(time.Hour)
	var page []HostedSample
	base, ok := hostedSample(comparisonJob(f.now))
	if !ok {
		t.Fatal("missing fixture")
	}
	for i := 0; i < maxHostedSamples+3; i++ {
		row := base
		row.JobID = int64(i + 1)
		page = append(page, row)
	}
	c.comparisons.inbox <- page
	c.syncComparisons(context.Background())
	got, _, partial, failed := c.hostedSamples()
	if failed || !partial || len(got) != maxHostedSamples || got[len(got)-1].JobID != 4 {
		t.Fatal("unexpected retention", failed, partial, len(got))
	}
	file := c.comparisons.path
	if err := os.WriteFile(file, []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	c = f.open()
	c.comparisons.cursor.retry = f.now.Add(time.Hour)
	c.comparisons.inbox <- []HostedSample{base}
	c.syncComparisons(context.Background())
	if rows, _, _, failed := c.hostedSamples(); !failed || len(rows) != 1 {
		t.Fatal("missing degradation status", failed, rows)
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "broken" {
		t.Fatal("damaged journal overwritten", err)
	}
}

func TestHostedSamplesDoNotBlockLocalWork(t *testing.T) {
	_, c := newFixture(t)
	seedComparison(c)
	entered, stopped := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		close(entered)
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	go func() { defer close(stopped); c.maintainComparisons(ctx) }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("sampler did not start")
	}
	available := make(chan struct{})
	go func() {
		c.hostedSamples()
		c.JobReport(nil)
		c.privacyMu.Lock()
		c.privacyMu.Unlock()
		close(available)
	}()
	select {
	case <-available:
	case <-time.After(2 * time.Second):
		t.Fatal("network read blocked scheduling or reports")
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("sampler did not stop")
	}
}

func TestHostedSamplesRememberCappedRun(t *testing.T) {
	f, c := newFixture(t)
	seedComparison(c)
	pages := 0
	c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		switch strings.TrimPrefix(r.URL.Path, "/repos/owner/repo") {
		case "/actions/runs":
			return queueReply(200, map[string]any{"workflow_runs": []hostedRun{{12, 1, "Build"}}}), nil
		case "/actions/runs/12/jobs":
			pages++
			return queueReply(200, map[string]any{"jobs": make([]githubWorkflowJob, 100)}), nil
		default:
			return f.reply(r)
		}
	})
	for i := 0; i < 3; i++ {
		c.syncComparisons(context.Background())
		f.now = f.now.Add(time.Minute)
	}
	f.now = f.now.Add(hostedRefresh)
	c.syncComparisons(context.Background())
	if _, at, partial, failed := c.hostedSamples(); pages != 10 || !partial || failed || !at.Equal(f.now) {
		t.Fatal(pages, partial, failed, at)
	}
}
