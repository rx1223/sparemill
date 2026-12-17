package apps

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/store"
	"github.com/rx1223/sparemill/internal/worker"
)

func loginAction(t *testing.T, panel *runnerPanel, cmd string, fields map[string]string) {
	t.Helper()
	_, err := panel.DesktopAction(context.Background(), cmd, fields, "en")
	requireOK(t, err)
}

func TestRunnerLoginPolicy(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	a := &runnerApp{ctx: ctx, dir: dir}
	p := &runnerPanel{app: a}
	enable := map[string]string{"enabled": "true"}
	if _, err := p.DesktopAction(ctx, "login-policy", enable, "en"); err == nil {
		t.Fatal("unpaired machine opted into sharing")
	}

	team := newTeamFixture(t, "one")
	a.prefs = runnerPrefs{Token: team.token, CoordinatorURL: team.URL}
	for _, invalid := range []map[string]string{nil, {"enabled": "1"}} {
		if _, err := p.DesktopAction(ctx, "login-policy", invalid, "en"); err == nil {
			t.Fatal("invalid policy accepted")
		}
	}
	check := func(want bool) {
		t.Helper()
		status, _ := p.DesktopSnapshot("en")
		data, err := json.Marshal(status)
		requireOK(t, err)
		var out map[string]any
		requireOK(t, json.Unmarshal(data, &out))
		if out["share_at_login"] != want {
			t.Fatalf("share_at_login = %v, want %v", out["share_at_login"], want)
		}
	}
	check(false)
	loginAction(t, p, "login-start", nil)
	if _, pending := a.nextResumeLocked(); pending {
		t.Fatal("login started without consent")
	}
	loginAction(t, p, "login-policy", enable)
	check(true)
	if _, pending := a.nextResumeLocked(); pending {
		t.Fatal("enabling also started sharing")
	}
	loginAction(t, p, "login-start", nil)
	if !p.MenuState().CanPause {
		t.Fatal("cannot cancel pending login")
	}
	loginAction(t, p, "login-policy", map[string]string{"enabled": "false"})
	check(false)
	if _, pending := a.nextResumeLocked(); pending {
		t.Fatal("disabled login is still pending")
	}

	loginAction(t, p, "login-policy", enable)
	loginAction(t, p, "connection", map[string]string{"id": legacyTeamID, "action": "pause"})
	loginAction(t, p, "login-start", nil)
	if _, pending := a.nextResumeLocked(); pending {
		t.Fatal("login bypassed team pause")
	}
	check(true)
	loginAction(t, p, "connection", map[string]string{"id": legacyTeamID, "action": "resume"})
	loginAction(t, p, "login-start", nil)
	loginAction(t, p, "connection", map[string]string{"id": legacyTeamID, "action": "disconnect"})
	check(false)
	if a.resumePendingLocked() {
		t.Fatal("disconnect kept pending login")
	}
	var after runnerPrefs
	requireOK(t, store.Load(filepath.Join(dir, "runner.json"), &after))
	if after.ShareAtLogin || after.Token != "" {
		t.Fatal("last disconnect retained consent or pairing")
	}
}

func TestRunnerLoginWaitsForRecovery(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	requireOK(t, os.WriteFile(filepath.Join(dir, "multipass"), []byte("#!/bin/sh\n[ \"$1\" = list ] || exit 1\necho '{\"list\":[]}'\n"), 0700))
	team, paused := newTeamFixture(t, "active"), newTeamFixture(t, "paused")
	prefs := runnerPrefs{Resources: worker.Resources{MaxRunners: 2, ReserveCPUs: 2, OnlyOnAC: true, IdleOnly: true}}
	prefs.setTeams([]runnerTeam{
		{ID: "active", CoordinatorURL: team.URL, Token: team.token},
		{ID: "paused", CoordinatorURL: paused.URL, Token: paused.token, Paused: true},
	})
	path := filepath.Join(dir, "runner.json")
	requireOK(t, store.Save(path, prefs))
	initial := &runnerPanel{app: &runnerApp{ctx: context.Background(), dir: dir, prefs: prefs}}
	loginAction(t, initial, "login-policy", map[string]string{"enabled": "true"})

	recovered := make(chan struct{})
	started := make(chan worker.Config, 2)
	var runs atomic.Int32
	host := runnerHost{
		recover: func(ctx context.Context, _ string, _ worker.Client) error {
			select {
			case <-recovered:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
		run: func(ctx context.Context, cfg worker.Config, _ worker.Client, _ func(worker.Status)) error {
			runs.Add(1)
			if cfg.OnReady != nil {
				if err := cfg.OnReady(); err != nil {
					return err
				}
			}
			select {
			case started <- cfg:
			case <-ctx.Done():
				return ctx.Err()
			}
			select {
			case <-cfg.Drain:
			case <-ctx.Done():
			}
			return nil
		},
	}
	h, stop, err := newRunner(context.Background(), dir, host)
	requireOK(t, err)
	defer stop()
	p := h.(*runnerPanel)
	if !p.app.snapshot().ShareAtLogin || p.MenuState().CanPause {
		t.Fatal("ordinary relaunch started sharing or lost consent")
	}
	loginAction(t, p, "login-start", nil)
	loginAction(t, p, "login-start", nil)
	if !p.MenuState().CanPause || p.app.snapshot().State != "recovering" || runs.Load() != 0 {
		t.Fatal("login must queue behind recovery")
	}
	close(recovered)
	select {
	case cfg := <-started:
		if cfg.Resources() != prefs.Resources || !p.app.snapshot().Connections[1].Paused {
			t.Fatal("login changed local restrictions")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("not resumed after recovery")
	}
	loginAction(t, p, "login-start", nil)
	loginAction(t, p, "pause-hour", nil)
	loginAction(t, p, "login-start", nil)
	s := p.app.snapshot()
	if !s.ShareAtLogin || s.ResumeAt == nil || time.Until(*s.ResumeAt) < 59*time.Minute {
		t.Fatal("login overrode timed pause")
	}
	// Advance only the saved deadline. The regular resume loop must start
	// exactly one new worker and retain next login's consent.
	a := p.app
	a.actions.Lock()
	a.mu.Lock()
	overdue := time.Now().Add(-time.Minute)
	saved := a.prefs
	saved.ResumeAt = &overdue
	err = a.saveLocked(saved)
	a.mu.Unlock()
	a.actions.Unlock()
	requireOK(t, err)
	select {
	case <-started:
		if s := a.snapshot(); !s.ShareAtLogin || s.ResumeAt != nil || runs.Load() != 2 {
			t.Fatal("timer failed to resume once with login policy intact")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timer did not resume")
	}
	if s := runnerResult(t, runnerCommand(h, "POST", "/cli/pause", "")); s.ShareAtLogin || s.ResumeAt != nil {
		t.Fatal("CLI pause did not revoke auto starts")
	}
	var after runnerPrefs
	requireOK(t, store.Load(path, &after))
	if after.ShareAtLogin || after.ResumeAt != nil || runs.Load() != 2 {
		t.Fatal("pause not durable or duplicate start")
	}
}

func TestRunnerLoginRespectsUpdateAndTimer(t *testing.T) {
	a := &runnerApp{dir: t.TempDir(), ctx: context.Background(), prefs: runnerPrefs{Token: "fixture", ShareAtLogin: true}}
	p := &runnerPanel{app: a}
	at := time.Now().Add(time.Hour)
	a.prefs.ResumeAt = &at
	loginAction(t, p, "login-start", nil)
	if next, ok := a.nextResumeLocked(); !ok || next != at || a.resumePendingLocked() {
		t.Fatal("login must not replace a timed pause")
	}
	a.prefs.ResumeAt = nil
	loginAction(t, p, "login-start", nil)
	if _, ready := p.UpdateDrain(true); !ready || !p.UpdateWasSharing() {
		t.Fatal("upgrade dropped pending login")
	}
	if _, ok := a.nextResumeLocked(); ok {
		t.Fatal("started while updating")
	}
	p.UpdateDrain(false)
	requireOK(t, p.ResumeAfterUpdate())
	loginAction(t, p, "login-policy", map[string]string{"enabled": "false"})
	if _, ok := a.nextResumeLocked(); !ok {
		t.Fatal("disabling login cancelled update handoff")
	}
	loginAction(t, p, "login-policy", map[string]string{"enabled": "true"})
	loginAction(t, p, "pause", nil)
	if a.prefs.ShareAtLogin || a.resumePendingLocked() {
		t.Fatal("manual pause retained consent")
	}
}

func TestRunnerAutomaticResumeRetryAndCancel(t *testing.T) {
	for _, mode := range []string{"login", "update"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("PATH", dir)
			probe := filepath.Join(dir, "multipass")
			requireOK(t, os.WriteFile(probe, []byte("#!/bin/sh\nexit 1\n"), 0700))
			ctx, cancel := context.WithCancel(context.Background())
			started := make(chan error, 1)
			a := &runnerApp{ctx: ctx, dir: dir, connection: "unreachable",
				prefs: runnerPrefs{Token: "test", CoordinatorURL: "https://example.invalid", ShareAtLogin: true},
				host: runnerHost{run: func(ctx context.Context, cfg worker.Config, _ worker.Client, _ func(worker.Status)) error {
					started <- cfg.OnReady()
					<-ctx.Done()
					return nil
				}}}
			defer func() { cancel(); a.wg.Wait() }()
			p := &runnerPanel{app: a}
			queue := func() {
				if mode == "login" {
					loginAction(t, p, "login-start", nil)
				} else {
					requireOK(t, p.ResumeAfterUpdate())
				}
			}
			queue()
			if state := p.MenuState(); !state.ResumePending || state.ResumeRetryAt != nil || state.Label != "等待自动恢复共享" {
				t.Fatal("new resume not distinguished from a manual pause", state)
			}
			if _, err := p.DesktopAction(ctx, "retry-resume", nil, "en"); err == nil {
				t.Fatal("unavailable runtime reported as running")
			}
			state := p.MenuState()
			if !state.ResumePending || state.ResumeRetryAt == nil || time.Until(*state.ResumeRetryAt) < 25*time.Second ||
				!state.CanPause || !state.CanStart || state.CanSetTimer || state.Label != "等待重试恢复共享" {
				t.Fatal("expected a cancellable retry", state)
			}
			s, _ := p.DesktopSnapshot("en")
			data, err := json.Marshal(s)
			requireOK(t, err)
			var view struct {
				Pending bool       `json:"resume_pending"`
				Retry   *time.Time `json:"resume_retry_at"`
				Reason  string     `json:"resume_reason"`
			}
			requireOK(t, json.Unmarshal(data, &view))
			if !view.Pending || view.Retry == nil || !view.Retry.Equal(*state.ResumeRetryAt) ||
				!strings.Contains(view.Reason, "Multipass") || strings.Contains(view.Reason, "30") {
				t.Fatal("desktop did not receive the retry deadline and a separate cause", view)
			}
			loginAction(t, p, "cancel-resume", nil)
			if state = p.MenuState(); state.ResumePending || state.ResumeRetryAt != nil || state.CanPause ||
				!state.ShareAtLogin || !a.prefs.ShareAtLogin || a.status.Message != "" || state.Label != "已暂停" {
				t.Fatal("cancelling this attempt changed consent or retained the warning", state)
			}
			requireOK(t, os.WriteFile(probe, []byte("#!/bin/sh\necho '{\"list\":[]}'\n"), 0700))
			if _, pending := a.nextResumeLocked(); pending || p.SharingFromMenu("retry-resume") == nil || a.phase != "" {
				t.Fatal("a cancelled attempt can still start sharing after recovery")
			}
			// A subsequent login or update can still resume. Retrying now
			// bypasses the backoff and consumes that new request exactly once.
			queue()
			a.delayResume(context.DeadlineExceeded)
			requireOK(t, p.SharingFromMenu("retry-resume"))
			select {
			case err := <-started:
				requireOK(t, err)
			case <-time.After(3 * time.Second):
				t.Fatal("immediate retry did not start the worker")
			}
			if state = p.MenuState(); state.ResumePending || !state.CanSetTimer || !a.prefs.ShareAtLogin {
				t.Fatal("pending state survived a successful start")
			}
		})
	}
}
