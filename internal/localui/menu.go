package localui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/rx1223/sparemill/internal/cli"
)

// MenuState is the private native UI response. Result is scoped to the command
// that produced it; periodic snapshots contain no codes or stored credentials.
type MenuState struct {
	ActiveWork     int             `json:"active_work,omitempty"`
	OfferState     string          `json:"offer_state,omitempty"`
	ServiceVersion string          `json:"service_version,omitempty"`
	UpdateReady    bool            `json:"update_ready,omitempty"`
	UpdateTarget   string          `json:"update_target,omitempty"`
	UpdateManual   bool            `json:"update_manual,omitempty"`
	LocalActivity  *RunnerActivity `json:"local_activity,omitempty"`
	Role           string          `json:"role"`
	Label          string          `json:"label"`
	Language       string          `json:"language"`
	Detail         string          `json:"detail,omitempty"`
	CanPause       bool            `json:"can_pause"`
	CanSetTimer    bool            `json:"can_set_timer"`
	CanStart       bool            `json:"can_start"`
	ResumePending  bool            `json:"resume_pending"`
	ShareAtLogin   bool            `json:"share_at_login,omitempty"`
	ResumeRetryAt  *time.Time      `json:"resume_retry_at,omitempty"`
	Command        string          `json:"command"`
	Error          string          `json:"error,omitempty"`
	Result         any             `json:"result,omitempty"`
	Status         any             `json:"status,omitempty"`
	Datasets       map[string]any  `json:"datasets,omitempty"`
}
type desktopController interface {
	MenuState() MenuState
	DesktopSnapshot(language string) (any, map[string]any)
	DesktopAction(context.Context, string, map[string]string, string) (any, error)
}
type desktopRequest struct {
	Command string            `json:"command"`
	Fields  map[string]string `json:"fields,omitempty"`
}

const desktopRequestLimit = 2 << 20
const desktopResponseLimit = 8 << 20

func bundledDesktop(role string) string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return desktopBundle(exe, role)
}

func desktopBundle(exe, role string) string {
	macos := filepath.Dir(exe)
	contents := filepath.Dir(macos)
	bundle := filepath.Dir(contents)
	if filepath.Base(exe) != "sparemill-"+role || filepath.Base(macos) != "MacOS" || filepath.Base(contents) != "Contents" || !strings.HasSuffix(bundle, ".app") {
		return ""
	}
	if info, err := os.Stat(filepath.Join(macos, "sparemill-desktop")); err != nil || !info.Mode().IsRegular() || info.Mode()&0111 == 0 {
		return ""
	}
	return bundle
}

func openDesktop(bundle, dir string) error {
	args := []string{"-a", bundle}
	if dir != "" {
		args = append(args, "--args", "--data-dir", dir)
	}
	return exec.Command("/usr/bin/open", args...).Run()
}

// Only the authenticated same-user CLI socket serves these native operations.
func desktopCommands(handler http.Handler, language *languagePreference, updates *desktopUpdates, peer *atomic.Pointer[net.UnixConn]) http.Handler {
	controller, ok := handler.(desktopController)
	if !ok {
		return handler
	}
	if updates != nil {
		updates.mu.Lock()
		updates.gate, _ = handler.(updateGate)
		updates.mu.Unlock()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cli/desktop" {
			handler.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if conn := cli.DesktopPeer(r.Context()); peer != nil && conn != nil {
			peer.Store(conn)
		}
		var input desktopRequest
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, desktopRequestLimit))
		d.DisallowUnknownFields()
		var result any
		var err error
		if d.Decode(&input) != nil || d.Decode(&struct{}{}) != io.EOF || len(input.Command) > 48 || input.Command == "" {
			err = errors.New("Invalid desktop request")
		} else {
			switch input.Command {
			case "refresh", "status", "update-confirm", "open", "resources", "settings", "activity", "updates":
			case "language":
				err = language.set(input.Fields["language"])
			case "update-restart":
				// Use a small, private response, even for a large repository list.
				var p *updatePlan
				if updates != nil {
					_, _, p = updates.advance(true)
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(p)
				return
			case "update-later", "update-resume":
				if updates == nil {
					err = errors.New("Software updates are unavailable")
				} else {
					err = updates.postpone(input.Command == "update-later")
				}
			case "update-auto", "update-check", "update-probe", "update-install":
				if updates == nil || updates.execute == nil || updates.openFeed == nil {
					err = errors.New("Software updates are unavailable")
					break
				}
				if input.Command == "update-probe" || input.Command == "update-install" {
					err = updates.nativeCheck(input.Command == "update-install", input.Fields["version"])
					break
				}
				if input.Command == "update-check" {
					updates.start(true)
					break
				}
				switch input.Fields["enabled"] {
				case "true":
					err = updates.setAutomatic(true)
				case "false":
					err = updates.setAutomatic(false)
				default:
					err = errors.New("Invalid update preference")
				}
			default:
				result, err = controller.DesktopAction(r.Context(), input.Command, input.Fields, language.current())
			}
		}
		state := controller.MenuState()
		state.ServiceVersion = Version
		state.Language = language.current()
		state.Command = input.Command
		if updates != nil && err == nil && (input.Command == "status" || input.Command == "refresh" || input.Command == "update-resume" || input.Command == "update-confirm") {
			updates.desktopPoll(input.Fields["editing"] == "true", &state)
		}
		// Menu-bar polling needs no workflow history or fresh GitHub reads.
		if input.Command != "status" && input.Command != "update-confirm" {
			state.Status, state.Datasets = controller.DesktopSnapshot(state.Language)
			if state.Datasets == nil {
				state.Datasets = map[string]any{}
			}
			if updates != nil {
				state.Datasets["updates"] = updates.nativeView(state.Language)
			}
		}
		if err != nil {
			state.Error = err.Error()
		} else {
			state.Result = result
		}
		if state.Language == "en" {
			state.Label = EnglishMessage(state.Label)
			state.Detail = EnglishMessage(state.Detail)
			state.Error = EnglishMessage(state.Error)
		}
		w.Header().Set("Content-Type", "application/json")
		data, e := json.Marshal(state)
		if e != nil || len(data) > desktopResponseLimit {
			state.Datasets = nil
			state.Status = nil
			state.Result = nil
			state.Error = "This response exceeds the desktop data limit"
			_ = json.NewEncoder(w).Encode(state)
			return
		}
		_, _ = w.Write(data)
	})
}

// A Finder launch can attach to a service previously started by a CLI caller.
// Only startup and an explicitly acknowledged version handoff may launch a
// backend. In particular, never restart on a lost action response or on Quit.
func runDesktopBridge(ctx context.Context, role, dir string, in io.Reader, out io.Writer) error {
	client, err := cli.ConnectDesktop(ctx, role, dir)
	if err != nil {
		return err
	}
	defer func() { client.CloseIdleConnections() }()
	var handoff desktopHandoff
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 4096), desktopRequestLimit)
	for scanner.Scan() {
		raw := bytes.TrimSpace(scanner.Bytes())
		var input desktopRequest
		if len(raw) > 0 && raw[0] == '{' {
			if json.Unmarshal(raw, &input) != nil {
				input = desktopRequest{}
			}
		} else {
			input.Command = string(raw)
		}
		data, code, err := desktopPost(ctx, client, input)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			running, lockErr := desktopServiceRunning(dir, role)
			if lockErr != nil {
				return lockErr
			}
			if !running {
				return nil
			}
			// The service may already have applied this command. Report the
			// missing acknowledgement, then read the next command (even Quit).
			if err := json.NewEncoder(out).Encode(map[string]any{"role": role, "command": input.Command, "disconnected": true}); err != nil {
				return err
			}
			continue
		}
		if input.Command == "quit" && code == http.StatusOK {
			waitForServiceExit(ctx, dir, role)
			return nil
		}
		check, ok := parseDesktopReply(data, code, role)
		if !ok {
			return errors.New("incompatible desktop service")
		}
		// Current builds expose the service version even on lightweight
		// status replies. Only legacy or mismatched services need a probe.
		if check.Version == Version {
			handoff.done, handoff.notice = true, ""
		}
		if !handoff.done && (input.Command == "status" || input.Command == "refresh") {
			restart, err := handoff.check(ctx, client, role, dir)
			if err != nil {
				return err
			}
			if restart {
				client.CloseIdleConnections()
				next, err := cli.ConnectDesktop(ctx, role, dir)
				if err != nil {
					return err
				}
				client = next
				// Only these read-only requests may be repeated. Confirm the
				// service we attached to won startup with the expected version.
				data, code, err = desktopPost(ctx, client, input)
				if err != nil {
					return err
				}
				check, ok = parseDesktopReply(data, code, role)
				if !ok {
					return errors.New("incompatible desktop service")
				}
				if check.Version != Version {
					handoff.notice = localMessage(check.Language, "后台未切换到新版。请在空闲时退出并重新打开余力。", "The service did not switch versions. Quit and reopen SpareMill when idle.")
				}
			}
		}
		if handoff.notice != "" {
			var reply map[string]json.RawMessage
			if err := json.Unmarshal(data, &reply); err != nil {
				return err
			}
			reply["service_notice"], _ = json.Marshal(handoff.notice)
			if annotated, err := json.Marshal(reply); err == nil && len(annotated) <= desktopResponseLimit {
				data = annotated
			}
		}
		// AppKit must authorize a restart after receiving the idle poll. A
		// draft may have appeared while that poll was in flight. Keep edits
		// locked until the bridge exits or explicitly returns this response.
		if check.UpdateReady && check.Version == Version && input.Command == "update-confirm" && out == os.Stdout {
			if app := bundledDesktop(role); app != "" {
				if done, err := restartForUpdate(ctx, client, role, dir, app, input.Fields["hidden"] == "true"); done {
					return err
				}
			}
		}
		if _, err = out.Write(append(data, '\n')); err != nil {
			return err
		}
	}
	return scanner.Err()
}

type desktopHeader struct {
	Role, Language string
	Version        string `json:"service_version"`
	UpdateReady    bool   `json:"update_ready"`
}

func parseDesktopReply(data []byte, code int, role string) (desktopHeader, bool) {
	var h desktopHeader
	ok := code == http.StatusOK && len(data) <= desktopResponseLimit &&
		json.Unmarshal(data, &h) == nil && h.Role == role
	return h, ok
}

func desktopPost(ctx context.Context, client *http.Client, input desktopRequest) ([]byte, int, error) {
	endpoint := "http://local-ci/cli/desktop"
	if input.Command == "quit" {
		endpoint = "http://local-ci/cli/quit"
	}
	data, err := json.Marshal(input)
	if err != nil {
		return nil, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	data, err = io.ReadAll(io.LimitReader(resp.Body, desktopResponseLimit+1))
	return data, resp.StatusCode, err
}

// The CLI socket closes before the Runner has finished settling its VM. Keep
// the native host alive through the same lock that protects backend shutdown.
func desktopServiceRunning(dir, role string) (bool, error) {
	lock, err := os.Open(filepath.Join(dir, role+".lock"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer lock.Close()
	err = syscall.Flock(int(lock.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return true, nil
	}
	return false, err
}

func waitForServiceExit(ctx context.Context, dir, role string) {
	tick := time.NewTicker(150 * time.Millisecond)
	defer tick.Stop()
	for {
		if running, err := desktopServiceRunning(dir, role); !running || err != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
