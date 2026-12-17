package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/rx1223/sparemill/internal/worker"
)

func TestMenuPausesThroughTheWorkerDrain(t *testing.T) {
	a := &runnerApp{
		prefs: runnerPrefs{Token: "test-only-device-credential"},
		phase: "share", status: worker.Status{State: "working"}, drain: make(chan struct{}),
	}
	panel := &runnerPanel{ServeMux: http.NewServeMux(), app: a}
	if state := panel.MenuState(); !state.CanPause || state.Label != "正在准备运行环境" {
		t.Fatal(state)
	}
	if err := panel.SharingFromMenu("pause"); err != nil {
		t.Fatal(err)
	}
	if err := panel.SharingFromMenu("pause"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-a.drain:
	default:
		t.Fatal("menu did not drain the current worker")
	}
	state := panel.MenuState()
	if state.CanPause || state.Label != "当前任务收尾后暂停" {
		t.Fatal(state)
	}
	wire, err := json.Marshal(state)
	if err != nil || bytes.Contains(wire, []byte(a.prefs.Token)) {
		t.Fatal("menu should receive only the display state")
	}
	a.phase = ""
	if state := panel.MenuState(); state.CanPause || state.Label != "已暂停" {
		t.Fatal(state)
	}
}

func TestMenuShowsAndCancelsScheduledResume(t *testing.T) {
	a := &runnerApp{ctx: context.Background(), dir: t.TempDir(), prefs: runnerPrefs{Token: "fixture"},
		phase: "share", drain: make(chan struct{})}
	p := &runnerPanel{app: a}
	if !p.MenuState().CanSetTimer {
		t.Fatal("cannot schedule while sharing")
	}
	if err := p.SharingFromMenu("pause-tomorrow"); err != nil {
		t.Fatal(err)
	}
	s := p.MenuState()
	if a.prefs.ResumeAt == nil || !strings.Contains(s.Label, resumeLabel(a.prefs.ResumeAt)) || !s.CanPause || s.CanSetTimer || s.CanStart {
		t.Fatalf("menu failed to show planned resume while draining: %+v", s)
	}
	a.phase = ""
	if !p.MenuState().CanStart {
		t.Fatal("employee cannot resume early")
	}
	if err := p.SharingFromMenu("pause"); err != nil {
		t.Fatal(err)
	}
	if a.prefs.ResumeAt != nil || p.MenuState().CanPause {
		t.Fatal("manual pause did not cancel timed resume")
	}
}

func TestRunnerMenuHidesTimerWhenLastTeamPaused(t *testing.T) {
	a := &runnerApp{ctx: context.Background(), dir: t.TempDir(), phase: "share", drain: make(chan struct{}),
		prefs: runnerPrefs{Token: "test", CoordinatorURL: "https://example.invalid"}}
	p := &runnerPanel{app: a}
	loginAction(t, p, "connection", map[string]string{"id": legacyTeamID, "action": "pause"})
	if m := p.MenuState(); m.CanSetTimer || !m.CanPause || m.CanStart {
		t.Fatal("all teams paused must leave only manual pause available", m)
	}
	s, _ := p.DesktopSnapshot("en")
	body, err := json.Marshal(s)
	requireOK(t, err)
	if !bytes.Contains(body, []byte(`"can_set_timer":false`)) || !bytes.Contains(body, []byte(`"can_pause":true`)) {
		t.Fatal("desktop timer visibility differs from menu")
	}
	loginAction(t, p, "connection", map[string]string{"id": legacyTeamID, "action": "resume"})
	if !p.MenuState().CanSetTimer {
		t.Fatal("timer did not return after resuming a team")
	}
}
