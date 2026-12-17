package localui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/store"
	"github.com/rx1223/sparemill/internal/updatefeed"
)

type upgradeFixture struct {
	menuFixture
	jobs                 int
	busy, sharing, drain bool
	resumed              int
}

func (f *upgradeFixture) UpdateDrain(enable bool) (int, bool) {
	f.drain = enable
	return f.jobs, enable && f.jobs == 0 && !f.busy
}
func (f *upgradeFixture) UpdateWasSharing() bool   { return f.sharing }
func (f *upgradeFixture) ResumeAfterUpdate() error { f.resumed++; return nil }

func TestNativeManualCheckDoesNotDrainUntilInstall(t *testing.T) {
	for _, role := range []string{"runner", "coordinator"} {
		t.Run(role, func(t *testing.T) {
			dir := t.TempDir()
			language, err := newLanguagePreference(dir)
			if err != nil {
				t.Fatal(err)
			}
			gate := &upgradeFixture{menuFixture: menuFixture{MenuState{Role: role}}, jobs: 2}
			version := "99.1.1"
			var actions []updateAction
			u := newDesktopUpdates(context.Background(), role, dir, func(context.Context, string) (*updatefeed.Feed, error) {
				return &updatefeed.Feed{Version: version, URL: "http://127.0.0.1/test"}, nil
			}, func(_ context.Context, _ string, action updateAction) int {
				actions = append(actions, action)
				return 0
			})
			defer u.close()
			h := desktopCommands(gate, language, u, nil)
			run := func(command, v string) MenuState {
				t.Helper()
				data, _ := json.Marshal(desktopRequest{Command: command, Fields: map[string]string{"version": v}})
				w := httptest.NewRecorder()
				h.ServeHTTP(w, httptest.NewRequest("POST", "/cli/desktop", strings.NewReader(string(data))))
				var state MenuState
				if err := json.Unmarshal(w.Body.Bytes(), &state); err != nil {
					t.Fatal(err)
				}
				return state
			}
			run("update-probe", "")
			if check := completedCheck(t, u); check.Candidate != version || check.Staged || check.Automatic || gate.drain ||
				len(actions) != 1 || actions[0] != probeUpdate {
				t.Fatal(check, actions)
			}
			if state := run("refresh", ""); state.UpdateReady || state.UpdateTarget != "" || state.Datasets["updates"].(map[string]any)["candidate"] != version {
				t.Fatal(state)
			}
			if state := run("update-install", "99.2.0"); state.Error == "" || gate.drain {
				t.Fatal("installed a version the user did not select")
			}
			old := version
			version = "99.1.2"
			run("update-install", old)
			if check := completedCheck(t, u); check.Staged || check.Candidate != "" || gate.drain || len(actions) != 1 {
				t.Fatal("feed changed", check)
			}
			run("update-probe", "")
			if completedCheck(t, u).Candidate != version {
				t.Fatal("probe did not refresh")
			}
			run("update-install", version)
			if check := completedCheck(t, u); !check.Staged || !gate.drain || check.Target != version || actions[len(actions)-1] != stageWithAuthorization {
				t.Fatal(check, actions)
			}
			if run("refresh", "").UpdateReady {
				t.Fatal("must wait for active jobs")
			}
			gate.jobs = 0
			if !run("refresh", "").UpdateReady {
				t.Fatal("no idle restart after confirmation")
			}
		})
	}
}

func TestSmartRestart(t *testing.T) {
	for _, role := range []string{"runner", "coordinator"} {
		for _, start := range []string{"idle", "busy"} {
			t.Run(role+"/"+start, func(t *testing.T) {
				dir := t.TempDir()
				language, err := newLanguagePreference(dir)
				if err != nil {
					t.Fatal(err)
				}
				f := &upgradeFixture{menuFixture: menuFixture{MenuState{Role: role}}, sharing: true}
				if start == "busy" {
					f.jobs = 2
				}
				u := newDesktopUpdates(context.Background(), role, dir, func(_ context.Context, r string) (*updatefeed.Feed, error) {
					return &updatefeed.Feed{Version: "99.1.1", URL: "http://127.0.0.1/" + r}, nil
				}, func(context.Context, string, updateAction) int { return 0 })
				defer u.close()
				u.bundle = "/Applications/Test.app"
				h := desktopCommands(f, language, u, nil)
				send := func(cmd string) string {
					t.Helper()
					w := httptest.NewRecorder()
					h.ServeHTTP(w, httptest.NewRequest("POST", "/cli/desktop", strings.NewReader(`{"command":"`+cmd+`"}`)))
					if w.Code != 200 {
						t.Fatal(w.Code)
					}
					return strings.TrimSpace(w.Body.String())
				}
				page := func(action string) {
					t.Helper()
					w := httptest.NewRecorder()
					u.serve(w, httptest.NewRequest("GET", "/updates/status", nil))
					if s := w.Body.String(); !strings.Contains(s, `data-staged="true"`) || !strings.Contains(s, `value="`+action+`"`) {
						t.Fatal(s)
					}
				}
				if start == "busy" {
					updateForm(t, u, "enable")
				} else {
					send("update-check")
				}
				if v := completedCheck(t, u); !v.Staged || v.Target != "99.1.1" {
					t.Fatal(v)
				}
				if !f.drain {
					t.Fatal("accepted work between staging and the next poll")
				}
				for _, cmd := range []string{"refresh", "status"} {
					if msg := send(cmd); !strings.Contains(msg, `"update_target":"99.1.1"`) || strings.Contains(msg, "update_manual") {
						t.Fatal("missing staged reminder", msg)
					}
				}
				if start == "busy" {
					for _, want := range []string{"2", "1"} {
						msg := send("refresh")
						if !f.drain || strings.Contains(msg, "update_ready") || !strings.Contains(msg, "remaining: "+want) {
							t.Fatal(msg)
						}
						f.jobs--
					}
					f.busy = true
					if send("update-restart") != "null" || strings.Contains(send("status"), "update_ready") {
						t.Fatal("exited during cleanup")
					}
					page("later")
					send("update-later")
					if f.drain || send("update-restart") != "null" || strings.Contains(send("status"), "update_target") {
						t.Fatal("postponed update blocked new work or exited")
					}
					page("resume")
					updateForm(t, u, "resume")
					f.busy = false
				}
				if !strings.Contains(send("status"), `"update_ready":true`) || !f.drain {
					t.Fatal("background menu did not request restart")
				}
				f.busy = true
				if send("update-restart") != "null" {
					t.Fatal("skipped final recheck")
				}
				f.busy = false
				var plan updatePlan
				if err := json.Unmarshal([]byte(send("update-restart")), &plan); err != nil || plan.Target != "99.1.1" || (plan.Token != "") != (role == "runner") {
					t.Fatal(plan, err)
				}
				if send("update-restart") != "null" {
					t.Fatal("duplicate restart")
				}
				if err := resumeUpdatedRunner(f, dir, role, u.bundle, plan.Token, plan.Target, time.Now()); err != nil || (f.resumed == 1) != (role == "runner") {
					t.Fatal("handoff failed", err, f.resumed)
				}
			})
		}
	}
}

func TestSmartUpdateLostMenuReleasesDrain(t *testing.T) {
	f := &upgradeFixture{jobs: 1}
	u := newDesktopUpdates(context.Background(), "runner", t.TempDir(), nil, nil)
	defer u.close()
	u.gate = f
	u.view.Staged, u.view.Target = true, "99.0.0"
	u.advance(false)
	if !f.drain {
		t.Fatal("not draining")
	}
	u.mu.Lock()
	u.lastPoll = time.Now().Add(-drainTimeout)
	u.mu.Unlock()
	u.expireDrain()
	if f.drain || !u.view.Postponed {
		t.Fatal("abandoned updater still holding claims")
	}
}

func TestSmartUpdateResumeIsBoundToOneLaunch(t *testing.T) {
	now := time.Now()
	app := "/Applications/SpareMill Runner.app"
	for _, tc := range []struct {
		name, token, version, app string
		delay                     time.Duration
		want                      int
	}{
		{"sharing", "ticket", "1.1.0", app, 0, 1},
		{"ordinary-launch", "", "1.1.0", app, 0, 0},
		{"other-launch", "other", "1.1.0", app, 0, 0},
		{"old-version", "ticket", "1.0.0", app, 0, 0},
		{"different-copy", "ticket", "1.1.0", "/other.app", 0, 0},
		{"stale", "ticket", "1.1.0", app, 3 * time.Minute, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &upgradeFixture{}
			dir := t.TempDir()
			err := store.Save(filepath.Join(dir, resumeFile), resumeTicket{"ticket", "1.1.0", app, now.Add(time.Minute)})
			if err != nil {
				t.Fatal(err)
			}
			if err := resumeUpdatedRunner(f, dir, "runner", tc.app, tc.token, tc.version, now.Add(tc.delay)); err != nil {
				t.Fatal(err)
			}
			if err := resumeUpdatedRunner(f, dir, "runner", app, "ticket", "1.1.0", now); err != nil {
				t.Fatal(err)
			}
			if f.resumed != tc.want {
				t.Fatalf("restored %d times, want %d", f.resumed, tc.want)
			}
		})
	}
}

func TestSmartUpdateNeverOpensOldBundle(t *testing.T) {
	for _, target := range []string{"", Version, "0.0.1", "invalid"} {
		if newerRelease(target, Version) {
			t.Fatal(target)
		}
	}
	attempts, opens := 0, 0
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := waitAndReopen(ctx, time.Millisecond, updatePlan{Target: "99.1.1"}, func() bool { attempts++; return attempts >= 3 }, func() error { opens++; return nil })
	if err != nil || attempts != 3 || opens != 1 {
		t.Fatal(err, attempts, opens)
	}
	cancel()
	err = waitAndReopen(ctx, time.Millisecond, updatePlan{Target: "99.1.1"}, func() bool { return false }, func() error { opens++; return nil })
	if !errors.Is(err, context.Canceled) || opens != 1 {
		t.Fatal(err, opens)
	}
}

func TestSmartUpdateSaveFailureRestoresAdmission(t *testing.T) {
	f := &upgradeFixture{sharing: true}
	u := newDesktopUpdates(context.Background(), "runner", t.TempDir(), nil, nil)
	defer u.close()
	u.gate = f
	u.bundle = "/Applications/Test.app"
	u.prefsPath = filepath.Join(t.TempDir(), "missing-dir", "updates.json")
	u.view.Staged, u.view.Target = true, "99.1.1"
	_, ready, plan := u.advance(true)
	if ready || plan != nil || f.drain || !u.view.Postponed || !strings.Contains(u.view.Message, "磁盘") {
		t.Fatal("did not keep the running session on storage failure", u.view)
	}
}

func TestDraftDefersAutomaticRestartWithoutHoldingJobs(t *testing.T) {
	for _, role := range []string{"runner", "coordinator"} {
		t.Run(role, func(t *testing.T) {
			dir := t.TempDir()
			language, err := newLanguagePreference(dir)
			if err != nil {
				t.Fatal(err)
			}
			f := &upgradeFixture{menuFixture: menuFixture{MenuState{Role: role}}}
			u := newDesktopUpdates(context.Background(), role, dir, nil, nil)
			defer u.close()
			u.view.Staged, u.view.Target = true, "99.0.0"
			h := desktopCommands(f, language, u, nil)
			poll := func(cmd string, editing bool) MenuState {
				t.Helper()
				input := desktopRequest{Command: cmd}
				if editing {
					input.Fields = map[string]string{"editing": "true"}
				}
				b, err := json.Marshal(input)
				if err != nil {
					t.Fatal(err)
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, httptest.NewRequest("POST", "/cli/desktop", strings.NewReader(string(b))))
				var s MenuState
				if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &s) != nil || s.Error != "" || s.Command != cmd {
					t.Fatal(w.Body.String())
				}
				return s
			}
			for _, cmd := range []string{"refresh", "status", "update-confirm"} {
				if !poll("status", false).UpdateReady || !f.drain {
					t.Fatal("clean poll did not resume")
				}
				if s := poll(cmd, true); s.UpdateReady || s.Detail == "" || f.drain || u.view.Postponed || u.committed {
					t.Fatal(cmd, s)
				}
			}
			// A new job can start during editing. Always recheck when the draft is resolved.
			f.jobs = 1
			if poll("update-confirm", false).UpdateReady || !f.drain {
				t.Fatal("confirmation ignored a new job")
			}
			f.jobs = 0
			if !poll("update-confirm", false).UpdateReady || u.committed {
				t.Fatal("bridge must still recheck at commit")
			}
			poll("update-later", false)
			poll("refresh", true)
			if poll("status", false).UpdateReady || f.drain {
				t.Fatal("editing cleared explicit postpone")
			}
		})
	}
}

func TestManualReminderDoesNotDrain(t *testing.T) {
	f := &upgradeFixture{}
	u := newDesktopUpdates(context.Background(), "runner", t.TempDir(), func(context.Context, string) (*updatefeed.Feed, error) {
		return &updatefeed.Feed{Version: "99.1.1", URL: "http://127.0.0.1/runner"}, nil
	}, func(context.Context, string, updateAction) int { return 3 })
	defer u.close()
	u.gate = f
	updateForm(t, u, "enable")
	completedCheck(t, u)
	if !strings.Contains(u.nativeView("en")["message"].(string), "macOS approval") {
		t.Fatal("native UI lost the reason manual approval is needed")
	}
	var m MenuState
	u.desktopPoll(false, &m)
	if m.UpdateTarget != "99.1.1" || !m.UpdateManual || m.UpdateReady || f.drain {
		t.Fatal(m)
	}
	if err := u.setAutomatic(false); err != nil {
		t.Fatal(err)
	}
	m = MenuState{}
	u.desktopPoll(false, &m)
	if m.UpdateTarget != "" {
		t.Fatal(m)
	}
}
