package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/store"
)

type outageFixture struct {
	t                                                  *testing.T
	dir                                                string
	c                                                  *Coordinator
	clock                                              time.Time
	started                                            time.Time
	enabled                                            bool
	jobStatus, jobResult, stepResult, runResult, event string
	jobAttempt, runAttempt                             int64
	dropResponse                                       bool
	posts                                              int
	slots                                              []deviceapi.DeviceSnapshot
	ev                                                 deviceapi.LeaseEvidence
	steps                                              []retryStep
	checkURL                                           string
	checkResponse                                      any
	checkStatus                                        int
	runStatus                                          string
	replacementJobs                                    []githubWorkflowJob
	postStatus                                         int
	unavailableJobReads, deletions                     int
	label                                              string
}

func newOutage(t *testing.T, enabled bool) *outageFixture {
	t.Helper()
	f := newOutageAPI(t, enabled)
	f.ev = deviceapi.LeaseEvidence{LeaseID: historyLeaseID, RunnerID: 16, DeviceID: "first", DeviceName: "First", Arch: "arm64", ClaimedAt: f.clock.Add(-time.Minute), RunnerStartingAt: f.clock.Add(-time.Second)}
	f.c.history.observe([]githubWorkflowJob{f.job()}, []deviceapi.LeaseEvidence{f.ev}, f.clock)
	return f
}

func newOutageAPI(t *testing.T, enabled bool) *outageFixture {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	f := &outageFixture{t: t, dir: t.TempDir(), clock: now, started: now, enabled: enabled, jobStatus: "in_progress", runStatus: "completed", runResult: "failure", event: "push", jobAttempt: 1, runAttempt: 1, postStatus: 201, label: "local-ci-arm64"}
	f.restart()
	return f
}

func (f *outageFixture) restart() {
	f.t.Helper()
	c, err := New(Settings{Repository: "o/r", GitHubToken: "fixture-test", CPUs: 2, MemoryMiB: 2048, AutoRetryRunnerLoss: f.enabled}, f.dir)
	if err != nil {
		f.t.Fatal(err)
	}
	c.clock = func() time.Time { return f.clock }
	c.api.client.Transport = transport(f.reply)
	f.c = c
}
func (f *outageFixture) job() githubWorkflowJob {
	j := githubWorkflowJob{ID: 41, Name: "exercise", RunID: 82, Attempt: f.jobAttempt, Status: f.jobStatus, Conclusion: f.jobResult, StartedAt: f.started, RunnerName: "local-ci-" + f.ev.LeaseID, RunnerID: 16, Labels: []string{f.label}}
	if f.jobStatus == "completed" {
		j.CompletedAt = f.clock
	}
	return j
}
func (f *outageFixture) distinctHost() {
	f.slots = []deviceapi.DeviceSnapshot{{ID: "second", Arch: "arm64", State: "available", CapacityKnown: true, CPUs: 2, MemoryMiB: 2048}}
}
func (f *outageFixture) reply(r *http.Request) (*http.Response, error) {
	switch r.Method + " " + strings.TrimPrefix(r.URL.Path, "/repos/o/r") {
	case "GET ":
		return queueReply(200, map[string]any{"private": true, "visibility": "private", "default_branch": "main", "full_name": "o/r"}), nil
	case "GET /actions/jobs/41":
		if f.unavailableJobReads > 0 {
			f.unavailableJobReads--
			return queueReply(502, nil), nil
		}
		j := f.job()
		raw, _ := json.Marshal(j)
		var v map[string]any
		if err := json.Unmarshal(raw, &v); err != nil {
			f.t.Fatal(err)
		}
		v["steps"] = []retryStep{{Number: 2, Status: f.jobStatus, Conclusion: f.stepResult}}
		if f.steps != nil {
			v["steps"] = f.steps
		}
		v["check_run_url"] = f.checkURL
		return queueReply(200, v), nil
	case "GET /check-runs/77/annotations":
		return queueReply(f.checkStatus, f.checkResponse), nil
	case "DELETE /actions/runners/16":
		f.deletions++
		return queueReply(204, nil), nil
	case "GET /actions/runs/82":
		return queueReply(200, map[string]any{"id": 82, "event": f.event, "head_branch": "main", "head_repository": map[string]string{"full_name": "o/r"}, "run_attempt": f.runAttempt, "status": f.runStatus, "conclusion": f.runResult}), nil
	case "GET /actions/runs/82/attempts/2/jobs":
		page, err := strconv.Atoi(r.URL.Query().Get("page"))
		if err != nil || page < 1 {
			f.t.Fatal("missing or invalid jobs page")
		}
		begin := min((page-1)*100, len(f.replacementJobs))
		return queueReply(200, map[string]any{"total_count": len(f.replacementJobs), "jobs": f.replacementJobs[begin:min(begin+100, len(f.replacementJobs))]}), nil
	case "POST /actions/jobs/41/rerun":
		f.posts++
		entry := f.entry()
		if entry.Retry.Status != "submitting" {
			f.t.Fatalf("POST before intent: %#v", entry.Retry)
		}
		var onDisk map[int64]historyEntry
		if err := store.Load(f.c.history.path, &onDisk); err != nil || onDisk[41].Retry.Status != "submitting" {
			f.t.Fatal("POST before durable intent", err)
		}
		if f.dropResponse {
			return nil, errors.New("lost response")
		}
		return queueReply(f.postStatus, nil), nil
	default:
		f.t.Fatalf("unexpected %s %s", r.Method, r.URL)
		return nil, nil
	}
}
func (f *outageFixture) entry() historyEntry {
	f.c.history.mu.Lock()
	defer f.c.history.mu.Unlock()
	return f.c.history.entries[41]
}
func (f *outageFixture) reap(finished bool) {
	f.t.Helper()
	f.expire(finished)
	if err := f.c.reap(context.Background()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *outageFixture) expire(finished bool) {
	f.t.Helper()
	f.clock = f.started.Add(3 * time.Minute)
	f.c.mu.Lock()
	err := f.c.update(func(m map[string]reservation) {
		m[f.ev.LeaseID] = reservation{Device: "first", Arch: "arm64", RunnerID: 16, Expires: f.clock, Finished: finished}
	})
	f.c.mu.Unlock()
	if err != nil {
		f.t.Fatal(err)
	}
}
func (f *outageFixture) finish(result, step string) {
	f.clock = f.clock.Add(time.Minute)
	f.jobStatus, f.jobResult, f.stepResult = "completed", result, step
	f.c.history.observe([]githubWorkflowJob{f.job()}, []deviceapi.LeaseEvidence{f.ev}, f.clock)
}
func (f *outageFixture) tick() {
	f.t.Helper()
	err := f.c.reconcileRetries(context.Background(), func(time.Time) []deviceapi.DeviceSnapshot { return f.slots })
	if err != nil {
		f.t.Fatal(err)
	}
}

func TestOutageRetryWaitsForAnotherDeviceAndSurvivesRestart(t *testing.T) {
	for _, ambiguous := range []bool{false, true} {
		f := newOutage(t, true)
		f.dropResponse = ambiguous
		f.reap(false)
		if f.entry().Retry.ConfirmedAt.IsZero() {
			t.Fatal("failed to observe original job running after loss")
		}
		f.finish("failure", "cancelled")
		f.slots = []deviceapi.DeviceSnapshot{{ID: "first", Arch: "arm64", State: "available", CapacityKnown: true, CPUs: 8, MemoryMiB: 8192}, {ID: "too-small", Arch: "arm64", State: "available", CapacityKnown: true, CPUs: 4, MemoryMiB: 1024}}
		f.tick()
		if f.posts != 0 || f.entry().Retry.Status != "waiting" {
			t.Fatalf("should wait for different host: %+v", f.entry())
		}
		f.restart()
		f.distinctHost()
		f.tick()
		if f.posts != 1 || !f.c.retryBlocksDevice("first", "arm64") || f.c.retryBlocksDevice("second", "arm64") {
			t.Fatal("missing submission or wrong fence")
		}
		f.enabled = false
		f.restart()
		f.tick()
		if f.posts != 1 || !f.c.retryBlocksDevice("first", "arm64") {
			t.Fatal("restart or opt-out reopened ambiguous intent")
		}
		f.runAttempt = 2
		f.runResult = "success"
		f.tick()
		if f.posts != 1 || f.c.retryBlocksDevice("first", "arm64") || f.entry().Retry.Status != "closed" {
			t.Fatal("did not settle replacement without extra POST")
		}
	}
}

func TestOutageRetryChecksPoolAgainAfterRunVerification(t *testing.T) {
	f := newOutage(t, true)
	f.reap(false)
	f.finish("failure", "cancelled")
	f.distinctHost()
	checks := 0
	err := f.c.reconcileRetries(context.Background(), func(time.Time) []deviceapi.DeviceSnapshot {
		checks++
		if checks == 1 {
			return f.slots
		}
		return nil // The replacement lost its pool membership during verification.
	})
	if err != nil || f.posts != 0 || f.entry().Retry.Status != "waiting" {
		t.Fatal("retried without an eligible replacement", err)
	}
	f.tick() // Eligible again.
	f.tick()
	if f.posts != 1 || !f.c.retryBlocksDevice("first", "arm64") {
		t.Fatal("expected exactly one retry on another eligible device")
	}
}

func TestOutageRetryRejectsCodeFailuresAndAmbiguousLoss(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prepare func(*outageFixture)
	}{
		{"regular test failure", func(f *outageFixture) { f.reap(true); f.finish("failure", "failure") }},
		{"failed step despite device loss", func(f *outageFixture) { f.reap(false); f.finish("failure", "failure") }},
		{"job cancelled", func(f *outageFixture) { f.reap(false); f.finish("cancelled", "cancelled") }},
		{"workflow cancelled", func(f *outageFixture) { f.reap(false); f.finish("failure", "cancelled"); f.runResult = "cancelled" }},
		{"job already over at loss", func(f *outageFixture) { f.finish("failure", ""); f.reap(false) }},
		{"another attempt already exists", func(f *outageFixture) { f.reap(false); f.finish("failure", "cancelled"); f.runAttempt = 2 }},
		{"untrusted event", func(f *outageFixture) {
			f.reap(false)
			f.finish("failure", "cancelled")
			f.event = "pull_request_target"
		}},
		{"empty steps", func(f *outageFixture) { f.reap(false); f.finish("failure", ""); f.steps = []retryStep{} }},
		{"successful steps", func(f *outageFixture) { f.reap(false); f.finish("failure", "success") }},
		{"different interrupted step", func(f *outageFixture) {
			f.reap(false)
			f.finish("failure", "")
			f.steps = []retryStep{{Number: 4, Status: "completed", Conclusion: "cancelled"}}
		}},
		{"loss but current step had already failed", func(f *outageFixture) {
			f.steps = []retryStep{{Number: 1, Status: "completed", Conclusion: "failure"}, {Number: 2, Status: "in_progress"}}
			f.reap(false)
			f.steps = nil
			f.finish("failure", "cancelled")
		}},
		{"disabled", func(f *outageFixture) {
			f.c.settings.AutoRetryRunnerLoss = false
			f.reap(false)
			f.finish("failure", "")
			f.c.settings.AutoRetryRunnerLoss = true
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOutage(t, true)
			f.distinctHost()
			tc.prepare(f)
			f.tick()
			if f.posts != 0 {
				t.Fatal("unexpected retry")
			}
		})
	}
}

func TestOutageWithUnavailableJobAPI(t *testing.T) {
	for _, tc := range []struct {
		name           string
		completedEarly bool
		step           string
		lossAnnotation bool
		wantReruns     int
	}{
		{"job still executing after recovery", false, "cancelled", false, 1},
		{"GitHub closed job during outage", true, "cancelled", true, 1},
		{"ambiguous cancellation", true, "cancelled", false, 0},
		{"code failure during outage", true, "failure", true, 0},
		{"test failure after recovery", false, "failure", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOutage(t, true)
			ctx := context.Background()
			f.distinctHost()
			f.expire(false)
			f.unavailableJobReads = 1
			if err := f.c.reap(ctx); !errors.Is(err, apiStatus(502)) {
				t.Fatalf("expected transient check failure: %v", err)
			}
			if f.deletions != 0 || f.entry().Retry.LostAt.IsZero() {
				t.Fatal("registration removed before loss was observed")
			}
			f.restart()
			if tc.lossAnnotation {
				f.checkURL = f.c.api.base + "/check-runs/77"
				f.checkStatus = 200
				f.checkResponse = []map[string]string{{"annotation_level": "failure", "path": ".github", "message": runnerLossMessage}}
			}
			if tc.completedEarly {
				f.finish("failure", tc.step)
			}
			if err := f.c.reap(ctx); err != nil || f.deletions != 1 {
				t.Fatalf("recovery failed: deletes=%d err=%v", f.deletions, err)
			}
			if !tc.completedEarly {
				f.finish("failure", tc.step)
			}
			f.tick()
			f.restart()
			f.tick()
			if f.posts != tc.wantReruns || f.c.retryBlocksDevice("first", "arm64") != (tc.wantReruns == 1) || f.c.retryBlocksDevice("second", "arm64") {
				t.Fatalf("reruns=%d retry=%+v", f.posts, f.entry().Retry)
			}
		})
	}
}

func TestUnavailableJobAPICannotHoldExpiredRegistrationForever(t *testing.T) {
	f := newOutage(t, true)
	f.expire(false)
	f.unavailableJobReads = 5
	f.clock = f.clock.Add(leaseTTL)
	if err := f.c.reap(context.Background()); !errors.Is(err, apiStatus(502)) || f.deletions != 1 || f.entry().Retry.LostAt.IsZero() {
		t.Fatalf("did not clean up with durable loss evidence: deletes=%d err=%v", f.deletions, err)
	}
}

func TestAuthenticatedInterruptAndLateReceipt(t *testing.T) {
	f := newOutage(t, true)
	f.clock = f.clock.Add(time.Minute)
	f.ev.RunnerInterruptedAt = f.clock
	f.c.history.observe(nil, []deviceapi.LeaseEvidence{f.ev}, f.clock)
	f.ev.RunnerInterruptedAt = time.Time{}
	f.c.history.observe(nil, []deviceapi.LeaseEvidence{f.ev}, f.clock)
	f.tick()
	if f.entry().Retry.ConfirmedAt.IsZero() {
		t.Fatal("did not retain authenticated host interruption")
	}
	f.finish("failure", "cancelled")
	f.distinctHost()
	f.tick()
	if f.posts != 1 {
		t.Fatalf("expected host interruption failover, requests=%d", f.posts)
	}
}

func TestOutageRetryMissingStepsNeedsGitHubLossAnnotation(t *testing.T) {
	genuine := map[string]string{"annotation_level": "failure", "path": ".github", "message": runnerLossMessage}
	codeFailure := map[string]string{"annotation_level": "failure", "path": "tests.js", "message": "assertion failed"}
	for _, tc := range []struct {
		name        string
		status      int
		annotations []map[string]string
		want        int
	}{
		{"authoritative loss", 200, []map[string]string{genuine}, 1},
		{"checks unavailable", 403, nil, 0},
		{"independent failure too", 200, []map[string]string{genuine, codeFailure}, 0},
		{"unrelated message", 200, []map[string]string{codeFailure}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOutage(t, true)
			f.distinctHost()
			f.reap(false)
			f.finish("failure", "")
			f.steps = []retryStep{}
			f.checkURL = f.c.api.base + "/check-runs/77"
			f.checkStatus, f.checkResponse = tc.status, tc.annotations
			f.tick()
			if f.posts != tc.want {
				t.Fatalf("got %d reruns, journal %+v", f.posts, f.entry().Retry)
			}
		})
	}
}

// Shape observed from the private-repository power-loss exercise: GitHub
// completed the job while leaving the executing step in progress.
func TestOutageRetryGitHubInterruptedStep(t *testing.T) {
	f := newOutage(t, true)
	f.steps = []retryStep{
		{Number: 1, Status: "completed", Conclusion: "success"},
		{Number: 2, Status: "completed", Conclusion: "success"},
		{Number: 3, Status: "in_progress"},
		{Number: 4, Status: "pending"},
	}
	f.reap(false)
	f.clock = f.clock.Add(6 * time.Minute)
	f.finish("failure", "")
	f.distinctHost()
	f.tick()
	if f.posts != 1 || f.entry().Retry.InterruptedStep != 3 {
		t.Fatalf("did not recognize GitHub's interrupted job: %+v", f.entry().Retry)
	}
}

func TestOutageRetryReleasesSourceAfterVerifiedTakeover(t *testing.T) {
	f := newOutage(t, true)
	f.reap(false)
	f.finish("failure", "cancelled")
	f.distinctHost()
	f.tick()
	f.verifyTakeover()
}

// A replacement must be identifiable both in local history and on GitHub.
func (f *outageFixture) verifyTakeover() {
	t := f.t
	t.Helper()
	f.runAttempt, f.runStatus = 2, "in_progress"
	j := f.job()
	ev := f.ev
	ev.Arch = f.slots[0].Arch
	ev.LeaseID, ev.RunnerID, ev.DeviceID = "e0000000000000000000000000000002", 18, "second"
	j.ID, j.Attempt, j.RunnerID, j.RunnerName, j.Status = 42, 2, 18, "local-ci-"+ev.LeaseID, "in_progress"
	f.c.history.observe([]githubWorkflowJob{j}, []deviceapi.LeaseEvidence{ev}, f.clock)
	for i := range 100 {
		f.replacementJobs = append(f.replacementJobs, githubWorkflowJob{ID: int64(200 + i), Name: "sibling"})
	}
	f.replacementJobs = append(f.replacementJobs, j)
	f.replacementJobs[0].Name = j.Name
	f.tick()
	if !f.c.retryBlocksDevice("first", "arm64") {
		t.Fatal("ambiguous replacement released source")
	}
	f.replacementJobs[0].Name = "sibling"
	f.tick()
	if f.c.retryBlocksDevice("first", "arm64") || f.posts != 1 {
		t.Fatalf("did not release old device for downstream jobs: %+v", f.entry())
	}
}

func TestOutageRetryReleasesUnacceptedIntentAndDoesNotResend(t *testing.T) {
	f := newOutage(t, true)
	f.dropResponse = true
	f.reap(false)
	f.finish("failure", "cancelled")
	f.distinctHost()
	f.tick()
	f.clock = f.clock.Add(31 * time.Minute)
	f.restart()
	f.tick()
	f.tick()
	if f.c.retryBlocksDevice("first", "arm64") || f.posts != 1 {
		t.Fatal("unaccepted retry retained fence or repeated POST")
	}
}

func TestOutageRetryDisableClearsWaitingCandidates(t *testing.T) {
	f := newOutage(t, true)
	f.reap(false)
	f.finish("failure", "cancelled")
	f.tick()
	if f.entry().Retry.Status != "waiting" {
		t.Fatal(f.entry())
	}
	f.enabled = false
	f.restart()
	f.c.history.disableUnsubmitted()
	f.enabled = true
	f.restart()
	f.distinctHost()
	f.tick()
	if f.posts != 0 || f.entry().Retry.Status != "skipped" {
		t.Fatal("opt-in revived previous outage")
	}
}

func TestOutageRetryJournalFailurePreventsSubmission(t *testing.T) {
	f := newOutage(t, true)
	f.reap(false)
	f.finish("failure", "cancelled")
	f.distinctHost()
	f.c.history.path = filepath.Join(f.dir, "missing", "journal.json")
	err := f.c.reconcileRetries(context.Background(), func(time.Time) []deviceapi.DeviceSnapshot { return f.slots })
	if err == nil || f.posts != 0 || f.entry().Retry.holds() {
		t.Fatal("POST occurred without a durable intent")
	}
}

func TestOutageRetryCanReconsiderExplicitRateLimit(t *testing.T) {
	f := newOutage(t, true)
	f.reap(false)
	f.finish("failure", "cancelled")
	f.distinctHost()
	f.postStatus = 429
	f.tick()
	if f.entry().Retry.Status != "waiting" || f.c.retryBlocksDevice("first", "arm64") {
		t.Fatal(f.entry())
	}
	f.restart()
	f.postStatus = 201
	f.tick()
	if f.posts != 2 || f.entry().Retry.Status != "submitted" {
		t.Fatal(f.entry())
	}
}

func TestGenericSizedRetryRequiresOriginalArchitectureAndCapacity(t *testing.T) {
	f := newOutage(t, true)
	f.label = "sparemill-4cpu-8gib"
	f.c.SetDefaultArch("arm64")
	f.reap(false)
	f.finish("failure", "cancelled")
	f.distinctHost()
	f.tick()
	if f.posts != 0 || f.entry().Retry.Status != "waiting" {
		t.Fatal("smaller replacement accepted")
	}
	f.slots[0].CPUs, f.slots[0].MemoryMiB = 4, 8192
	f.tick()
	if f.posts != 1 || !f.entry().Retry.Generic {
		t.Fatal("missing sized default-pool retry")
	}
	changed := f.c.settings
	for _, arch := range []string{"x64", AutoArch} {
		changed.DefaultArch = arch
		if _, err := New(changed, f.dir); err == nil {
			t.Fatalf("allowed change to %s while generic retry was outstanding", arch)
		}
	}
	if _, err := New(f.c.settings, f.dir); err != nil {
		t.Fatal("normal restart blocked", err)
	}
}

func TestAutoArchitectureRetry(t *testing.T) {
	for _, tc := range []struct{ name, label, step string }{
		{"generic", "sparemill", "cancelled"},
		{"sized", "sparemill-4cpu-8gib", "cancelled"},
		{"pinned", "sparemill-arm64", "cancelled"},
		{"test-failure", "sparemill", "failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOutage(t, true)
			f.label = tc.label
			f.c.SetDefaultArch(AutoArch)
			f.reap(false)
			f.finish("failure", tc.step)
			f.distinctHost()
			f.slots[0].Arch = "x64"
			f.tick()
			if tc.step == "failure" {
				if f.posts != 0 || f.entry().Retry.Status != "skipped" {
					t.Fatal("retried a failed test", f.entry().Retry)
				}
				return
			}
			if tc.name == "sized" || tc.name == "pinned" {
				if f.posts != 0 || f.entry().Retry.Status != "waiting" {
					t.Fatal("accepted incompatible x64 host", f.entry().Retry)
				}
				if tc.name == "sized" {
					f.slots[0].CPUs, f.slots[0].MemoryMiB = 4, 8192
				} else {
					f.slots[0].Arch = "arm64"
				}
				f.tick()
			}
			auto := tc.name != "pinned"
			if r := f.entry().Retry; f.posts != 1 || r.Status != "submitted" || r.AutoArch != auto || r.Generic != auto {
				t.Fatalf("posts=%d retry=%+v", f.posts, r)
			}
			if auto {
				changed := f.c.settings
				changed.DefaultArch = "arm64"
				if _, err := New(changed, f.dir); err == nil {
					t.Fatal("changed policy with an Auto retry outstanding")
				}
			}
			reopened, err := New(f.c.settings, f.dir)
			if err != nil {
				t.Fatal(err)
			}
			reopened.clock, reopened.api.client.Transport = f.c.clock, f.c.api.client.Transport
			f.c = reopened
			f.tick()
			if f.posts != 1 || !f.c.retryBlocksDevice("first", "arm64") || f.c.retryBlocksDevice("first", "x64") != auto || f.c.retryBlocksDevice("second", f.slots[0].Arch) {
				t.Fatal("retry duplicated or source-device exclusion lost after restart")
			}
			f.verifyTakeover()
		})
	}
}
