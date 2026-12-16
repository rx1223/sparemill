package apps

import (
	"context"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rx1223/sparemill/internal/store"
	"github.com/rx1223/sparemill/internal/worker"
)

func TestLiveResourceEditsReachCurrentWorkerAndPersist(t *testing.T) {
	a := &runnerApp{ctx: context.Background(), dir: t.TempDir(), phase: "share",
		prefs: runnerPrefs{Name: "employee", Token: "test"}, status: worker.Status{State: "working"}, drain: make(chan struct{})}
	cli := http.HandlerFunc(a.cli)
	cfg := worker.Config{Resources: a.currentResources}
	got := runnerResult(t, runnerCommand(cli, "POST", "/cli/reserve", `{"cpu":1,"memory_mib":1024,"idle_only":true,"only_on_ac":true,"schedule":"weekdays@18:00-08:00"}`))
	if got.State != "working" || got.Schedule != "weekdays@18:00-08:00" || !got.IdleOnly || !got.OnlyOnAC {
		t.Fatal(got.State, got.Schedule, got.IdleOnly, got.OnlyOnAC)
	}
	// A legacy form may submit just the reservation. An omitted admission
	// option must keep its saved value.
	form := url.Values{"cpus": {"0"}, "memoryGiB": {"0.5"}}
	if w := runnerRequest(a.action(a.settings), "POST", "/settings", form); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code)
	}
	resources := cfg.Resources()
	if resources.ReserveMemoryMiB != 512 || resources.ReserveCPUs != 0 || !resources.IdleOnly || !resources.OnlyOnAC || resources.Window.String() != got.Schedule {
		t.Fatalf("worker reads stale edits: %+v", resources)
	}
	if w := runnerCommand(cli, "POST", "/cli/reserve", `{"cpu":1,"memory_mib":0,"schedule":"daily@00:00-00:00"}`); w.Code != http.StatusBadRequest || cfg.Resources() != resources {
		t.Fatal("invalid schedule partially changed the settings")
	}
	a.phase = "drain"
	recorder := runnerCommand(cli, "POST", "/cli/reserve", `{"cpu":1,"memory_mib":1024,"schedule":"off","idle_only":false}`)
	got = runnerResult(t, recorder)
	if got.State != "draining" || got.IdleOnly || !got.OnlyOnAC || got.Schedule != "off" {
		t.Fatal(got.State, got.Schedule)
	}
	var saved runnerPrefs
	if err := store.Load(filepath.Join(a.dir, "runner.json"), &saved); err != nil || saved.Token != a.prefs.Token || saved.Resources != cfg.Resources() {
		t.Fatal("latest settings not persisted", err)
	}
	form.Set("scheduleDays", "daily")
	form.Set("scheduleStart", "18:00")
	form.Set("scheduleEnd", "22:00")
	form.Set("idleOnly", "on")
	w := runnerRequest(a.action(a.settings), "POST", "/settings", form)
	if w.Code != http.StatusSeeOther || cfg.Resources().Window.String() != "daily@18:00-22:00" || !cfg.Resources().IdleOnly {
		t.Fatal("panel did not save availability while draining")
	}
	panel := runnerCommand(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.render(w, 200, "", "") }), "GET", "/", "")
	if panel.Header().Get("Refresh") != "" || !strings.Contains(panel.Body.String(), "保存资源设置") || strings.Contains(panel.Body.String(), "暂停并等待当前任务结束后即可调整") {
		t.Fatal("panel prevented live edits")
	}
}

func TestRunnerSmartSharingPreferences(t *testing.T) {
	a := &runnerApp{ctx: context.Background(), dir: t.TempDir(), phase: "share",
		prefs:            runnerPrefs{Name: "Device", Token: "fixture", Resources: worker.Resources{OnlyOnAC: true}},
		status:           worker.Status{State: "working", ActiveVMs: 1, AllocatedCPUs: 2, AllocatedMemoryMiB: 3072},
		resourcesChanged: make(chan struct{}, 1), drain: make(chan struct{})}
	initial := a.snapshot()
	if initial.SmartSharing || initial.SmartSupported != worker.SmartSupported() {
		t.Fatal("legacy profiles must preserve Fixed mode")
	}
	original := initial.reserveRevision()
	panel := &runnerPanel{app: a}
	fields := map[string]string{"cpu": "0", "memory_mib": "0", "smart_sharing": "invalid", "revision": original}
	if _, err := panel.DesktopAction(a.ctx, "reserve", fields, "en"); err == nil || a.currentResources().SmartSharing {
		t.Fatal("invalid native sharing preference accepted")
	}
	fields["smart_sharing"] = "true"
	_, err := panel.DesktopAction(a.ctx, "reserve", fields, "en")
	if !worker.SmartSupported() {
		if err == nil || a.currentResources().SmartSharing {
			t.Fatal("enabled unsupported mode")
		}
		return
	}
	if err != nil || !a.currentResources().SmartSharing || len(a.resourcesChanged) != 1 {
		t.Fatal("Smart Sharing did not reach worker", err)
	}
	if _, err := panel.DesktopAction(a.ctx, "reserve", fields, "en"); err == nil {
		t.Fatal("stale mode revision accepted")
	}
	// Older clients can change unrelated settings without reverting the mode.
	cli := http.HandlerFunc(a.cli)
	s := runnerResult(t, runnerCommand(cli, "POST", "/cli/reserve", `{"cpu":0,"memory_mib":0}`))
	if !s.SmartSharing || s.State != "working" || s.LocalActivity.AllocatedCPU != 2 || s.LocalActivity.AllocatedMemoryMiB != 3072 {
		t.Fatal("mode or running job changed during legacy CLI edit")
	}
	form := url.Values{"cpus": {"0"}, "memoryGiB": {"0"}}
	submit := func() int { return runnerRequest(a.action(a.settings), "POST", "/settings", form).Code }
	if submit() != 303 || !a.currentResources().SmartSharing {
		t.Fatal("legacy browser edit reset Smart Sharing")
	}
	form.Set("smart_sharing", "invalid")
	if submit() != 400 || !a.currentResources().SmartSharing {
		t.Fatal("accepted invalid browser sharing mode")
	}
	form.Set("smart_sharing", "false")
	if submit() != 303 || a.currentResources().SmartSharing {
		t.Fatal("failed to save Fixed mode")
	}
	runnerResult(t, runnerCommand(cli, "POST", "/cli/reserve", `{"cpu":0,"memory_mib":0,"smart_sharing":true}`))
	var saved runnerPrefs
	requireOK(t, store.Load(filepath.Join(a.dir, "runner.json"), &saved))
	if !saved.SmartSharing || !saved.OnlyOnAC || saved.Token != "fixture" {
		t.Fatal("preferences or pairing lost")
	}
	select {
	case <-a.drain:
		t.Fatal("sharing preference interrupted the current job")
	default:
	}
}
