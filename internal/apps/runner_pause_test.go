package apps

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/store"
	"github.com/rx1223/sparemill/internal/worker"
)

func TestTomorrowPauseUsesLocalCalendar(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 3, 7, 9, 0, 0, 0, loc)
	at, err := pauseDeadline(now, "", "tomorrow")
	if err != nil || at.In(loc).Hour() != 9 || at.Sub(now) != 23*time.Hour {
		t.Fatalf("unexpected spring-forward deadline: %v, %v", at, err)
	}
}

func TestTimedPausePersistsWhileDrainingAndCanBeCancelled(t *testing.T) {
	dir := t.TempDir()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/heartbeat" {
			t.Errorf("unexpected device request: %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer api.Close()
	a := &runnerApp{ctx: context.Background(), dir: dir, phase: "share", drain: make(chan struct{}),
		prefs: runnerPrefs{Name: "test", Token: "fixture", CoordinatorURL: api.URL}}
	if w := runnerRequest(a.action(a.pause), "POST", "/pause", url.Values{"for": {"1h"}}); w.Code != 303 {
		t.Fatalf("panel pause: %d", w.Code)
	}
	want := a.prefs.ResumeAt
	if want == nil || time.Until(*want) < 59*time.Minute || a.phase != "drain" || a.ctx.Err() != nil {
		t.Fatal("timed pause failed to keep the current job while recording its deadline")
	}
	select {
	case <-a.drain:
	default:
		t.Fatal("still accepting new work")
	}
	h, stop, err := Runner(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	s := runnerResult(t, runnerCommand(h, "GET", "/cli/status", ""))
	if s.ResumeAt == nil || !s.ResumeAt.Equal(*want) {
		t.Fatal("saved pause was lost on restart")
	}
	if page := runnerRequest(h, "GET", "/", nil).Body.String(); !strings.Contains(page, resumeLabel(want)) {
		t.Fatal("employee cannot see planned resume time")
	}
	s = runnerResult(t, runnerCommand(h, "POST", "/cli/pause", ""))
	if s.ResumeAt != nil {
		t.Fatal("ordinary pause retained timed consent")
	}
	var persisted runnerPrefs
	if err := store.Load(filepath.Join(dir, "runner.json"), &persisted); err != nil || persisted.ResumeAt != nil {
		t.Fatal("cancellation was lost on disk", err)
	}
	if w := runnerCommand(h, "POST", "/cli/pause", `{"for":"1m"}`); w.Code != 400 {
		t.Fatal("paused device could silently acquire consent to start")
	}
}

func TestOverdueTimedPauseWaitsForRecoveryOnRelaunch(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	probe := "#!/bin/sh\n[ \"$1\" = list ] || exit 1\necho '{\"list\":[]}'\n"
	if err := os.WriteFile(filepath.Join(dir, "multipass"), []byte(probe), 0700); err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer api.Close()
	overdue := time.Now().Add(-time.Minute)
	p := runnerPrefs{Token: "fixture", Name: "test", CoordinatorURL: api.URL, ResumeAt: &overdue}
	if err := store.Save(filepath.Join(dir, "runner.json"), p); err != nil {
		t.Fatal(err)
	}
	var readyToRecover, slotAvailable atomic.Bool
	host := runnerHost{
		recover: func(context.Context, string, worker.Client) error {
			if !readyToRecover.Load() {
				return errors.New("test guest needs recovery")
			}
			return nil
		},
		run: func(ctx context.Context, cfg worker.Config, _ worker.Client, report func(worker.Status)) error {
			if !slotAvailable.Load() {
				return errors.New("test host is busy")
			}
			if err := cfg.OnReady(); err != nil {
				return err
			}
			report(worker.Status{State: "waiting"})
			select {
			case <-ctx.Done():
			case <-cfg.Drain:
			}
			return nil
		},
	}
	h, stop, err := newRunner(context.Background(), dir, host)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	wait := func(state string) runnerSnapshot {
		t.Helper()
		limit := time.Now().Add(5 * time.Second)
		for {
			s := runnerResult(t, runnerCommand(h, "GET", "/cli/status", ""))
			if s.State == state && (state != "accepting" || s.ResumeAt == nil) {
				return s
			}
			if time.Now().After(limit) {
				t.Fatalf("waiting for %s; got %s", state, s.State)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if s := wait("error"); s.ResumeAt == nil {
		t.Fatal("failed recovery consumed timed consent")
	}
	readyToRecover.Store(true)
	if w := runnerRequest(h, "POST", "/recover", nil); w.Code != 303 {
		t.Fatal("recovery retry failed", w.Code)
	}
	limit := time.Now().Add(5 * time.Second)
	for {
		s := runnerResult(t, runnerCommand(h, "GET", "/cli/status", ""))
		if s.State == "paused" && s.ResumeAt != nil && strings.Contains(s.Message, "30 秒后重试") {
			break
		}
		if time.Now().After(limit) {
			t.Fatal("timed pause was lost or did not back off while the slot was busy")
		}
		time.Sleep(10 * time.Millisecond)
	}
	slotAvailable.Store(true)
	a := h.(*runnerPanel).app
	a.mu.Lock()
	a.resumeRetryAt = time.Time{} // Advance the backoff without slowing the test.
	a.changed()
	a.mu.Unlock()
	if s := wait("accepting"); s.ResumeAt != nil {
		t.Fatal("completed resume left a deadline")
	}
	var after runnerPrefs
	if err := store.Load(filepath.Join(dir, "runner.json"), &after); err != nil || after.ResumeAt != nil {
		t.Fatal("completed resume was not consumed durably", err)
	}
}
