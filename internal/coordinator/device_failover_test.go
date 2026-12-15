package coordinator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/protocol"
)

// The app also recommends a default architecture on a heartbeat. This test
// uses an explicit pool; all lease operations go to the real Coordinator.
type pairedDeviceScheduler struct{ *Coordinator }

func (pairedDeviceScheduler) DeviceReported() error { return nil }

// Both devices use the production authenticated HTTP routes and registry.
// Only GitHub and the passage of lease time are simulated.
func TestPairedDevicesTakeOverExactlyOnceAfterOutage(t *testing.T) {
	f := newOutageAPI(t, true)
	ctx := context.Background()
	reg, err := deviceapi.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := deviceapi.Handler(reg, pairedDeviceScheduler{f.c}, ErrLeaseInvalid)
	post := func(token, path string, body any, want int, result any) {
		t.Helper()
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "/v1/"+path, bytes.NewReader(b))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s returned %d, want %d", path, w.Code, want)
		}
		if result != nil {
			if err := json.Unmarshal(w.Body.Bytes(), result); err != nil {
				t.Fatal(err)
			}
		}
	}
	pair := func(name string) string {
		t.Helper()
		_, invites, err := reg.IssueInvitations([]string{name}, "", "", false)
		if err != nil {
			t.Fatal(err)
		}
		var cred protocol.Credential
		post("", "pair", protocol.PairRequest{Code: invites[0].Code, Name: name}, 200, &cred)
		return cred.Token
	}
	first, second := pair("First Mac"), pair("Second Mac")
	offer := protocol.Offer{CPUs: 4, MemoryMiB: 4096, Arch: "arm64"}
	queued := githubWorkflowJob{ID: 41, RunID: 82, Attempt: 1, Name: "exercise", Labels: []string{f.label}, Status: "queued", CreatedAt: f.clock}
	var registrations []string
	f.c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		switch r.Method + " " + strings.TrimPrefix(r.URL.Path, "/repos/o/r") {
		case "GET /actions/runs":
			var runs []workflowRun
			if r.URL.Query().Get("status") == queued.Status {
				run := workflowRun{ID: 82, HeadBranch: "main", Event: "push"}
				run.HeadRepository.FullName = "o/r"
				runs = append(runs, run)
			}
			return queueReply(200, map[string]any{"workflow_runs": runs}), nil
		case "GET /actions/runs/82/jobs":
			return queueReply(200, map[string]any{"jobs": []githubWorkflowJob{queued}}), nil
		case "POST /actions/runners/generate-jitconfig":
			var input struct{ Name string }
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				return nil, err
			}
			registrations = append(registrations, input.Name)
			return queueReply(201, map[string]any{"runner": map[string]int{"id": 15 + len(registrations)}, "encoded_jit_config": "fixture"}), nil
		case "GET /actions/jobs/42":
			return queueReply(200, queued), nil
		case "DELETE /actions/runners/17":
			return queueReply(204, nil), nil
		default:
			return f.reply(r)
		}
	})

	// GitHub assigns the initial job to the registration received by First Mac.
	ready := protocol.Heartbeat{Offer: offer, State: "available", CapacityKnown: true}
	post(second, "heartbeat", ready, 204, nil)
	var original protocol.Lease
	post(first, "claim", offer, 200, &original)
	post(first, "renew", map[string]string{"id": original.ID}, 204, nil)
	start := func(token string, lease protocol.Lease) deviceapi.LeaseEvidence {
		t.Helper()
		for _, stage := range []string{protocol.VMCreated, protocol.RunnerStarting} {
			post(token, "progress", protocol.Progress{LeaseID: lease.ID, Stage: stage}, 204, nil)
		}
		ev, ok := reg.Evidence(lease.ID)
		if !ok || ev.AcceptedAt.IsZero() || ev.RunnerStartingAt.IsZero() || ev.RunnerID != lease.RunnerID {
			t.Fatal("missing authenticated execution evidence")
		}
		return ev
	}
	f.ev = start(first, original)
	reconcileJobs := func() {
		t.Helper()
		if err := f.c.reconcileJobs(ctx, reg.LeaseHistory()); err != nil {
			t.Fatal(err)
		}
	}
	reconcileJobs()
	if f.entry().Retry.ArmedAt.IsZero() || f.entry().Evidence.DeviceName != "First Mac" {
		t.Fatal("original job was not matched and armed")
	}

	// Stop sending first-device renewals. The first loss check gets a 502;
	// deregistration waits for the next check to confirm the original attempt.
	f.clock = f.clock.Add(leaseTTL)
	f.unavailableJobReads = 1
	if err := f.c.reap(ctx); !errors.Is(err, apiStatus(502)) || f.deletions != 0 {
		t.Fatalf("unexpected first loss check: %v", err)
	}
	f.clock = f.clock.Add(30 * time.Second)
	if err := f.c.reap(ctx); err != nil || f.deletions != 1 {
		t.Fatalf("unexpected second loss check: %v", err)
	}
	f.jobStatus, f.jobResult, f.stepResult = "completed", "failure", "cancelled"
	reconcileJobs()
	post(second, "heartbeat", ready, 204, nil)
	reconcileRetry := func() {
		t.Helper()
		// Heartbeats use the real registry clock; the test advanced only the
		// Coordinator clock to expire the lease without a wall-clock sleep.
		if err := f.c.reconcileRetries(ctx, func(time.Time) []deviceapi.DeviceSnapshot { return reg.Snapshots(time.Now()) }); err != nil {
			t.Fatal(err)
		}
	}
	reconcileRetry()
	reconcileRetry()
	if f.posts != 1 {
		t.Fatalf("expected one rerun request, got %d", f.posts)
	}

	// The original device reconnects and polls first. Only Second Mac may
	// obtain the replacement JIT, including when both devices have capacity.
	queued.ID, queued.Attempt = 42, 2
	f.runAttempt, f.runStatus = 2, "in_progress"
	post(first, "claim", offer, 204, nil)
	var replacement protocol.Lease
	post(second, "claim", offer, 200, &replacement)
	post(first, "renew", map[string]string{"id": replacement.ID}, 409, nil)
	post(second, "renew", map[string]string{"id": replacement.ID}, 204, nil)
	ev := start(second, replacement)
	if ev.DeviceID == f.ev.DeviceID || ev.DeviceName != "Second Mac" || len(registrations) != 2 ||
		registrations[0] != "local-ci-"+original.ID || registrations[1] != "local-ci-"+replacement.ID || original.ID == replacement.ID {
		t.Fatal("replacement was not a distinct authenticated device and registration")
	}
	queued.Status, queued.StartedAt, queued.RunnerID, queued.RunnerName = "in_progress", f.clock, replacement.RunnerID, registrations[1]
	f.replacementJobs = []githubWorkflowJob{queued}
	reconcileJobs()
	reconcileRetry()
	if f.entry().Retry.Status != "closed" || !strings.Contains(f.entry().Retry.Detail, ev.DeviceName) {
		t.Fatalf("takeover was not independently verified: %+v", f.entry().Retry)
	}
	post(second, "progress", protocol.Progress{LeaseID: replacement.ID, Stage: protocol.VMDeleted}, 204, nil)
	post(second, "finish", map[string]string{"id": replacement.ID}, 204, nil)
	if err := f.c.reap(ctx); err != nil {
		t.Fatal(err)
	}
	reconcileRetry()
	ev, ok := reg.Evidence(replacement.ID)
	if !ok || ev.VMDeletedAt.IsZero() || f.posts != 1 || f.c.Active() != 0 {
		t.Fatal("replacement was not cleaned up after a single rerun")
	}
}
