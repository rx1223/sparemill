package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
	"github.com/rx1223/sparemill/internal/worker"
)

// The host loop is simulated. Use the normal desktop actions, worker client,
// authenticated HTTP endpoints and saved preferences across service lifetimes.
func TestRunnerSmartUpdate(t *testing.T) {
	for _, mode := range []string{"idle", "busy", "paused", "timed"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("PATH", dir)
			requireOK(t, os.WriteFile(filepath.Join(dir, "multipass"), []byte("#!/bin/sh\n[ \"$1\" = list ] || exit 1\necho '{\"list\":[]}'\n"), 0700))
			alpha, beta := newTeamFixture(t, "alpha"), newTeamFixture(t, "beta")
			prefs := runnerPrefs{Resources: worker.Resources{ReserveCPUs: 2, ReserveMemoryMiB: 8192, MaxRunners: 3}}
			prefs.setTeams([]runnerTeam{
				{ID: "first", CoordinatorURL: alpha.URL, Token: alpha.token, Name: "First"},
				{ID: "second", CoordinatorURL: beta.URL, Token: beta.token, Name: "Second", Paused: mode != "busy"},
			})
			if mode == "timed" {
				at := time.Now().Add(time.Hour)
				prefs.ResumeAt = &at
			}
			path := filepath.Join(dir, "runner.json")
			requireOK(t, store.Save(path, prefs))
			before, err := os.ReadFile(path)
			requireOK(t, err)

			type session struct {
				router *runnerRouter
				report func(worker.Status)
				drain  <-chan struct{}
			}
			started := make(chan session, 2)
			ctx := context.Background()
			open := func(recoverNow <-chan struct{}) (*runnerPanel, func()) {
				t.Helper()
				h, stop, err := newRunner(ctx, dir, runnerHost{
					recover: func(ctx context.Context, _ string, _ worker.Client) error {
						select {
						case <-recoverNow:
							return nil
						case <-ctx.Done():
							return ctx.Err()
						}
					},
					run: func(ctx context.Context, cfg worker.Config, client worker.Client, report func(worker.Status)) error {
						if cfg.OnReady != nil {
							if err := cfg.OnReady(); err != nil {
								return err
							}
						}
						report(worker.Status{State: "waiting"})
						started <- session{client.(*runnerRouter), report, cfg.Drain}
						select {
						case <-ctx.Done():
						case <-cfg.Drain:
						}
						return nil
					},
				})
				requireOK(t, err)
				t.Cleanup(stop)
				return h.(*runnerPanel), stop
			}
			waitStart := func() session {
				t.Helper()
				select {
				case s := <-started:
					return s
				case <-time.After(3 * time.Second):
					t.Fatal("runner did not start")
					return session{}
				}
			}
			waitPaused := func(p *runnerPanel) {
				t.Helper()
				deadline := time.Now().Add(3 * time.Second)
				for p.app.snapshot().State != "paused" {
					if time.Now().After(deadline) {
						t.Fatal("runner did not return to paused")
					}
					time.Sleep(time.Millisecond)
				}
			}

			immediate := make(chan struct{})
			close(immediate)
			p, stop := open(immediate)
			waitPaused(p)
			sharing := mode == "busy" || mode == "idle"
			var s session
			if sharing {
				requireOK(t, p.SharingFromMenu("start"))
				s = waitStart()
			}
			if mode == "busy" {
				one, err := s.router.Claim(ctx, 2, 4096, "arm64")
				requireOK(t, err)
				two, err := s.router.Claim(ctx, 2, 4096, "arm64")
				requireOK(t, err)
				if one == nil || two == nil || one.ID == two.ID {
					t.Fatal("missing two distinct leases")
				}
				s.report(worker.Status{State: "working", ActiveVMs: 2, RunningCount: 1, RunnerStartedAt: time.Now()})
				if n, ready := p.UpdateDrain(true); n != 2 || ready {
					t.Fatal("missed a starting VM or active job", n, ready)
				}
				if extra, err := s.router.Claim(ctx, 2, 4096, "arm64"); err != nil || extra != nil || alpha.claims.Load() != 1 || beta.claims.Load() != 1 {
					t.Fatal("spare slot admitted new work")
				}
				select {
				case <-s.drain:
					t.Fatal("update stopped the existing worker")
				default:
				}
				requireOK(t, s.router.Renew(ctx, two.ID))
				requireOK(t, s.router.ReportProgress(ctx, one.ID, protocol.VMDeleted))
				requireOK(t, s.router.Finish(ctx, one.ID))
				s.report(worker.Status{State: "cleanup", ActiveVMs: 1})
				if n, ready := p.UpdateDrain(true); n != 1 || ready {
					t.Fatal("last VM cleanup skipped")
				}
				requireOK(t, s.router.ReportProgress(ctx, two.ID, protocol.VMDeleted))
				requireOK(t, s.router.Finish(ctx, two.ID))
				if _, ready := p.UpdateDrain(true); ready {
					t.Fatal("ignored worker cleanup status")
				}
				s.report(worker.Status{State: "waiting"})
			}
			deadline := time.Now().Add(3 * time.Second)
			for {
				n, ready := p.UpdateDrain(true)
				if ready && n == 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("idle runner didn't become restartable", n)
				}
				time.Sleep(time.Millisecond)
			}
			resume := p.UpdateWasSharing()
			if resume != sharing {
				t.Fatal("wrong sharing preference", resume)
			}
			if sharing {
				if extra, err := s.router.Claim(ctx, 2, 4096, "arm64"); err != nil || extra != nil {
					t.Fatal("accepted a claim during restart")
				}
			}
			stop()
			recovered := make(chan struct{})
			next, stopNext := open(recovered)
			if resume {
				requireOK(t, next.ResumeAfterUpdate())
			}
			if next.app.snapshot().State != "recovering" {
				t.Fatal("resumed before startup recovery")
			}
			close(recovered)
			if sharing {
				restarted := waitStart()
				lease, err := restarted.router.Claim(ctx, 2, 4096, "arm64")
				if err != nil || lease == nil {
					t.Fatal("runner could not take work after restart", err)
				}
				requireOK(t, restarted.router.Finish(ctx, lease.ID))
			} else {
				waitPaused(next)
				at := next.app.snapshot().ResumeAt
				if mode == "timed" && (at == nil || !at.Equal(*prefs.ResumeAt)) || mode == "paused" && at != nil {
					t.Fatal("scheduled resume changed")
				}
			}
			stopNext()
			after, err := os.ReadFile(path)
			requireOK(t, err)
			if !bytes.Equal(before, after) {
				t.Fatal("smart update rewrote pairings, timers or limits")
			}
			// A subsequent ordinary launch must never inherit sharing consent.
			last, _ := open(immediate)
			waitPaused(last)
			last.app.mu.Lock()
			pending := last.app.resumeOnUpdate
			last.app.mu.Unlock()
			if pending || len(started) > 0 {
				t.Fatal("consent leaked to a later launch")
			}
			t.Logf("mode=%s alpha=%d beta=%d resumed=%v: settings identical", mode, alpha.finished.Load(), beta.finished.Load(), resume)
		})
	}
}

func TestRunnerSmartUpdateRacingClaim(t *testing.T) {
	claim, reply := make(chan struct{}), make(chan struct{})
	var retired atomic.Bool
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/claim":
			if requests.Add(1) == 1 {
				close(claim)
				select {
				case <-reply:
				case <-r.Context().Done():
					return
				}
			}
			_ = json.NewEncoder(w).Encode(protocol.Lease{ID: "example"})
		case "/v1/finish":
			retired.Store(true)
			w.WriteHeader(204)
		case "/v1/heartbeat":
			var h protocol.Heartbeat
			if json.NewDecoder(r.Body).Decode(&h) != nil || h.State == "available" || h.CapacityKnown {
				t.Error("misreported available capacity")
			}
			w.WriteHeader(204)
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	a := &runnerApp{ctx: ctx, dir: t.TempDir(), phase: "share", prefs: runnerPrefs{CoordinatorURL: srv.URL, Token: "fixture"}}
	p := &runnerPanel{app: a}
	router := &runnerRouter{app: a}
	done := make(chan bool, 1)
	go func() {
		lease, err := router.Claim(ctx, 2, 4096, "x64")
		done <- lease == nil && err == nil
	}()
	select {
	case <-claim:
	case <-ctx.Done():
		t.Fatal("missing claim")
	}
	if _, ready := p.UpdateDrain(true); ready {
		t.Error("raced an in-flight claim")
	}
	a.updatePresence()
	close(reply)
	if !<-done || !retired.Load() {
		t.Fatal("unaccepted registration was not retired")
	}
	if n, ready := p.UpdateDrain(true); !ready || n != 0 {
		t.Fatal("did not finish draining")
	}
	p.UpdateDrain(false)
	p.UpdateDrain(false)
	if lease, err := router.Claim(ctx, 2, 4096, "x64"); err != nil || lease == nil {
		t.Fatal("cancellation did not reopen admission")
	}
}

func TestRunnerSmartUpdateManualPause(t *testing.T) {
	a := &runnerApp{ctx: context.Background(), dir: t.TempDir(), phase: "share", drain: make(chan struct{}), status: worker.Status{State: "working"}, prefs: runnerPrefs{Token: "fixture"}}
	panel := &runnerPanel{app: a}
	if _, ready := panel.UpdateDrain(true); ready {
		t.Fatal("ignored running task")
	}
	requireOK(t, panel.SharingFromMenu("pause"))
	a.status = worker.Status{}
	if _, ready := panel.UpdateDrain(true); ready {
		t.Fatal("ignored worker draining")
	}
	a.phase = ""
	if _, ready := panel.UpdateDrain(true); !ready || panel.UpdateWasSharing() {
		t.Fatal("ignored user pause during drain")
	}
}

func TestRunnerSmartUpdateResumeHonorsInterveningPause(t *testing.T) {
	a := &runnerApp{ctx: context.Background(), dir: t.TempDir(), phase: "recover", prefs: runnerPrefs{Token: "fixture"}}
	panel := &runnerPanel{app: a}
	requireOK(t, panel.ResumeAfterUpdate())
	if !panel.MenuState().CanPause {
		t.Fatal("pending resume cannot be canceled")
	}
	requireOK(t, panel.SharingFromMenu("pause"))
	a.phase = ""
	if _, pending := a.nextResumeLocked(); pending {
		t.Fatal("pause during recovery was lost")
	}
	deadline := time.Now().Add(time.Hour)
	a.prefs.ResumeAt = &deadline
	requireOK(t, panel.ResumeAfterUpdate())
	if at, pending := a.nextResumeLocked(); !pending || !at.Equal(deadline) || a.resumeOnUpdate {
		t.Fatal("update superseded a scheduled pause")
	}
}
