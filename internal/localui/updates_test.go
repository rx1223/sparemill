package localui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/updatefeed"
)

func testFeed(_ context.Context, role string) (*updatefeed.Feed, error) {
	return &updatefeed.Feed{URL: "http://127.0.0.1/test-feed/appcast-" + role + ".xml", Version: "0.16.0"}, nil
}

func updateForm(t *testing.T, u *desktopUpdates, action string) {
	t.Helper()
	req := httptest.NewRequest("POST", "/updates", strings.NewReader(url.Values{"action": {action}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	u.serve(w, req)
	if w.Code != http.StatusSeeOther {
		t.Fatal(w.Code, w.Body.String())
	}
}
func completedCheck(t *testing.T, u *desktopUpdates) updateView {
	t.Helper()
	limit := time.Now().Add(3 * time.Second)
	for {
		u.mu.Lock()
		v := u.view
		u.mu.Unlock()
		if !v.Busy && v.LastCheck != "" {
			return v
		}
		if time.Now().After(limit) {
			t.Fatal("check did not finish")
		}
		time.Sleep(time.Millisecond)
	}
}
func TestUpdateChoiceSurvivesRestartAndNeverAuthorizesInBackground(t *testing.T) {
	dir := t.TempDir()
	var actions []updateAction
	run := func(_ context.Context, _ string, a updateAction) int {
		actions = append(actions, a)
		if a == stageInBackground {
			return 3
		}
		return 0
	}
	u := newDesktopUpdates(context.Background(), "runner", dir, testFeed, run)
	u.start(false)
	u.mu.Lock()
	if u.view.Automatic || u.view.Busy {
		t.Fatal("automatic update enabled without opting in")
	}
	u.mu.Unlock()
	updateForm(t, u, "enable")
	v := completedCheck(t, u)
	if !v.Automatic || v.Staged || !strings.Contains(v.Message, "确认") || len(actions) != 2 || actions[1] != stageInBackground {
		t.Fatal(v, actions)
	}
	updateForm(t, u, "check")
	v = completedCheck(t, u)
	if !v.Staged || actions[len(actions)-1] != stageWithAuthorization {
		t.Fatal(v, actions)
	}
	u.close()
	w := newDesktopUpdates(context.Background(), "runner", dir, testFeed, func(_ context.Context, _ string, a updateAction) int {
		if a != probeUpdate {
			t.Errorf("staging an up-to-date app")
		}
		return 4
	})
	defer w.close()
	if view := w.nativeView("en"); view["busy"] != false || view["next_check"] == "" {
		t.Fatal("restart must queue a staggered automatic check", view)
	}
	w.start(false) // Simulate the delayed startup check.
	if v := completedCheck(t, w); !v.Automatic || v.Staged || !strings.Contains(v.Message, "v0.16.0") {
		t.Fatal(v)
	}
	updateForm(t, w, "disable")
}

func TestDisablingUpdateCancelsProbeWithoutStaging(t *testing.T) {
	started := make(chan struct{})
	u := newDesktopUpdates(context.Background(), "coordinator", t.TempDir(), testFeed, func(ctx context.Context, _ string, a updateAction) int {
		if a != probeUpdate {
			t.Error("staged after disabling updates")
			return 1
		}
		close(started)
		<-ctx.Done()
		return 0
	})
	defer u.close()
	updateForm(t, u, "enable")
	<-started
	updateForm(t, u, "check") // duplicate while checking
	updateForm(t, u, "disable")
	v := completedCheck(t, u)
	if v.Automatic || v.Staged || !strings.Contains(v.Message, "取消") {
		t.Fatal(v)
	}
	w := httptest.NewRecorder()
	u.serve(w, httptest.NewRequest("GET", "/updates", nil))
	if s := w.Body.String(); strings.Contains(s, "test-feed") || strings.Contains(s, "/update-source") || !strings.Contains(s, "https://github.com/rx1223/sparemill/releases") {
		t.Fatal("bad update panel")
	}
}

// The check action is available before a Runner is paired or a CI repository
// has been configured. It does not go through the app controller.
type emptyUpdatePanel struct{ menuFixture }

func (emptyUpdatePanel) DesktopSnapshot(string) (any, map[string]any) {
	return map[string]any{"paired": false, "configured": false}, nil
}

func TestMacCheckUpdatesBeforeSetup(t *testing.T) {
	for _, role := range []string{"runner", "coordinator"} {
		t.Run(role, func(t *testing.T) {
			dir := t.TempDir()
			lang, err := newLanguagePreference(dir)
			if err != nil {
				t.Fatal(err)
			}
			u := newDesktopUpdates(context.Background(), role, dir, testFeed, func(_ context.Context, url string, action updateAction) int {
				if !strings.HasSuffix(url, "/appcast-"+role+".xml") || action != probeUpdate {
					t.Error("unexpected release or staging action")
				}
				return 4
			})
			defer u.close()
			handler := desktopCommands(emptyUpdatePanel{menuFixture{MenuState{Role: role}}}, lang, u, nil)
			do := func(command string) string {
				req := httptest.NewRequest("POST", "/cli/desktop", strings.NewReader(`{"command":"`+command+`"}`))
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, req)
				body := w.Body.String()
				if w.Code != 200 || strings.Contains(body, "source_enabled") || strings.Contains(body, "test-feed") || !strings.Contains(body, `"available":true`) {
					t.Fatalf("invalid desktop update response %s", body)
				}
				return body
			}
			do("update-check")
			result := completedCheck(t, u)
			if result.Automatic || result.Staged || !strings.Contains(do("refresh"), "Checked v0.16.0 on GitHub") {
				t.Errorf("wrong update result %+v", result)
			}
		})
	}
}
