package apps

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/store"
)

func adminTestPanel(t *testing.T, dir string) *control {
	t.Helper()
	reg, err := deviceapi.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	tracker, err := coordinator.NewSmokeTracker(dir)
	if err != nil {
		t.Fatal(err)
	}
	return &control{ctx: context.Background(), dir: dir, reg: reg, smoke: tracker}
}

func adminRequest(t *testing.T, app *control, method, path, body string, wantCode int) map[string]any {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	app.panel(res, req)
	if res.Code != wantCode || !strings.Contains(res.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("%s %s: got HTTP %d %s", method, path, res.Code, res.Body)
	}
	if strings.Contains(res.Body.String(), "secret-for-admin-test") {
		t.Fatal("credential present in response")
	}
	var data map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	if wantCode >= 400 && data["error"] == nil {
		t.Fatalf("response missing error for %s", path)
	}
	return data
}

func TestAdminCLISetupQueueAndDispatch(t *testing.T) {
	app := adminTestPanel(t, t.TempDir())
	if got := adminRequest(t, app, "GET", "/cli/status", "", 200); got["configured"] != false || got["device_count"] != 0.0 {
		t.Fatal(got)
	}
	adminRequest(t, app, "GET", "/cli/invite", "", 405)
	adminRequest(t, app, "POST", "/cli/invite", "{}", 409)
	adminRequest(t, app, "GET", "/cli/queue", "", 409)
	adminRequest(t, app, "POST", "/cli/configure", `{"unexpected":"secret-for-admin-test"}`, 400)
	if got := adminRequest(t, app, "GET", "/cli/smoke", "", 200); got["status"] != "no_test" {
		t.Fatal(got)
	}

	original := http.DefaultTransport
	t.Cleanup(func() {
		app.stopMaintain()
		http.DefaultTransport = original
	})
	dispatches := 0
	var dispatchID string
	http.DefaultTransport = monitorTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api.github.com" || r.Header.Get("Authorization") != "Bearer secret-for-admin-test" {
			return nil, fmt.Errorf("unexpected request destination or credential")
		}
		result := httptest.NewRecorder()
		var out string
		switch r.Method + " " + strings.TrimPrefix(r.URL.Path, "/repos/example/build") {
		case "GET ":
			out = `{"private":true,"visibility":"private","default_branch":"main","full_name":"example/build"}`
		case "GET /actions/runs":
			if r.URL.Query().Get("status") == "queued" {
				out = `{"workflow_runs":[{"id":44,"name":"build","head_branch":"main","head_repository":{"full_name":"example/build"},"event":"push"}]}`
			} else {
				out = `{"workflow_runs":[]}`
			}
		case "GET /actions/runners":
			out = `{"runners":[]}`
		case "GET /actions/runs/44/jobs":
			out = `{"jobs":[{"id":99,"name":"lint","status":"queued","labels":["local-ci-arm64"]}]}`
		case "GET /actions/workflows/smoke.yml":
			out = `{"id":12,"name":"Local CI smoke test","path":".github/workflows/smoke.yml","state":"active"}`
		case "POST /actions/workflows/12/dispatches":
			var request struct{ Inputs map[string]string }
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				return nil, err
			}
			dispatchID = request.Inputs["check_id"]
			dispatches++
			out = `{"workflow_run_id":741}`
		default:
			return nil, fmt.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		_, _ = result.WriteString(out)
		return result.Result(), nil
	})
	cfg := `{"repository":"https://github.com/example/build","token":"secret-for-admin-test","cpus":2,"memory_mib":3072}`
	if got := adminRequest(t, app, "POST", "/cli/configure", cfg, 200); got["configured"] != true || got["repository"] != "example/build" || got["cpus"] != 2.0 {
		t.Fatal(got)
	}
	got := adminRequest(t, app, "GET", "/cli/queue", "", 200)
	jobs := got["jobs"].([]any)
	if len(jobs) != 1 {
		t.Fatal(got)
	}
	job := jobs[0].(map[string]any)
	if job["name"] != "lint" || job["reason"] != "还没有配对设备。" || job["url"] != "https://github.com/example/build/actions/runs/44/job/99" {
		t.Fatal(job)
	}
	if got := adminRequest(t, app, "POST", "/cli/invite", "{}", 200); got["code"] == "" || got["code"] == nil || got["expires_in_seconds"] != 600.0 {
		t.Fatal("invitation missing")
	}
	for range 2 {
		got := adminRequest(t, app, "POST", "/cli/smoke", `{"arch":"arm64"}`, 200)
		if got["status"] != "running" || dispatchID == "" || got["check_id"] != dispatchID || got["run_url"] != "https://github.com/example/build/actions/runs/741" {
			t.Fatal(got)
		}
	}
	adminRequest(t, app, "POST", "/cli/smoke", `{"arch":"none"}`, 400)
	if dispatches != 1 {
		t.Fatal("duplicate dispatches", dispatches)
	}
}

func TestAdminCLIWaitRequiresMatchingDeviceReceipt(t *testing.T) {
	now := time.Now()
	run := coordinator.SmokeRun{
		ID: "this-check", RunURL: "https://github.com/example/build/actions/runs/1", JobURL: "https://github.com/example/build/actions/runs/1/job/2",
		Status: "completed", Conclusion: "success", JobStatus: "completed", JobConclusion: "success", RunnerID: 71, LeaseID: "lease", JobCompletedAt: now,
	}
	e := deviceapi.LeaseEvidence{LeaseID: "lease", RunnerID: 71, AcceptedAt: now, VMCreatedAt: now}
	for _, test := range []struct {
		name string
		edit func(*deviceapi.LeaseEvidence)
		want string
	}{
		{"no deletion", func(*deviceapi.LeaseEvidence) {}, "pending_cleanup"},
		{"other lease", func(e *deviceapi.LeaseEvidence) { e.LeaseID = "other"; e.VMDeletedAt = now }, "pending_cleanup"},
		{"other runner", func(e *deviceapi.LeaseEvidence) { e.RunnerID++; e.VMDeletedAt = now }, "pending_cleanup"},
		{"missing creation", func(e *deviceapi.LeaseEvidence) { e.VMDeletedAt = now; e.VMCreatedAt = time.Time{} }, "incomplete"},
		{"matching receipt", func(e *deviceapi.LeaseEvidence) { e.VMDeletedAt = now }, "passed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			ev := e
			test.edit(&ev)
			if err := store.Save(filepath.Join(dir, "lease-evidence.json"), []deviceapi.LeaseEvidence{ev}); err != nil {
				t.Fatal(err)
			}
			if err := store.Save(filepath.Join(dir, "smoke-test.json"), run); err != nil {
				t.Fatal(err)
			}
			app := adminTestPanel(t, dir)
			engine, err := coordinator.New(coordinator.Settings{Repository: "example/build", GitHubToken: "fixture", CPUs: 2, MemoryMiB: 3072}, dir)
			if err != nil {
				t.Fatal(err)
			}
			app.engine = engine
			got := adminRequest(t, app, "GET", "/cli/smoke?check_id=this-check", "", 200)
			deleted := test.want == "passed" || test.want == "incomplete"
			if (got["vm_deleted_at"] != nil) != deleted || got["run_conclusion"] != "success" || got["job_conclusion"] != "success" {
				t.Fatal("unmatched deletion receipt or missing GitHub result", got)
			}
			if got["status"] != test.want || got["check_id"] != run.ID || got["job_url"] != run.JobURL {
				t.Fatal(got)
			}
			adminRequest(t, app, "GET", "/cli/smoke?check_id=replaced", "", 409)
			if test.want == "pending_cleanup" {
				got := adminRequest(t, app, "POST", "/cli/smoke", `{"arch":"auto"}`, 200)
				if got["check_id"] != run.ID || got["status"] != test.want {
					t.Fatal(got)
				}
			}
		})
	}
}

func TestAdminCLIDevicesAndRevoke(t *testing.T) {
	dir := t.TempDir()
	if err := store.Save(filepath.Join(dir, "devices.json"), []deviceapi.Device{{ID: "device01", Name: "Design", Hash: "secret-for-admin-test"}}); err != nil {
		t.Fatal(err)
	}
	app := adminTestPanel(t, dir)
	getDevices := func() []any { return adminRequest(t, app, "GET", "/cli/devices", "", 200)["devices"].([]any) }
	list := getDevices()
	if len(list) != 1 || list[0].(map[string]any)["id"] != "device01" || list[0].(map[string]any)["state"] != "unknown" {
		t.Fatal(list)
	}
	adminRequest(t, app, "POST", "/cli/revoke", `{"id":""}`, 400)
	if r := adminRequest(t, app, "POST", "/cli/revoke", `{"id":"absent-device"}`, 200); r["revoked"] != false {
		t.Fatal("reported removal of unknown device")
	}
	got := adminRequest(t, app, "POST", "/cli/revoke", `{"id":"device01"}`, 200)
	if got["revoked"] != true || len(getDevices()) != 0 {
		t.Fatal(got)
	}
}
