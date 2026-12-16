package apps

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/store"
	"github.com/rx1223/sparemill/internal/worker"
)

func TestRunnerWarmSettings(t *testing.T) {
	a := &runnerApp{ctx: context.Background(), dir: t.TempDir(), prefs: runnerPrefs{Name: "Test device", Token: "fixture", Resources: worker.Resources{IdleOnly: true}}}
	panel := &runnerPanel{app: a}
	if s := a.snapshot(); s.MaxRunners != 1 || s.WarmPool != 0 {
		t.Fatal("Legacy profiles must not prewarm")
	}
	reserve := func(body string) *httptest.ResponseRecorder {
		return runnerCommand(http.HandlerFunc(a.cli), "POST", "/cli/reserve", body)
	}
	for _, bad := range []string{
		`{"cpu":0,"memory_mib":0,"warm_pool":2}`,
		`{"cpu":0,"memory_mib":0,"max_runners":4,"warm_pool":5}`,
		`{"cpu":0,"memory_mib":0,"warm_pool":-1}`,
		`{"cpu":0,"memory_mib":0,"warm_pool":0.5}`,
	} {
		if w := reserve(bad); w.Code != 400 || a.prefs.WarmPool != 0 || a.prefs.MaxRunners != 0 {
			t.Fatalf("accepted invalid settings %s", bad)
		}
	}
	s := runnerResult(t, reserve(`{"cpu":0,"memory_mib":0,"max_runners":4,"warm_pool":4}`))
	if s.WarmPool != 4 || s.MaxRunners != 4 || !s.IdleOnly {
		t.Fatal("CLI setting not saved")
	}
	if w := reserve(`{"cpu":0,"memory_mib":0,"max_runners":1,"warm_pool":4}`); w.Code != 400 || a.prefs.MaxRunners != 4 {
		t.Fatal("conflicting explicit values must fail atomically")
	}
	if s := runnerResult(t, reserve(`{"cpu":0,"memory_mib":0,"max_runners":2}`)); s.WarmPool != 2 {
		t.Fatal("implicit target did not clamp")
	}
	a.prefs.Paused = true
	revision := a.snapshot().reserveRevision()
	fields := map[string]string{"cpu": "0", "memory_mib": "0", "revision": revision, "warm_pool": "1"}
	if _, err := panel.DesktopAction(a.ctx, "reserve", fields, "en"); err != nil || a.prefs.WarmPool != 1 {
		t.Fatalf("native setting: %v", err)
	}
	if _, err := panel.DesktopAction(a.ctx, "reserve", fields, "en"); err == nil {
		t.Fatal("accepted a stale warm-only edit")
	}
	for _, value := range []string{"", "bogus", "-1", "3"} {
		if _, err := panel.DesktopAction(a.ctx, "reserve", map[string]string{"cpu": "0", "memory_mib": "0", "warm_pool": value}, "en"); err == nil {
			t.Fatalf("accepted malformed Warm Pool %q", value)
		}
	}
	form := url.Values{"cpus": {"0"}, "memoryGiB": {"0"}, "warm_pool": {"2"}}
	form.Set("revision", revision)
	if w := runnerRequest(a.action(a.settings), "POST", "/settings", form); w.Code != 400 || a.prefs.WarmPool != 1 {
		t.Fatal("browser overwrote a more recent setting")
	}
	form.Set("revision", a.snapshot().reserveRevision())
	if w := runnerRequest(a.action(a.settings), "POST", "/settings", form); w.Code != 303 {
		t.Fatal("browser change failed")
	}
	delete(form, "revision")
	delete(form, "warm_pool")
	if w := runnerRequest(a.action(a.settings), "POST", "/settings", form); w.Code != 303 {
		t.Fatal("old client change failed")
	}
	var p runnerPrefs
	requireOK(t, store.Load(filepath.Join(a.dir, "runner.json"), &p))
	if p.WarmPool != 2 || p.MaxRunners != 2 || p.Token != "fixture" || !p.IdleOnly {
		t.Fatal("partial edit lost preferences")
	}
	if s := runnerResult(t, reserve(`{"cpu":0,"memory_mib":0,"warm_pool":0}`)); s.WarmPool != 0 || s.MaxRunners != 2 {
		t.Fatal("zero must disable prewarming only")
	}
}

func TestRunnerWarmActivity(t *testing.T) {
	a := &runnerApp{ctx: context.Background(), dir: t.TempDir(), phase: "share",
		prefs:  runnerPrefs{Name: "Local device", Token: "fixture", Resources: worker.Resources{MaxRunners: 2, WarmPool: 2}},
		status: worker.Status{State: "waiting", ActiveVMs: 2, WarmVMs: 2, WarmReady: 1, AllocatedCPUs: worker.WarmCPUs * 2, AllocatedMemoryMiB: worker.WarmMemoryMiB * 2}}
	panel := &runnerPanel{app: a}
	m := panel.MenuState()
	if m.ActiveWork != 0 || !m.CanPause || m.LocalActivity.Stage != "idle" || m.LocalActivity.RunningCount != 0 || m.LocalActivity.Warming() != 1 || m.LocalActivity.WarmReady != 1 {
		t.Fatal("idle VM counted as a job", m)
	}
	s := a.snapshot()
	if s.ShareableCPU != 0 || s.ShareableMemoryMiB != 0 || s.LocalActivity.AllocatedCPU != 4 || s.LocalActivity.AllocatedMemoryMiB != 6144 || s.nextAction() != "" {
		t.Fatal("warm allocations must consume headroom without a low-capacity warning", s.nextAction())
	}
	w := httptest.NewRecorder()
	a.render(w, http.StatusOK, "", "")
	for _, match := range []string{`name="warm_pool" min="0" max="2" value="2"`, "台就绪", "台准备中", "0 / 2", "6 GiB"} {
		if !strings.Contains(w.Body.String(), match) {
			t.Errorf("missing %s", match)
		}
	}
	a.phase = "drain"
	if m := panel.MenuState(); m.ActiveWork != 0 || m.LocalActivity.Stage != "cleaning" || m.Label != "正在回收虚拟机" {
		t.Fatal("pausing the pool reported an active job", m)
	}
	a.phase = "share"
	a.status.WarmError = "private internal log"
	data, err := json.Marshal(a.snapshot().LocalActivity)
	if err != nil || strings.Contains(string(data), "private") {
		t.Fatal("raw error exposed")
	}
	for _, code := range []string{"capacity", "image"} {
		a.status.WarmError = code
		if a.snapshot().LocalActivity.WarmError != code {
			t.Fatal("missing warm diagnostic", code)
		}
	}
	zero := 0
	if err := a.reserve(0, 0, admissionEdits{WarmPool: &zero}); err != nil {
		t.Fatal(err)
	}
	if s := a.snapshot(); s.WarmPool != 0 || s.LocalActivity.WarmVMs != 2 || s.LocalActivity.AllocatedCPU != 4 || s.ShareableCPU != 0 {
		t.Fatal("capacity freed before cleanup")
	}
	a.status.State = "working"
	a.status.WarmVMs, a.status.WarmReady = 1, 1
	a.status.RunningCount, a.status.RunnerStartedAt = 1, time.Now().Add(-time.Minute)
	if m := panel.MenuState(); m.ActiveWork != 1 || m.LocalActivity.RunningCount != 1 || m.LocalActivity.ElapsedSeconds < 60 || m.LocalActivity.WarmReady != 1 || m.LocalActivity.AllocatedCPU != 4 {
		t.Fatal("mixed activity wrong", m)
	}
}

func TestWarmPoolUpdateDrain(t *testing.T) {
	a := &runnerApp{phase: "share", prefs: runnerPrefs{Token: "fixture", Resources: worker.Resources{MaxRunners: 2, WarmPool: 2}}, resourcesChanged: make(chan struct{}, 1)}
	panel := runnerPanel{app: a}
	a.status = worker.Status{State: "waiting", ActiveVMs: 2, WarmVMs: 2, WarmReady: 1}
	if active, ready := panel.UpdateDrain(true); active != 0 || ready || a.currentResources().WarmPool != 0 || len(a.resourcesChanged) != 1 {
		t.Fatal("must drain active prewarming without reporting a job")
	}
	a.status = worker.Status{State: "waiting"}
	if _, ready := panel.UpdateDrain(true); !ready {
		t.Fatal("must allow update after cleanup")
	}
	panel.UpdateDrain(false)
	if a.currentResources().WarmPool != 2 {
		t.Fatal("saved target changed during update")
	}
}

func TestWarmPoolUnpairedRecovery(t *testing.T) {
	dir := t.TempDir()
	if err := store.Save(filepath.Join(dir, "active-vm.json"), map[string]string{"Lease": ""}); err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int32
	h, stop, err := newRunner(context.Background(), dir, runnerHost{recover: func(context.Context, string, worker.Client) error {
		if attempts.Add(1) == 1 {
			return errors.New("cleanup failed")
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	p := h.(*runnerPanel)
	wait := func(state string) {
		deadline := time.Now().Add(4 * time.Second)
		for p.app.snapshot().State != state {
			if time.Now().After(deadline) {
				t.Fatal("waiting for " + state)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	wait("error")
	view, _ := p.DesktopSnapshot("en")
	raw, _ := json.Marshal(view)
	var out struct {
		Can bool `json:"can_recover"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || !out.Can {
		t.Fatal("missing cleanup button")
	}
	if _, err := p.DesktopAction(context.Background(), "recover", nil, "en"); err != nil {
		t.Fatal(err)
	}
	wait("paused")
	if attempts.Load() != 2 || p.app.snapshot().Paired {
		t.Fatal("must not require pairing to clean up")
	}
}
