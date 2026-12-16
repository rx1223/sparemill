package apps

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/localui"
	"github.com/rx1223/sparemill/internal/worker"
)

func TestLocalActivityLifecycle(t *testing.T) {
	start := time.Date(2026, 1, 2, 15, 0, 0, 0, time.UTC)
	now := start.Add(2*time.Hour + 3*time.Minute + 4*time.Second + 900*time.Millisecond)
	s := worker.Status{State: "working", AllocatedCPUs: 6, AllocatedMemoryMiB: 16384}
	prep := localRunnerActivity("share", s, now)
	if prep.Stage != "preparing" || prep.RunningCount != 0 || prep.StartedAt != "" || prep.AllocatedCPU != 6 || prep.AllocatedMemoryLabel() != "16 GiB" {
		t.Fatal(prep)
	}
	s.RunnerStartedAt = start
	for _, phase := range []string{"share", "drain"} {
		v := localRunnerActivity(phase, s, now)
		if v.Stage != "running" || v.RunningCount != 1 || v.MaxRunners != 1 || v.ElapsedSeconds != 7384 || v.ElapsedLabel() != "02:03:04" || v.StartedAt != "2026-01-02T15:00:00Z" {
			t.Fatal(phase, v)
		}
	}
	if v := localRunnerActivity("share", s, start.Add(-time.Hour)); v.ElapsedSeconds != 0 {
		t.Fatal(v)
	}
	for _, item := range []struct{ phase, state, want string }{
		{"share", "cleanup", "cleaning"}, {"drain", "cleanup", "cleaning"}, {"recover", "", "cleaning"},
		{"share", "waiting", "idle"}, {"share", "error", "idle"}, {"", "working", "idle"},
	} {
		s.State = item.state
		v := localRunnerActivity(item.phase, s, now)
		if v != (localui.RunnerActivity{Stage: item.want, MaxRunners: 1}) {
			t.Fatal(item, v)
		}
	}
}

func TestLocalActivitySurfaces(t *testing.T) {
	start := time.Now().Add(-70 * time.Second)
	a := &runnerApp{phase: "share", prefs: runnerPrefs{Name: "Local device", Token: "private-credential", CoordinatorURL: "https://example.invalid"}, activeLeases: map[string]string{"team/legacy/test": legacyTeamID},
		status: worker.Status{State: "working", AllocatedCPUs: 4, AllocatedMemoryMiB: 1537, RunnerStartedAt: start}}
	panel := &runnerPanel{app: a}
	assertActivity := func(v localui.RunnerActivity) {
		t.Helper()
		if v.RunningCount != 1 || v.MaxRunners != 1 || v.AllocatedCPU != 4 || v.AllocatedMemoryLabel() != "1537 MiB" || v.ElapsedSeconds < 70 || v.StartedAt != start.UTC().Format(time.RFC3339Nano) {
			t.Fatal(v)
		}
		data, _ := json.Marshal(v)
		var fields map[string]any
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		for k := range fields {
			switch k {
			case "stage", "running_count", "max_runners", "warm_vms", "warm_ready", "elapsed_seconds", "started_at", "allocated_cpu", "allocated_memory_mib":
			default:
				t.Fatalf("unexpected activity data: %s", k)
			}
		}
	}
	assertActivity(*panel.MenuState().LocalActivity)
	status, _ := panel.DesktopSnapshot("en")
	data, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	var desktop runnerSnapshot
	if err := json.Unmarshal(data, &desktop); err != nil {
		t.Fatal(err)
	}
	assertActivity(desktop.LocalActivity)
	w := httptest.NewRecorder()
	a.cli(w, httptest.NewRequest(http.MethodGet, "/cli/status", nil))
	assertActivity(runnerResult(t, w).LocalActivity)
	w = httptest.NewRecorder()
	a.render(w, http.StatusOK, "", "")
	html := w.Body.String()
	for _, match := range []string{"1 / 1", "4 vCPU", "1537 MiB", `role="timer"`} {
		if !strings.Contains(html, match) {
			t.Errorf("missing %s", match)
		}
	}
	a.status = worker.Status{State: "cleanup"}
	if v := panel.MenuState().LocalActivity; v.RunningCount != 0 || v.StartedAt != "" {
		t.Fatal(v)
	}
	w = httptest.NewRecorder()
	a.render(w, http.StatusOK, "", "")
	if strings.Contains(w.Body.String(), `role="timer"`) {
		t.Fatal("timer survived cleanup")
	}
}
