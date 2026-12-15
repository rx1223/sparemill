package localui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Older builds already expose their running version via the native update
// view, even when update checks are disabled. Never infer it from installed
// files: a detached process may still be using the previous executable.
type serviceSnapshot struct {
	Role, Language, Command, Error string
	Version                        string `json:"service_version"`
	Status                         struct {
		State        string
		CanSetTimer  bool                   `json:"can_set_timer"`
		ResumeAt     *time.Time             `json:"resume_at"`
		Activity     RunnerActivity         `json:"local_activity"`
		ActiveLeases *int                   `json:"active_leases"`
		AppSetup     string                 `json:"app_setup"`
		GitHubSetup  struct{ Stage string } `json:"github_setup"`
		Connections  []struct {
			Busy, Draining bool
			ActiveLeases   int `json:"active_leases"`
		}
	}
	Datasets struct{ Updates updateView }
}

func readService(ctx context.Context, client *http.Client, role string, input desktopRequest) (serviceSnapshot, bool) {
	var s serviceSnapshot
	data, code, err := desktopPost(ctx, client, input)
	ok := err == nil && code == http.StatusOK && len(data) <= desktopResponseLimit &&
		json.Unmarshal(data, &s) == nil && s.Role == role && s.Command == input.Command &&
		s.Error == "" && s.Datasets.Updates.Role == role &&
		(s.Version == "" || s.Version == s.Datasets.Updates.Version)
	return s, ok
}

func releaseParts(v string) []uint64 {
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return nil
	}
	release := make([]uint64, len(parts))
	for i, p := range parts {
		n, err := strconv.ParseUint(p, 10, 32)
		if err != nil || strconv.FormatUint(n, 10) != p {
			return nil
		}
		release[i] = n
	}
	return release
}

func (s serviceSnapshot) idle() bool {
	for _, c := range s.Status.Connections {
		if c.Busy || c.Draining || c.ActiveLeases != 0 {
			return false
		}
	}
	switch s.Role {
	case "runner":
		a := s.Status.Activity
		return a.RunningCount == 0 && (a.Stage == "" || a.Stage == "idle") &&
			(s.Status.ResumeAt == nil || time.Until(*s.Status.ResumeAt) > 5*time.Second) &&
			(s.Status.State == "paused" || s.Status.State == "accepting")
	case "coordinator":
		for _, stage := range []string{s.Status.AppSetup, s.Status.GitHubSetup.Stage} {
			if stage != "" && stage != "connected" && stage != "paused" {
				return false
			}
		}
		return s.Status.ActiveLeases != nil && *s.Status.ActiveLeases == 0
	}
	return false
}

type desktopHandoff struct {
	done, pauseRequested bool
	notice               string
}

// Pin the idle check, optional drain and quit to a single Unix connection.
// If another launch wins a race and replaces the socket, the quit must never
// be redialed against that new process.
func handoffClient(client *http.Client) *http.Client {
	tr := client.Transport.(*http.Transport).Clone()
	dial := tr.DialContext
	var used atomic.Bool
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if used.Swap(true) {
			return nil, errors.New("desktop service changed during upgrade")
		}
		return dial(ctx, network, addr)
	}
	return &http.Client{Transport: tr, CheckRedirect: client.CheckRedirect, Timeout: 5 * time.Second}
}

// Recheck pending work only on the app's normal read-only polls. A bridge
// can request at most one timed pause and one graceful shutdown.
func (h *desktopHandoff) check(ctx context.Context, client *http.Client, role, dir string) (bool, error) {
	probe := handoffClient(client)
	defer probe.CloseIdleConnections()
	s, ok := readService(ctx, probe, role, desktopRequest{Command: "refresh"})
	if !ok {
		return false, nil
	}
	u := s.Datasets.Updates
	if u.Version == Version {
		h.done, h.notice = true, ""
		return false, nil
	}
	running, installed := releaseParts(u.Version), releaseParts(Version)
	if running == nil || installed == nil || slices.Compare(running, installed) >= 0 {
		h.done = true
		h.notice = localMessage(s.Language, "后台版本与应用不匹配。请打开最新版余力。", "Service version mismatch. Open the latest SpareMill app.")
		return false, nil
	}
	h.notice = fmt.Sprintf(localMessage(s.Language,
		"当前后台为 v%s，空闲后将自动切换到 v%s。", "The local service will switch from v%s to v%s when idle."), u.Version, Version)
	if u.Busy || !s.idle() {
		return false, nil
	}
	if role == "runner" && s.Status.State == "accepting" {
		// Stop new claims and persist the intent to resume, even if a job
		// arrived during the check or this bridge disappears while draining.
		// Never replace an employee's own timer or start a paused Runner.
		if h.pauseRequested || !s.Status.CanSetTimer || s.Status.ResumeAt != nil {
			h.notice = localMessage(s.Language, "请在空闲时暂停共享，以完成后台更新。", "Pause sharing when idle to finish updating the service.")
			return false, nil
		}
		h.pauseRequested = true
		s, ok = readService(ctx, probe, role, desktopRequest{Command: "pause", Fields: map[string]string{"for": "30s"}})
		if !ok || s.Datasets.Updates.Version != u.Version || s.Datasets.Updates.Busy ||
			s.Status.State != "paused" || !s.idle() {
			return false, nil
		}
	}
	h.done = true
	data, code, err := desktopPost(ctx, probe, desktopRequest{Command: "quit"})
	var ack struct{ Stopping bool }
	if err != nil || code != http.StatusOK || json.Unmarshal(data, &ack) != nil || !ack.Stopping {
		h.notice = localMessage(s.Language, "后台未确认退出。请在空闲时退出并重新打开余力。", "The service did not confirm shutdown. Quit and reopen SpareMill when idle.")
		return false, nil
	}
	// The socket closes before VM cleanup and pending writes finish.
	wait, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	waitForServiceExit(wait, dir, role)
	if err := wait.Err(); err != nil {
		return false, err
	}
	if running, err := desktopServiceRunning(dir, role); err != nil || running {
		return false, errors.New("desktop service still owns the state directory")
	}
	h.notice = ""
	return true, nil
}
