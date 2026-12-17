package apps

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
	"github.com/rx1223/sparemill/internal/worker"
)

func TestRunnerHealthIsScopedAndRedacted(t *testing.T) {
	s := runnerSnapshot{Connections: []runnerConnectionView{
		{CoordinatorState: "connected"},
		{CoordinatorState: "access_denied", CoordinatorURL: "https://private.invalid"},
		{CoordinatorState: "unreachable", ConnectionHint: "private error"},
		{CoordinatorState: "unexpected_response", Name: "private device"},
		{CoordinatorState: "access_denied", Paused: true},
		{CoordinatorState: "unreachable", Draining: true},
	}}
	s.VMCapacity = &worker.VMCapacity{Additional: 1, DiskKnown: true, Limit: "disk"}
	s.Health = s.health(time.Time{}, 0)
	if s.Health.Unreachable != 2 || s.Health.Denied != 1 || s.Health.DiskBlocked || strings.Contains(s.diagnostics().text(), "private") {
		t.Fatalf("unexpected health report %s", s.diagnostics().text())
	}
	s.VMCapacity.Additional = 0
	if !s.health(time.Time{}, 0).DiskBlocked {
		t.Fatal("did not detect storage blocking the next VM")
	}
	s.VMCapacity = nil
	s.Activity = protocol.WaitingForDisk
	if !s.health(time.Time{}, 0).DiskBlocked {
		t.Fatal("did not detect the disk gate on a host without a capacity probe")
	}
}

func TestRunnerCleanupBackoffAndManualPause(t *testing.T) {
	for _, mode := range []string{"success", "exhausted", "access denied"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			requireOK(t, store.Save(filepath.Join(root, "active-vm.json"), map[string]any{
				"Name": "localci-" + strings.Repeat("a", 24), "Created": time.Now(), "Marker": strings.Repeat("b", 32),
			}))
			var retries atomic.Int32
			host := runnerHost{
				recover: func(context.Context, string, worker.Client) error {
					if mode == "access denied" {
						return worker.ErrMultipassAccessDenied
					}
					return errors.New("fake temporary failure")
				},
				retryCleanup: func(context.Context, string, worker.Client) error {
					retries.Add(1)
					if mode == "exhausted" {
						return errors.New("fake temporary failure")
					}
					return nil
				},
			}
			h, stop, err := newRunner(context.Background(), root, host)
			requireOK(t, err)
			defer stop()
			a := h.(*runnerPanel).app
			wait := func(state, cleanup string, attempt int) runnerSnapshot {
				t.Helper()
				end := time.Now().Add(4 * time.Second)
				for {
					s := a.snapshot()
					if s.State == state && s.Health.Cleanup == cleanup && s.Health.RetryNumber == attempt {
						return s
					}
					if time.Now().After(end) {
						t.Fatalf("expected %s %s #%d got %s %+v", state, cleanup, attempt, s.State, s.Health)
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
			if mode == "access denied" {
				wait("error", "manual", 0)
				return
			}
			for idx, delay := range cleanupDelays {
				s := wait("error", "scheduled", idx+1)
				if s.Health.RetryAt == nil || s.Health.RetryLimit != 3 || time.Until(*s.Health.RetryAt) < delay-5*time.Second {
					t.Fatalf("incorrect backoff %+v", s.Health)
				}
				w := runnerRequest(h, "GET", "/", nil)
				if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "将自动重试回收") {
					t.Fatalf("missing recovery schedule (%d)", w.Code)
				}
				// An explicit pause must not cancel cleanup or permit a new job.
				requireOK(t, h.(*runnerPanel).SharingFromMenu("pause"))
				a.mu.Lock()
				a.cleanupRetryAt = time.Now().Add(-time.Second)
				a.changed()
				a.mu.Unlock()
				if mode == "success" {
					wait("paused", "", 0)
					if retries.Load() != 1 {
						t.Fatal("cleanup retried after success")
					}
					return
				}
			}
			wait("error", "manual", 0)
			if retries.Load() != 3 {
				t.Fatal("unsafe retry count")
			}
		})
	}
}

func TestRunnerCleanupNeverRacesWorkOrShutdown(t *testing.T) {
	for _, block := range []func(*runnerApp){
		func(a *runnerApp) { a.claiming = true },
		func(a *runnerApp) { a.activeLeases = map[string]string{"job": "one"} },
		func(a *runnerApp) { a.status.RunningCount = 1 },
		func(a *runnerApp) { a.status.WarmVMs = 1 },
		func(a *runnerApp) { a.status.ActiveVMs = 1 },
		func(a *runnerApp) { a.phase = "share" },
		func(a *runnerApp) { a.phase = "recover" },
		func(a *runnerApp) { a.phase = "drain" },
		func(a *runnerApp) { a.updateReady = true },
		func(a *runnerApp) { a.closed = true },
	} {
		a := &runnerApp{ctx: context.Background(), recoveryFailed: true, cleanupRetryAt: time.Now().Add(-time.Second), host: runnerHost{retryCleanup: worker.RetryCleanup}}
		if !a.cleanupDueLocked(time.Now()) {
			t.Fatal("missing idle retry")
		}
		block(a)
		if a.cleanupDueLocked(time.Now()) {
			t.Fatal("retry during work or shutdown")
		}
	}
}
