package localui

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/cli"
)

func TestCurrentServiceStatusNeverFetchesFullSnapshot(t *testing.T) {
	dir := t.TempDir()
	lang, err := newLanguagePreference(dir)
	if err != nil {
		t.Fatal(err)
	}
	handler := desktopCommands(menuFixture{MenuState{Role: "coordinator"}}, lang, nil, nil)
	var requests atomic.Int32
	stop, err := cli.Serve("coordinator", dir, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		handler.ServeHTTP(w, r)
	}), func() { t.Error("unexpected quit") })
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	var out bytes.Buffer
	if err := runDesktopBridge(context.Background(), "coordinator", dir, strings.NewReader("status\n"), &out); err != nil {
		t.Fatal(err)
	}
	var reply MenuState
	if json.Unmarshal(out.Bytes(), &reply) != nil || reply.ServiceVersion != Version || reply.Datasets != nil || requests.Load() != 1 {
		t.Fatalf("unexpected menu poll: %d requests, %s", requests.Load(), out.String())
	}
}

// Serve old-format desktop replies through the actual per-profile socket.
// These exercises stop at the state lock, before spawning a detached child.
func oldDesktop(t *testing.T, role string, snapshot func(*testing.T, desktopRequest, http.ResponseWriter) (string, any), quit func()) (string, *http.Client) {
	t.Helper()
	dir := t.TempDir()
	stop, err := cli.Serve(role, dir, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input desktopRequest
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Error(err)
			return
		}
		version, status := snapshot(t, input, w)
		_ = json.NewEncoder(w).Encode(MenuState{Role: role, Language: "en", Command: input.Command, Status: status,
			Datasets: map[string]any{"updates": map[string]any{"role": role, "version": version, "busy": false}}})
	}), quit)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	client, err := cli.ConnectDesktop(context.Background(), role, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	return dir, client
}

func TestHandoffWaitsForIdleAndJournal(t *testing.T) {
	for _, role := range []string{"runner", "coordinator"} {
		t.Run(role, func(t *testing.T) {
			var busy atomic.Bool
			busy.Store(true)
			requested := make(chan struct{}, 1)
			dir, client := oldDesktop(t, role, func(t *testing.T, in desktopRequest, _ http.ResponseWriter) (string, any) {
				if in.Command != "refresh" && in.Command != "status" {
					t.Errorf("unexpected action %s", in.Command)
				}
				if role == "coordinator" {
					active := 0
					if busy.Load() {
						active = 1
					}
					return "0.16.0", map[string]any{"active_leases": active}
				}
				if busy.Load() {
					return "0.15.0", map[string]any{"state": "working"}
				}
				return "0.15.0", map[string]any{"state": "paused", "resume_at": time.Now().Add(time.Hour)}
			}, func() { requested <- struct{}{} })
			lock, err := os.Create(filepath.Join(dir, role+".lock"))
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			var out bytes.Buffer
			if err := runDesktopBridge(ctx, role, dir, strings.NewReader("status\nrefresh\n"), &out); err != nil {
				t.Fatal(err)
			}
			if strings.Count(out.String(), `"service_notice"`) != 2 || len(requested) != 0 {
				t.Fatalf("unsafe handoff or missing notice: %s", out.String())
			}
			busy.Store(false)
			done := make(chan bool, 1)
			go func() {
				var handoff desktopHandoff
				restart, err := handoff.check(ctx, client, role, dir)
				done <- restart && err == nil && handoff.done && handoff.notice == ""
			}()
			select {
			case <-requested:
			case <-ctx.Done():
				t.Fatal("idle service did not get a quit request")
			}
			select {
			case <-done:
				t.Fatal("restarted before journal release")
			case <-time.After(30 * time.Millisecond):
			}
			if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
				t.Fatal(err)
			}
			if !<-done {
				t.Fatal("failed to hand off idle service")
			}
		})
	}
}

func TestAcceptingRunnerDrainsOnceAndKeepsResumeTimer(t *testing.T) {
	var pauses, quits atomic.Int32
	var drained atomic.Bool
	dir, client := oldDesktop(t, "runner", func(t *testing.T, in desktopRequest, _ http.ResponseWriter) (string, any) {
		if in.Command == "pause" {
			pauses.Add(1)
			if d, err := time.ParseDuration(in.Fields["for"]); err != nil || d <= 0 {
				t.Error("must request a temporary pause")
			}
		}
		if pauses.Load() == 0 {
			return "0.15.0", map[string]any{"state": "accepting", "can_set_timer": true}
		}
		state := "draining"
		if drained.Load() {
			state = "paused"
		}
		return "0.15.0", map[string]any{"state": state, "resume_at": time.Now().Add(30 * time.Second)}
	}, func() { quits.Add(1) })
	var h desktopHandoff
	for i := 0; i < 3; i++ {
		drained.Store(i == 2)
		restart, err := h.check(context.Background(), client, "runner", dir)
		if err != nil || restart != drained.Load() || pauses.Load() != 1 || (quits.Load() == 1) != drained.Load() {
			t.Fatalf("poll %d: restart=%v pauses=%d quits=%d err=%v", i, restart, pauses.Load(), quits.Load(), err)
		}
	}
}

func TestHandoffNeverDowngradesOrQuitsAnUnverifiedService(t *testing.T) {
	for _, tc := range []struct {
		name, role, version, status string
		closeAfterProbe             bool
	}{
		{"current", "runner", Version, `{"state":"paused"}`, false},
		{"newer", "runner", "1.0.0", `{"state":"paused"}`, false},
		{"malformed", "runner", "0.2.0-rc", `{"state":"paused"}`, false},
		{"unknown", "runner", "0.15.0", `{}`, false},
		{"recovering", "runner", "0.15.0", `{"state":"recovering"}`, false},
		{"cleaning", "runner", "0.15.0", `{"state":"cleaning"}`, false},
		{"another team", "runner", "0.15.0", `{"state":"accepting","can_set_timer":true,"connections":[{"busy":true}]}`, false},
		{"unknown leases", "coordinator", "0.16.0", `{}`, false},
		{"other repo", "coordinator", "0.16.0", `{"active_leases":0,"connections":[{"active_leases":1}]}`, false},
		{"GitHub setup", "coordinator", "0.16.0", `{"active_leases":0,"github_setup":{"stage":"exchanging"}}`, false},
		{"replaced socket", "runner", "0.15.0", `{"state":"paused"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, client := oldDesktop(t, tc.role, func(t *testing.T, in desktopRequest, w http.ResponseWriter) (string, any) {
				if in.Command != "refresh" {
					t.Errorf("unexpected command %s", in.Command)
				}
				if tc.closeAfterProbe {
					w.Header().Set("Connection", "close")
				}
				return tc.version, json.RawMessage(tc.status)
			}, func() { t.Error("must not quit") })
			var h desktopHandoff
			if restart, err := h.check(context.Background(), client, tc.role, dir); err != nil || restart {
				t.Fatalf("restart=%v err=%v", restart, err)
			}
		})
	}
}
