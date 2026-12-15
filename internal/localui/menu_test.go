package localui

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/cli"
)

type menuFixture struct{ MenuStateValue MenuState }

func (m menuFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }

func (m menuFixture) MenuState() MenuState { return m.MenuStateValue }

func (m menuFixture) DesktopSnapshot(lang string) (any, map[string]any) {
	return map[string]bool{"paired": true}, map[string]any{"diagnostics": map[string]string{"state": "paused"}}
}
func (m menuFixture) DesktopAction(_ context.Context, cmd string, fields map[string]string, _ string) (any, error) {
	return map[string]string{"name": fields["name"]}, nil
}

func TestNativeControlsUsePrivateDataAndPersistLanguage(t *testing.T) {
	dir := t.TempDir()
	lang, err := newLanguagePreference(dir)
	if err != nil {
		t.Fatal(err)
	}
	fixture := menuFixture{MenuState{Role: "runner", Label: "已暂停"}}
	handler := desktopCommands(fixture, lang, nil, nil)
	stop, err := cli.Serve("runner", dir, handler, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	var out bytes.Buffer
	input := strings.NewReader("refresh\n" + `{"command":"pair","fields":{"name":"Example","code":"never-reflect-me"}}` + "\n" + `{"command":"language","fields":{"language":"zh-CN"}}` + "\n")
	if err := runDesktopBridge(context.Background(), "runner", dir, input, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "never-reflect-me") || strings.Contains(out.String(), "panel_url") {
		t.Fatal("desktop included credentials or browser URL")
	}
	decoder := json.NewDecoder(&out)
	for _, cmd := range []string{"refresh", "pair", "language"} {
		var state MenuState
		if err := decoder.Decode(&state); err != nil || state.Command != cmd || state.Role != "runner" || state.Status == nil || state.Datasets["diagnostics"] == nil {
			t.Fatalf("missing native view %q", cmd)
		}
		if cmd == "language" && state.Language != "zh-CN" {
			t.Fatal("language was not changed")
		}
	}
	saved, err := newLanguagePreference(dir)
	if err != nil || saved.current() != "zh-CN" {
		t.Fatal("language was not persisted")
	}
	web := guard("runner", "127.0.0.1:8788", "test", func() {}, handler, lang.current)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "http://127.0.0.1:8788/cli/desktop", strings.NewReader(`{"command":"refresh"}`))
	web.ServeHTTP(w, r)
	if w.Code != 404 {
		t.Fatal("browser could access native socket")
	}
}

func TestDesktopQuitWaitsForBackendCleanup(t *testing.T) {
	dir := t.TempDir()
	lock, err := os.Create(filepath.Join(dir, "runner.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	requested := make(chan struct{})
	stop, err := cli.Serve("runner", dir, http.NotFoundHandler(), func() { close(requested) })
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runDesktopBridge(ctx, "runner", dir, strings.NewReader("quit\n"), &bytes.Buffer{}) }()
	select {
	case <-ctx.Done():
		t.Fatal("quit did not reach backend")
	case <-requested:
	}
	select {
	case <-done:
		t.Fatal("native app quit before the service released its VM cleanup lock")
	case <-time.After(30 * time.Millisecond):
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("desktop app did not quit after service cleanup")
	}
}

func TestDesktopBridgeRecoversFromLostReplyWithoutReplayingAction(t *testing.T) {
	for _, truncated := range []bool{false, true} {
		name := "disconnect before headers"
		if truncated {
			name = "incomplete response body"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			lock, err := os.Create(filepath.Join(dir, "runner.lock"))
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
				t.Fatal(err)
			}
			var invites atomic.Int32
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var cmd desktopRequest
				if err := json.NewDecoder(r.Body).Decode(&cmd); err != nil {
					t.Error(err)
					return
				}
				if cmd.Command == "invite" {
					invites.Add(1)
					if truncated {
						w.Header().Set("Content-Length", "500")
						_, _ = w.Write([]byte("{"))
						w.(http.Flusher).Flush()
					}
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					conn.Close()
					return
				}
				_ = json.NewEncoder(w).Encode(MenuState{Role: "runner", Command: cmd.Command})
			})
			var quits atomic.Int32
			stop, err := cli.Serve("runner", dir, handler, func() {
				quits.Add(1)
				if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
					t.Error(err)
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			defer stop()
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			var out bytes.Buffer
			if err := runDesktopBridge(ctx, "runner", dir, strings.NewReader("invite\nrefresh\nquit\n"), &out); err != nil {
				t.Fatal(err)
			}
			dec := json.NewDecoder(&out)
			var lost, refreshed map[string]any
			if dec.Decode(&lost) != nil || lost["disconnected"] != true || lost["command"] != "invite" ||
				dec.Decode(&refreshed) != nil || refreshed["command"] != "refresh" || refreshed["disconnected"] == true {
				t.Fatalf("unexpected replies: %v, %v", lost, refreshed)
			}
			if invites.Load() != 1 || quits.Load() != 1 {
				t.Fatalf("invite ran %d times; quit ran %d times", invites.Load(), quits.Load())
			}
		})
	}
}
