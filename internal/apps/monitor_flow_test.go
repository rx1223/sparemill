package apps

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/protocol"
)

type monitorTransport func(*http.Request) (*http.Response, error)

func (f monitorTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The two IDs originate on different sides of the network: the coordinator
// names the JIT registration, GitHub supplies its numeric ID to the actual job.
// Test the join via both HTTP interfaces, with no GitHub account or VM needed.
func TestMonitorProvesDispatchedJobUsingDeviceDeletionReceipt(t *testing.T) {
	t.Run("legacy", func(t *testing.T) {
		testSmokeDispatch(t, "", "local-ci-arm64", "arm64")
	})
	t.Run("auto with ARM64 reporting first and x64 claiming", func(t *testing.T) {
		testSmokeDispatch(t, coordinator.AutoArch, "sparemill", "x64")
	})
}

func testSmokeDispatch(t *testing.T, policy, pool, claimArch string) {
	ctx := context.Background()
	dir := t.TempDir()
	settings := coordinator.Settings{Repository: "example/build", GitHubToken: "test-only", CPUs: 2, MemoryMiB: 2048, DefaultArch: policy}
	open := func() *control {
		t.Helper()
		e, err := coordinator.New(settings, dir)
		if err != nil {
			t.Fatal(err)
		}
		r, err := deviceapi.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		s, err := coordinator.NewSmokeTracker(dir)
		if err != nil {
			t.Fatal(err)
		}
		return &control{ctx: ctx, dir: dir, engine: e, reg: r, smoke: s, settings: settings}
	}
	app := open()
	const workerURL = "https://paired-device-api.example"
	const runID, jobID, runnerID = 741, 3287, 831
	var nonce, runnerName string
	var dispatches, registrations int
	status, conclusion := "queued", ""
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = monitorTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		if r.URL.Host == "paired-device-api.example" {
			deviceapi.Handler(app.reg, app, coordinator.ErrLeaseInvalid).ServeHTTP(w, r)
			return w.Result(), nil
		}
		if r.URL.Host != "api.github.com" || r.Header.Get("Authorization") != "Bearer test-only" {
			return nil, fmt.Errorf("unexpected destination or GitHub identity: %s", r.URL.Host)
		}
		var v any
		run := map[string]any{
			"id": runID, "name": "Local CI smoke test", "display_title": "Local CI smoke " + nonce,
			"event": "workflow_dispatch", "workflow_id": 12, "head_branch": "main", "head_repository": map[string]string{"full_name": settings.Repository},
			"status": status, "conclusion": conclusion,
		}
		job := map[string]any{
			"id": jobID, "run_id": runID, "status": status, "conclusion": conclusion, "name": "smoke",
			"labels": []string{pool}, "steps": []map[string]string{
				{"name": "Check the guest", "status": status, "conclusion": conclusion},
				{"name": "Build and test a Python module", "status": status, "conclusion": conclusion},
			},
		}
		if status != "queued" {
			job["runner_name"], job["runner_id"] = runnerName, runnerID
		}
		switch r.Method + " " + strings.TrimPrefix(r.URL.Path, "/repos/example/build") {
		case "GET ":
			v = map[string]any{"private": true, "visibility": "private", "full_name": settings.Repository, "default_branch": "main"}
		case "GET /actions/workflows/smoke.yml":
			v = map[string]any{"id": 12, "name": "Local CI smoke test", "path": ".github/workflows/smoke.yml", "state": "active"}
		case "POST /actions/workflows/12/dispatches":
			var params struct{ Inputs map[string]string }
			if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
				return nil, err
			}
			if params.Inputs["pool"] != pool || params.Inputs["check_id"] == "" {
				return nil, fmt.Errorf("invalid smoke dispatch")
			}
			dispatches++
			nonce = params.Inputs["check_id"]
			v = map[string]int{"workflow_run_id": runID}
		case "GET /actions/runs":
			var runs []map[string]any
			if r.URL.Query().Get("status") == status && nonce != "" {
				runs = append(runs, run)
			}
			v = map[string]any{"workflow_runs": runs}
		case "GET /actions/runs/741/jobs", "GET /actions/runs/741/attempts/1/jobs":
			v = map[string]any{"jobs": []map[string]any{job}}
		case "GET /actions/runs/741/attempts/1":
			v = run
		case "POST /actions/runners/generate-jitconfig":
			var registration struct{ Name string }
			if err := json.NewDecoder(r.Body).Decode(&registration); err != nil {
				return nil, err
			}
			registrations++
			runnerName = registration.Name
			v = map[string]any{"runner": map[string]int{"id": runnerID}, "encoded_jit_config": "test-jit"}
		default:
			return nil, fmt.Errorf("unexpected GitHub call %s %s", r.Method, r.URL)
		}
		if err := json.NewEncoder(w).Encode(v); err != nil {
			return nil, err
		}
		return w.Result(), nil
	})

	pair := func(name string) *deviceapi.Client {
		t.Helper()
		client, err := deviceapi.NewClient(workerURL, "")
		requireOK(t, err)
		token, err := client.Pair(ctx, name, testPairingCode(t, app.reg))
		requireOK(t, err)
		device, err := deviceapi.NewClient(workerURL, token)
		requireOK(t, err)
		return device
	}
	const firstDevice = "Design laptop"
	device := pair(firstDevice)
	if err := device.Heartbeat(ctx, protocol.Heartbeat{State: "available", CapacityKnown: true, Offer: protocol.Offer{CPUs: 4, MemoryMiB: 4096, Arch: "arm64"}}); err != nil {
		t.Fatal(err)
	}
	w := runnerRequest(http.HandlerFunc(app.panel), "POST", "/smoke", url.Values{"arch": {"auto"}})
	if w.Code != http.StatusSeeOther || dispatches != 1 {
		t.Fatalf("dispatch: status=%d calls=%d %s", w.Code, dispatches, w.Body.String())
	}
	claimant := firstDevice
	if claimArch != "arm64" {
		claimant = "Intel desktop"
		device = pair(claimant)
	}
	lease, err := device.Claim(ctx, 4, 4096, claimArch)
	if err != nil || lease == nil || lease.RunnerID != runnerID || runnerName != "local-ci-"+lease.ID {
		t.Fatalf("invalid job -> lease join: err=%v validLease=%t", err, lease != nil)
	}
	if ev, ok := app.reg.Evidence(lease.ID); !ok || ev.Arch != claimArch || ev.DeviceName != claimant {
		t.Fatalf("lease recorded for %q on %q, want %q on %q", ev.DeviceName, ev.Arch, claimant, claimArch)
	}
	if err := device.Renew(ctx, lease.ID); err != nil {
		t.Fatal(err)
	}
	if err := device.ReportProgress(ctx, lease.ID, protocol.VMCreated); err != nil {
		t.Fatal(err)
	}
	status, conclusion = "completed", "success"
	if err := device.Finish(ctx, lease.ID); err != nil {
		t.Fatal(err)
	}
	monitor := func() string {
		return runnerRequest(http.HandlerFunc(app.panel), "GET", "/activity", nil).Body.String()
	}
	withoutReceipt := monitor()
	if !strings.Contains(withoutReceipt, "GitHub 已通过 · 待设备确认") || strings.Contains(withoutReceipt, "全程通过") {
		t.Fatalf("GitHub success/finish alone should leave the device receipt pending: %s", withoutReceipt)
	}
	// The worker reconnects after coordinator restart, after Finish removed its
	// active status. Its exact authenticated receipt must still settle this job.
	app = open()
	if err := device.ReportProgress(ctx, lease.ID, protocol.VMDeleted); err != nil {
		t.Fatal(err)
	}
	complete := monitor()
	for _, want := range []string{"全程通过", claimant, "/actions/runs/741/job/3287"} {
		if !strings.Contains(complete, want) {
			t.Errorf("completed monitor missing %q: %s", want, complete)
		}
	}
	if dispatches != 1 || registrations != 1 {
		t.Errorf("monitor mutated GitHub: %d dispatches, %d registrations", dispatches, registrations)
	}
}
