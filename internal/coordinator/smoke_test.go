package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const smokeLeaseForTest = "00112233445566778899aabbccddeeff"

type smokeFixture struct {
	attemptStatus            int
	runnerID                 int64
	omitSteps                bool
	c                        *Coordinator
	dir                      string
	now                      time.Time
	nonce                    string
	posts, gets, jobGets     int
	dispatchStatus           int
	lost, missing            bool
	jobStatus, jobConclusion string
	runnerName               string
	attemptFields            map[string]any
}

func newSmokeFixture(t *testing.T) (*smokeFixture, *SmokeTracker) {
	t.Helper()
	f := &smokeFixture{dir: t.TempDir(), now: time.Now(), dispatchStatus: 200, jobStatus: "in_progress", runnerName: "local-ci-" + smokeLeaseForTest, runnerID: 52}
	var err error
	f.c, err = New(Settings{Repository: "owner/repo", GitHubToken: "secret", CPUs: 2, MemoryMiB: 2048}, f.dir)
	if err != nil {
		t.Fatal(err)
	}
	f.c.clock = func() time.Time { return f.now }
	f.c.api.client.Transport = transport(func(req *http.Request) (*http.Response, error) {
		path := strings.TrimPrefix(req.URL.Path, "/repos/owner/repo")
		if req.Header.Get("X-GitHub-Api-Version") != "2022-11-28" {
			t.Fatal("wrong API version")
		}
		var v any
		code := 200
		switch path {
		case "":
			v = map[string]any{"private": true, "visibility": "private", "full_name": "owner/repo", "default_branch": "trunk"}
		case "/actions/workflows/smoke.yml":
			if f.missing {
				code = 404
			}
			v = map[string]any{"id": 7, "name": smokeWorkflowName, "path": smokeWorkflowPath, "state": "active"}
		case "/actions/workflows/7/dispatches":
			f.posts++
			var body struct {
				Ref     string
				Details bool `json:"return_run_details"`
				Inputs  map[string]string
			}
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if req.Method != "POST" || body.Ref != "trunk" || !body.Details || body.Inputs["pool"] != "local-ci-arm64" || body.Inputs["check_id"] == "" {
				t.Fatalf("bad dispatch: %+v", body)
			}
			f.nonce = body.Inputs["check_id"]
			if f.lost {
				return nil, errors.New("dropped response")
			}
			code = f.dispatchStatus
			v = map[string]int{"workflow_run_id": 351}
		case "/actions/workflows/7/runs":
			if req.URL.Query().Get("event") != "workflow_dispatch" || req.URL.Query().Get("branch") != "trunk" {
				t.Fatal("unscoped discovery")
			}
			v = map[string]any{"workflow_runs": []map[string]any{f.run(352, "collision"), f.run(351, f.nonce)}}
		case "/actions/runs/351/attempts/1":
			f.gets++
			if f.attemptStatus != 0 {
				return &http.Response{StatusCode: f.attemptStatus, Body: http.NoBody, Header: http.Header{}}, nil
			}
			run := f.run(351, f.nonce)
			for k, value := range f.attemptFields {
				run[k] = value
			}
			v = run
		case "/actions/runs/351/attempts/1/jobs":
			f.jobGets++
			steps := []SmokeStep{{Name: "Check the guest", Status: f.jobStatus, Conclusion: f.jobConclusion}, {Name: "Build and test a Python module", Status: f.jobStatus, Conclusion: f.jobConclusion}}
			if f.omitSteps {
				steps = nil
			}
			v = map[string]any{"jobs": []map[string]any{{"id": 10, "name": "smoke", "runner_id": f.runnerID, "runner_name": f.runnerName, "labels": []string{"local-ci-arm64"}, "status": f.jobStatus, "conclusion": f.jobConclusion, "started_at": f.now, "steps": steps}}}
		default:
			t.Fatal("unexpected " + req.Method + " " + path)
		}
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(string(data))), Header: http.Header{}}, nil
	})
	tracker, err := NewSmokeTracker(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	return f, tracker
}

func (f *smokeFixture) run(id int64, nonce string) map[string]any {
	return map[string]any{"id": id, "workflow_id": 7, "display_title": "SpareMill smoke " + nonce, "event": "workflow_dispatch", "head_branch": "trunk", "status": f.jobStatus, "conclusion": f.jobConclusion}
}
func TestSmokeDispatchReloadAndTrack(t *testing.T) {
	f, tr := newSmokeFixture(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := tr.Start(ctx, f.c, "local-ci-arm64")
			if err != nil || r.RunID != 351 {
				t.Errorf("start: %+v %v", r, err)
			}
		}()
	}
	wg.Wait()
	if f.posts != 1 {
		t.Fatal("dispatched more than once")
	}
	tr, err := NewSmokeTracker(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	r, err := tr.Refresh(ctx, f.c)
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != "in_progress" || r.RunnerID != 52 || r.LeaseID != smokeLeaseForTest || !strings.HasSuffix(r.JobURL, "/actions/runs/351/job/10") || r.Done() {
		t.Fatalf("tracking: %+v", r)
	}
	r.Steps = nil
	if len(tr.Current().Steps) != 2 {
		t.Fatal("lost GitHub steps")
	}
	if _, err = tr.Refresh(ctx, f.c); err != nil || f.gets != 1 {
		t.Fatal("unbounded polling")
	}
	f.now = f.now.Add(time.Minute)
	f.jobStatus = "completed"
	f.jobConclusion = "success"
	r, err = tr.Refresh(ctx, f.c)
	if err != nil || !r.Done() || r.Status != "completed" || r.JobConclusion != "success" {
		t.Fatalf("completion: %+v %v", r, err)
	}
	journal, err := os.ReadFile(filepath.Join(f.dir, "smoke-test.json"))
	if err != nil || strings.Contains(string(journal), "secret") {
		t.Fatal("invalid smoke journal")
	}
}
func TestLostDispatchResponseReconcilesExactRunWithoutSecondPost(t *testing.T) {
	f, tr := newSmokeFixture(t)
	f.lost = true
	r, err := tr.Start(context.Background(), f.c, "local-ci-arm64")
	if err != nil || r.Status != "unknown" {
		t.Fatalf("unexpected: %+v %v", r, err)
	}
	tr, err = NewSmokeTracker(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	r, err = tr.Start(context.Background(), f.c, "local-ci-arm64")
	if err != nil || r.RunID != 0 || f.posts != 1 {
		t.Fatal("redispatched uncertain job")
	}
	r, err = tr.Refresh(context.Background(), f.c)
	if err != nil || r.JobID != 10 || r.RunID != 351 || f.posts != 1 {
		t.Fatalf("correlation: %+v %v", r, err)
	}
}
func TestSmokeRefusesOtherRunnerEvidence(t *testing.T) {
	f, tr := newSmokeFixture(t)
	ctx := context.Background()
	f.runnerName = "another-runner"
	if _, err := tr.Start(ctx, f.c, "local-ci-arm64"); err != nil {
		t.Fatal(err)
	}
	r, err := tr.Refresh(ctx, f.c)
	if err != nil || r.Done() || r.JobID != 10 || r.LeaseID != "" {
		t.Fatalf("bad evidence: %+v %v", r, err)
	}
}
func TestSmokeDispatchErrorsActionableAndRetryable(t *testing.T) {
	f, tr := newSmokeFixture(t)
	ctx := context.Background()
	if _, err := tr.Start(ctx, f.c, "ubuntu-latest"); err == nil {
		t.Fatal("external pool accepted")
	}
	f.missing = true
	if _, err := tr.Start(ctx, f.c, "local-ci-arm64"); err == nil || !strings.Contains(err.Error(), smokeWorkflowPath) || f.posts != 0 {
		t.Fatal("missing template not explained")
	}
	f.missing = false
	f.dispatchStatus = 403
	if r, err := tr.Start(ctx, f.c, "local-ci-arm64"); err == nil || !r.Done() || !strings.Contains(r.Error, "Actions") {
		t.Fatalf("permission failure %+v %v", r, err)
	}
	f.dispatchStatus = 200
	f.now = f.now.Add(2 * time.Minute)
	if r, err := tr.Start(ctx, f.c, "local-ci-arm64"); err != nil || r.RunID != 351 || f.posts != 2 {
		t.Fatalf("retry: %+v %v", r, err)
	}
}

func TestUnknownDispatchTimesOutWithoutRedispatch(t *testing.T) {
	f, tr := newSmokeFixture(t)
	f.lost = true
	if _, err := tr.Start(context.Background(), f.c, "local-ci-arm64"); err != nil {
		t.Fatal(err)
	}
	// Simulate restart after a dispatch response was lost and the GitHub connection broke.
	tr, err := NewSmokeTracker(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	f.c.api.client.Transport = transport(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection lost")
	})
	f.now = f.now.Add(16 * time.Minute)
	r, err := tr.Refresh(context.Background(), f.c)
	if err != nil || r.Status != "failed" || !strings.Contains(r.Error, "跟踪时限") || f.posts != 1 {
		t.Fatalf("unexpected timeout state: %+v %v", r, err)
	}
}

func TestSmokeRetainsObservedRunnerOnlyWithCompatibleFinalEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, runner string
		id           int64
		omit         bool
		status       string
	}{
		{"missing registration", "", 0, false, "completed"},
		{"conflicting registration", "local-ci-ffffffffffffffffffffffffffffffff", 98, false, "failed"},
		{"wrong runner ID only", "", 58, false, "failed"},
		{"test steps missing", "", 0, true, "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, tr := newSmokeFixture(t)
			ctx := context.Background()
			if _, err := tr.Start(ctx, f.c, "local-ci-arm64"); err != nil {
				t.Fatal(err)
			}
			if r, err := tr.Refresh(ctx, f.c); err != nil || r.LeaseID != smokeLeaseForTest {
				t.Fatalf("%+v %v", r, err)
			}
			f.now = f.now.Add(time.Minute)
			f.runnerName, f.runnerID, f.omitSteps = tc.runner, tc.id, tc.omit
			f.jobStatus, f.jobConclusion = "completed", "success"
			r, err := tr.Refresh(ctx, f.c)
			if err != nil || r.Status != tc.status || (tc.status == "completed" && (r.LeaseID != smokeLeaseForTest || r.RunnerID != 52)) {
				t.Fatalf("%+v %v", r, err)
			}
		})
	}
}

func TestSmokeWaitsForExactAttemptIdentity(t *testing.T) {
	for _, tc := range []struct {
		name   string
		fields map[string]any
	}{
		{"default title", map[string]any{"display_title": smokeWorkflowName}},
		{"fallback run name", map[string]any{"display_title": "Local CI smoke 351"}},
		{"another nonce", map[string]any{"display_title": "Local CI smoke another-check"}},
		{"incomplete identity", map[string]any{"id": nil, "workflow_id": nil, "head_branch": "", "event": ""}},
		{"inconsistent metadata", map[string]any{"workflow_id": 82, "head_branch": "other", "event": "push"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, tr := newSmokeFixture(t)
			ctx := context.Background()
			if _, err := tr.Start(ctx, f.c, "local-ci-arm64"); err != nil {
				t.Fatal(err)
			}
			f.attemptFields = tc.fields
			r, err := tr.Refresh(ctx, f.c)
			if err != nil || r.Done() || r.JobID != 0 || r.LeaseID != "" || f.jobGets != 0 {
				t.Fatalf("unexpected evidence before identity matched: %+v, job reads %d, err %v", r, f.jobGets, err)
			}
			f.now = f.now.Add(12 * time.Second)
			f.attemptFields = nil
			r, err = tr.Refresh(ctx, f.c)
			if err != nil || r.Status != "in_progress" || r.JobID != 10 || r.LeaseID != smokeLeaseForTest || f.jobGets != 1 || f.posts != 1 {
				t.Fatalf("verified identity did not resume: %+v, job reads %d, dispatches %d, err %v", r, f.jobGets, f.posts, err)
			}
		})
	}
}

func TestSmokeAttemptIdentityMismatchFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name        string
		fields      map[string]any
		jobObserved bool
		at          time.Duration
	}{
		{"another run immediately", map[string]any{"id": 352}, false, 0},
		{"unresolved at deadline", map[string]any{"display_title": "Local CI smoke another-check"}, false, 90 * time.Second},
		{"incomplete at deadline", map[string]any{"id": nil, "workflow_id": nil}, false, 90 * time.Second},
		{"identity changed after job read", map[string]any{"display_title": smokeWorkflowName}, true, 10 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, tr := newSmokeFixture(t)
			ctx := context.Background()
			if _, err := tr.Start(ctx, f.c, "local-ci-arm64"); err != nil {
				t.Fatal(err)
			}
			if tc.jobObserved {
				if r, err := tr.Refresh(ctx, f.c); err != nil || r.JobID != 10 {
					t.Fatalf("failed to establish job: %+v %v", r, err)
				}
			}
			reads := f.jobGets
			f.attemptFields = tc.fields
			if tc.at == 90*time.Second {
				if r, err := tr.Refresh(ctx, f.c); err != nil || r.Done() || f.jobGets != reads {
					t.Fatalf("expected to wait for reconciliation: %+v %v", r, err)
				}
			}
			f.now = f.now.Add(tc.at)
			r, err := tr.Refresh(ctx, f.c)
			if err != nil || r.Status != "failed" || f.jobGets != reads || f.posts != 1 {
				t.Fatalf("unverified attempt: %+v, job reads %d, dispatches %d, err %v", r, f.jobGets, f.posts, err)
			}
		})
	}
}

func TestSmokeAttemptUnavailableAtFirstPoll(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusNoContent} {
		f, tr := newSmokeFixture(t)
		ctx := context.Background()
		if _, err := tr.Start(ctx, f.c, "local-ci-arm64"); err != nil {
			t.Fatal(err)
		}
		f.attemptStatus = status
		r, err := tr.Refresh(ctx, f.c)
		if err != nil || r.Done() || f.jobGets != 0 {
			t.Fatalf("HTTP %d on first poll: %+v, err %v", status, r, err)
		}
		f.now = f.now.Add(90 * time.Second)
		r, err = tr.Refresh(ctx, f.c)
		if err != nil || r.Status != "failed" || f.jobGets != 0 || f.posts != 1 {
			t.Fatalf("HTTP %d after deadline: %+v, err %v", status, r, err)
		}
	}
}

func TestWorkflowSetupChecksMetadataWithoutDispatching(t *testing.T) {
	for _, tc := range []struct {
		name, path, state string
		code              int
		want              string
	}{
		{smokeWorkflowName, smokeWorkflowPath, "active", 200, "ready"},
		{"Local CI smoke test", smokeWorkflowPath, "active", 200, "ready"},
		{smokeWorkflowName, smokeWorkflowPath, "disabled_manually", 200, "disabled"},
		{"Unrelated", smokeWorkflowPath, "active", 200, "different"},
		{"", "", "", 404, "missing"},
		{"", "", "", 403, ""},
	} {
		f, _ := newSmokeFixture(t)
		f.c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			if r.Method != "GET" {
				t.Fatalf("unexpected mutation %v", r.Method)
			}
			switch r.URL.Path {
			case "/repos/owner/repo":
				return queueReply(200, map[string]any{"private": true, "visibility": "private", "full_name": "owner/repo", "default_branch": "trunk"}), nil
			case "/repos/owner/repo/actions/workflows/smoke.yml":
				return queueReply(tc.code, map[string]any{"id": 7, "name": tc.name, "path": tc.path, "state": tc.state}), nil
			}
			t.Fatalf("unexpected path %s", r.URL.Path)
			return nil, nil
		})
		got, err := f.c.SmokeWorkflow(context.Background())
		if got.Status != tc.want || got.Repository != "owner/repo" || got.Branch != "trunk" || (err != nil) != (tc.code == 403) {
			t.Fatalf("workflow setup: %+v, %v", got, err)
		}
	}
}
