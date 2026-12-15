package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func queueReply(status int, value any) *http.Response {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(data)))}
}

func TestDashboardAndClaimSharePagedQueue(t *testing.T) {
	f, c := newFixture(t)
	ctx := context.Background()
	created := f.now.UTC().Add(-2 * time.Minute)
	job := githubWorkflowJob{ID: 101, Name: "编译", Status: "queued", Labels: []string{"SPAREMILL-ARM64"}, CreatedAt: created}
	first := []githubWorkflowJob{job}
	for i := 0; i < 99; i++ {
		first = append(first, githubWorkflowJob{ID: int64(i + 500), Status: "queued", Labels: []string{"ubuntu-latest"}})
	}
	second := []githubWorkflowJob{
		job, // Page boundaries may move during a scan.
		{ID: 103, Name: "multiple labels", Status: "queued", Labels: []string{"self-hosted", "local-ci-arm64"}},
		{ID: 104, Name: "wrong label", Status: "queued", Labels: []string{"local-ci-darwin"}},
		{ID: 106, Status: "completed", Labels: []string{"local-ci-arm64"}},
	}
	pages := 0
	c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/repos/owner/repo/actions/runs":
			runs := []map[string]any{{
				"id": 82, "name": "Build", "event": "push", "head_branch": "main",
				"head_repository": map[string]string{"full_name": "owner/repo"},
			}}
			return queueReply(200, map[string]any{"workflow_runs": runs}), nil
		case "/repos/owner/repo/actions/runs/82/jobs":
			pages++
			if r.URL.Query().Get("page") == "1" {
				return queueReply(200, map[string]any{"jobs": first}), nil
			}
			return queueReply(200, map[string]any{"jobs": second}), nil
		default:
			return f.reply(r)
		}
	})
	firstView, err := c.Queue(ctx)
	if err != nil || len(firstView.Jobs) != 3 || len(firstView.Devices) != 0 ||
		firstView.DefaultBranch != "main" || !firstView.ObservedAt.Equal(f.now) || f.registrations != 0 || pages != 2 {
		t.Fatalf("first queue %#v scans=%d registrations=%d err=%v", firstView, pages, f.registrations, err)
	}
	for _, j := range firstView.Jobs {
		switch j.ID {
		case 101:
			if j.RunID != 82 || j.Name != "编译" || j.Workflow != "Build" || j.Arch != "arm64" || j.PolicyReason != "" ||
				!j.CreatedAt.Equal(created) || j.URL != "https://github.com/owner/repo/actions/runs/82/job/101" {
				t.Fatalf("bad job metadata: %+v", j)
			}
		case 103, 104:
			if j.PolicyReason == "" {
				t.Fatalf("missing unsupported label reason: %+v", j)
			}
		default:
			t.Fatalf("unexpected job: %+v", j)
		}
	}
	l, err := c.Claim(ctx, "host", 2, 4096, "arm64")
	if err != nil || l == nil || l.RunnerID != 1 {
		t.Fatalf("claim %v: %v", l, err)
	}
	secondView, err := c.Queue(ctx)
	if err != nil || pages != 2 || secondView.Devices["host"] != (LeaseState{Arch: "arm64", Occupied: 1}) {
		t.Fatalf("second queue %+v scans=%d err=%v", secondView, pages, err)
	}
	if extra, err := c.Claim(ctx, "second", 4, 4096, "arm64"); extra != nil || err != nil {
		t.Fatalf("dashboard duplicated demand: %v %v", extra, err)
	}
	f.now = f.now.Add(scanInterval + time.Second)
	second = append(second, githubWorkflowJob{ID: 107, Status: "in_progress", RunnerID: l.RunnerID})
	busyView, err := c.Queue(ctx)
	if err != nil || !busyView.Devices["host"].Busy || pages != 4 {
		t.Fatalf("busy lease %+v scans=%d err=%v", busyView, pages, err)
	}
}

func TestQueueFailsClosedAndRespectsRateLimit(t *testing.T) {
	f, c := newFixture(t)
	var scans int
	c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/actions/runs") {
			scans++
			resp := queueReply(429, map[string]string{"message": "back off"})
			resp.Header.Set("Retry-After", "90")
			return resp, nil
		}
		return f.reply(r)
	})
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if view, err := c.Queue(ctx); err == nil || !view.ObservedAt.IsZero() {
			t.Fatal("rate-limited scan appeared successful")
		}
	}
	f.now = f.now.Add(scanInterval + time.Second)
	if _, err := c.Queue(ctx); err == nil || scans != 1 || f.registrations != 0 {
		t.Fatalf("rate limit ignored: %v calls=%d", err, scans)
	}
}

func TestQueueStopsDisplayingPrivateDataAfterVisibilityChange(t *testing.T) {
	f, c := newFixture(t)
	ctx := context.Background()
	if _, err := c.Queue(ctx); err != nil {
		t.Fatal(err)
	}
	f.private = false
	if _, err := c.privateBranch(ctx, true); !errors.Is(err, errNotPrivate) {
		t.Fatal(err)
	}
	if view, err := c.Queue(ctx); !errors.Is(err, errNotPrivate) || !view.ObservedAt.IsZero() {
		t.Fatalf("cached scan leaked after private repo check: %+v %v", view, err)
	}
}

func TestForbiddenDispatchStillAllowsQueueReads(t *testing.T) {
	f, c := newFixture(t)
	c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.Method == "POST" {
			return queueReply(403, map[string]string{"message": "Resource not accessible by personal access token"}), nil
		}
		return f.reply(r)
	})
	ctx := context.Background()
	if err := c.api.request(ctx, "POST", "/actions/workflows/smoke.yml/dispatches", nil, nil); !errors.Is(err, apiStatus(403)) {
		t.Fatal(err)
	}
	if _, err := c.Queue(ctx); err != nil {
		t.Fatalf("permission error blocked read-only diagnostics: %v", err)
	}
}

func TestExcludedJobsAreDashboardOnlyAndNeverDemand(t *testing.T) {
	f, c := newFixture(t)
	f.includeTrusted = false
	excludedReads := 0
	c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/jobs") {
			excludedReads++
			var num int
			if _, err := fmt.Sscanf(r.URL.Path, "/repos/owner/repo/actions/runs/%d/jobs", &num); err != nil {
				t.Fatal(err)
			}
			return queueReply(200, map[string]any{"jobs": []githubWorkflowJob{
				{ID: int64(100 + num), Status: "queued", Name: "private build", Labels: []string{"local-ci-arm64"}},
				{ID: int64(200 + num), Status: "queued", Labels: []string{"ubuntu-latest"}},
			}}), nil
		}
		return f.reply(r)
	})
	ctx := context.Background()
	if l, err := c.Claim(ctx, "host", 4, 4096, "arm64"); err != nil || l != nil || excludedReads != 0 {
		t.Fatalf("claim read excluded workflows: %v %v", l, err)
	}
	q, err := c.Queue(ctx)
	if err != nil || len(q.Jobs) != 4 || excludedReads != 4 || q.Truncated || q.PolicyWarning != "" {
		t.Fatalf("unexpected queue %+v %v", q, err)
	}
	for _, j := range q.Jobs {
		if j.PolicyReason == "" || j.Branch == "" || j.Event == "" {
			t.Fatalf("missing reason %+v", j)
		}
		var want string
		switch j.RunID {
		case 1:
			want = "pull_request"
		case 2:
			want = "fork/repo"
		case 3:
			want = "feature"
		case 4:
			want = "pull_request_target"
		}
		if want == "" || !strings.Contains(j.PolicyReason, want) {
			t.Fatalf("incorrect reason %+v", j)
		}
	}
	if _, err = c.Queue(ctx); err != nil || excludedReads != 4 {
		t.Fatalf("repeated diagnostic scan %v", err)
	}
	if l, err := c.Claim(ctx, "host", 4, 4096, "arm64"); err != nil || l != nil || f.registrations != 0 || excludedReads != 4 {
		t.Fatalf("diagnostic created demand %v %v", l, err)
	}
}

func TestSlowPolicyQueryDoesNotBlockClaims(t *testing.T) {
	f, c := newFixture(t)
	started, release := make(chan struct{}), make(chan struct{})
	c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/runs/1/jobs") {
			close(started)
			<-release
		}
		return f.reply(r)
	})
	queued := make(chan error, 1)
	go func() { _, err := c.Queue(context.Background()); queued <- err }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("dashboard did not probe exclusion")
	}
	l, err := c.Claim(context.Background(), "host", 8, 8192, "arm64")
	close(release)
	if e := <-queued; e != nil {
		t.Fatal(e)
	}
	if err != nil || l == nil {
		t.Fatalf("diagnostic blocked scheduling: %v %v", l, err)
	}
}

func TestExcludedDiagnosticBudgetMarksTruncation(t *testing.T) {
	f, c := newFixture(t)
	reads := 0
	c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/actions/runs"):
			var runs []workflowRun
			for i := 0; i < policyPageBudget+1; i++ {
				runs = append(runs, workflowRun{ID: int64(i + 1), Event: "pull_request"})
			}
			return queueReply(200, map[string]any{"workflow_runs": runs}), nil
		case strings.HasSuffix(r.URL.Path, "/jobs"):
			reads++
			return queueReply(200, map[string]any{"jobs": []githubWorkflowJob{}}), nil
		default:
			return f.reply(r)
		}
	})
	q, err := c.Queue(context.Background())
	if err != nil || !q.Truncated || reads != policyPageBudget {
		t.Fatalf("budget: %+v reads %d err %v", q, reads, err)
	}
}

func TestArchitectureLabelCompatibility(t *testing.T) {
	for _, prefix := range []string{"sparemill-", "local-ci-"} {
		for _, want := range []string{"arm64", "x64"} {
			got, reason, match := queueLabels([]string{prefix + want})
			if got.Arch != want || got.Key != want || reason != "" || !match {
				t.Fatalf("label %s%s: got %+v, %q, %t", prefix, want, got, reason, match)
			}
		}
	}
}

func TestGenericAndSizedJobsGetOnlyTheirRequestedPool(t *testing.T) {
	f, c := newFixture(t)
	ctx := context.Background()
	labels := []string{"sparemill", "SPAREMILL-4CPU-8GIB", "sparemill-x64-1cpu-1gib", "local-ci-arm64"}
	var registrations [][]string
	api := transport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/repos/owner/repo/actions/runs/5/jobs":
			var jobs []githubWorkflowJob
			for i, label := range labels {
				jobs = append(jobs, githubWorkflowJob{ID: int64(i + 1), Labels: []string{label}, Status: "queued", CreatedAt: f.now.Add(time.Duration(i) * time.Minute)})
			}
			return queueReply(200, map[string]any{"jobs": jobs}), nil
		case "/repos/owner/repo/actions/runners/generate-jitconfig":
			var input struct{ Labels []string }
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Fatal(err)
			}
			registrations = append(registrations, input.Labels)
			return queueReply(201, map[string]any{"runner": map[string]int{"id": len(registrations)}, "encoded_jit_config": "test-config"}), nil
		default:
			return f.reply(r)
		}
	})
	c.api.client.Transport = api
	snapshot, err := c.Queue(ctx)
	if err != nil || len(snapshot.Jobs) != 4 {
		t.Fatal(snapshot, err)
	}
	for _, job := range snapshot.Jobs[:2] {
		if job.Arch != "" || !strings.Contains(job.PolicyReason, "默认架构") {
			t.Fatalf("pending default: %+v", job)
		}
	}
	claim := func(host, arch string, cpus, memory, wantCPU, wantMemory int, wantLabels string) {
		t.Helper()
		n := len(registrations)
		l, err := c.Claim(ctx, host, cpus, memory, arch)
		if err != nil {
			t.Fatal(err)
		}
		if wantLabels == "" {
			if l != nil || len(registrations) != n {
				t.Fatal("unexpected registration", host)
			}
			return
		}
		if l == nil || len(registrations) != n+1 || strings.Join(registrations[n], ",") != wantLabels || l.CPUs != wantCPU || l.MemoryMiB != wantMemory || l.RunnerSHA256 != runnerHashes[arch] {
			t.Fatalf("%s: bad lease or labels: %v, %v", host, l, registrations)
		}
	}
	// Explicit smaller requests work below the repository's standard VM size.
	claim("intel", "x64", 1, 1024, 1, 1024, "sparemill-x64-1cpu-1gib")
	claim("intel2", "x64", 64, 64000, 0, 0, "")
	c.SetDefaultArch("arm64")
	snapshot, err = c.Queue(ctx)
	if err != nil || snapshot.Jobs[1].Arch != "arm64" || snapshot.Jobs[1].CPUs != 4 || snapshot.Jobs[1].MemoryMiB != 8192 || snapshot.Jobs[1].PolicyReason != "" {
		t.Fatalf("sized job missing new default: %+v, %v", snapshot.Jobs, err)
	}
	claim("generic", "arm64", 2, 3072, 2, 3072, "sparemill")
	genericConfig := c.settings
	genericConfig.DefaultArch = "x64"
	if _, err := New(genericConfig, f.dir); err == nil {
		t.Fatal("active generic JIT changed architecture")
	}
	// A reboot must debit the already-created generic and sized-x64 permits only.
	c, err = New(c.settings, f.dir)
	if err != nil {
		t.Fatal(err)
	}
	c.api.client.Transport, c.clock = api, func() time.Time { return f.now }
	claim("legacy", "arm64", 3, 8192, 2, 3072, "sparemill-arm64,local-ci-arm64")
	claim("low-memory", "arm64", 12, 8191, 0, 0, "")
	claim("low-cpu", "arm64", 3, 8192, 0, 0, "")
	claim("different-arch", "x64", 16, 16384, 0, 0, "")
	claim("sized", "arm64", 12, 16384, 4, 8192, "sparemill-4cpu-8gib")
	claim("excess", "arm64", 12, 16384, 0, 0, "")
}
