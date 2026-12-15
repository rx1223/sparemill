package apps

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/worker"
)

func TestRunnerNativeResourceSaveDetectsExternalEdit(t *testing.T) {
	ctx := context.Background()
	a := &runnerApp{ctx: ctx, dir: t.TempDir(), prefs: runnerPrefs{Name: "not-part-of-revision", Resources: worker.Resources{ReserveCPUs: 1, ReserveMemoryMiB: 1024}}}
	p := &runnerPanel{app: a}
	revision := func() string {
		t.Helper()
		snapshot, _ := p.DesktopSnapshot("en")
		b, err := json.Marshal(snapshot)
		if err != nil {
			t.Fatal(err)
		}
		var view struct {
			Revision string `json:"reserve_revision"`
		}
		if err = json.Unmarshal(b, &view); err != nil || view.Revision == "" || strings.Contains(view.Revision, a.prefs.Name) {
			t.Fatal("missing or unsafe resource revision")
		}
		return view.Revision
	}
	fields := map[string]string{"cpu": "1", "memory_mib": "512", "revision": revision()}
	// An independent update between the last desktop refresh and the click.
	updated := a.prefs
	updated.MaxRunners = 2
	if err := a.save(updated); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DesktopAction(ctx, "reserve", fields, "en"); err == nil || !strings.Contains(err.Error(), "changed elsewhere") {
		t.Fatal("a stale setting saved without review")
	}
	if a.prefs.Resources != updated.Resources {
		t.Fatal("stale edit partially applied")
	}
	fields["revision"] = revision()
	a.status = worker.Status{State: "working", ActiveVMs: 1}
	if _, err := p.DesktopAction(ctx, "reserve", fields, "en"); err != nil {
		t.Fatal(err)
	}
	if a.prefs.ReserveMemoryMiB != 512 || a.prefs.MaxRunners != 2 {
		t.Fatal("merged preference edit failed")
	}
}

func TestRunnerNativeConnectionCheckCoalescesDuringSharing(t *testing.T) {
	a := &runnerApp{ctx: context.Background(), phase: "share", stateChanged: make(chan struct{}, 1), activeLeases: map[string]string{"lease": "team"}}
	p := &runnerPanel{app: a}
	for i := 0; i < 2; i++ {
		if _, err := p.DesktopAction(a.ctx, "check-connections", nil, "en"); err != nil {
			t.Fatal(err)
		}
	}
	if len(a.stateChanged) != 1 || a.phase != "share" || a.activeFor("team") != 1 {
		t.Fatal("connection check missed the heartbeat loop or interrupted the worker")
	}
}

func TestRunnerNativeShortPauseAndEarlyResume(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if err := os.WriteFile(filepath.Join(dir, "multipass"), []byte("#!/bin/sh\necho '{\"list\":[]}'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	resumed := make(chan error, 1)
	a := &runnerApp{
		dir: dir, ctx: ctx, phase: "share", drain: make(chan struct{}),
		prefs: runnerPrefs{Token: "test", CoordinatorURL: "https://example.invalid", Name: "test"},
		host: runnerHost{run: func(ctx context.Context, cfg worker.Config, _ worker.Client, _ func(worker.Status)) error {
			resumed <- cfg.OnReady()
			<-ctx.Done()
			return nil
		}},
	}
	defer func() { cancel(); a.wg.Wait() }()
	panel := &runnerPanel{app: a}
	perform := func(command string, fields map[string]string) {
		t.Helper()
		if _, err := panel.DesktopAction(ctx, command, fields, "en"); err != nil {
			t.Fatal(err)
		}
	}
	perform("pause", map[string]string{"for": "15m"})
	if a.prefs.ResumeAt == nil || time.Until(*a.prefs.ResumeAt) < 14*time.Minute || a.phase != "drain" || panel.MenuState().CanStart {
		t.Fatal("worker must finish before resuming")
	}
	a.phase = "" // simulated worker has drained and released the host lock
	if !panel.MenuState().CanStart {
		t.Fatal("an early resume should be available")
	}
	perform("start", nil)
	select {
	case err := <-resumed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("worker never became ready")
	}
	if status := a.snapshot(); status.ResumeAt != nil || status.State != "accepting" {
		t.Fatal("timer survived early resume")
	}
}
