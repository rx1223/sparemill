package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"runtime"
	"time"

	"github.com/rx1223/sparemill/internal/cli"
	"github.com/rx1223/sparemill/internal/localui"
	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/worker"
)

// Both role-specific command APIs use strict, size-limited JSON and avoid
// echoing request bodies (including tokens and invitations) in parser errors.
func decodeCLIRequest(w http.ResponseWriter, r *http.Request, dst any, emptyOK bool) error {
	r.Body = http.MaxBytesReader(w, r.Body, cli.ManagementLimit(r.URL.Path))
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return errors.New("无法读取请求或请求过大")
	}
	if len(body) == 0 && emptyOK {
		return nil
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return errors.New("请求须使用 application/json")
	}
	body = bytes.TrimSpace(body)
	if len(body) == 0 || body[0] != '{' {
		return errors.New("请求须包含一个 JSON 对象")
	}
	d := json.NewDecoder(bytes.NewReader(body))
	d.DisallowUnknownFields()
	if err = d.Decode(dst); err != nil || d.Decode(&struct{}{}) != io.EOF {
		return errors.New("JSON 字段或格式错误")
	}
	return nil
}

func writeCLIJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeCLIError(w http.ResponseWriter, status int, err error) {
	writeCLIJSON(w, status, struct {
		Error string `json:"error"`
	}{err.Error()})
}

type runnerSnapshot struct {
	Health             runnerHealth           `json:"health"`
	Sharing            *protocol.Sharing      `json:"sharing,omitempty"`
	VMCapacity         *worker.VMCapacity     `json:"vm_capacity,omitempty"`
	LocalActivity      localui.RunnerActivity `json:"local_activity"`
	Connections        []runnerConnectionView `json:"connections"`
	ShareAtLogin       bool                   `json:"share_at_login"`
	ResumeAt           *time.Time             `json:"resume_at,omitempty"`
	phase              string                 // Used by the panel to distinguish sharing errors from paused recovery errors.
	State              string                 `json:"state"`
	Activity           string                 `json:"activity"`
	MultipassState     string                 `json:"multipass_state"`
	Paired             bool                   `json:"paired"`
	Name               string                 `json:"name"`
	CoordinatorURL     string                 `json:"coordinator_url"`
	ReserveCPU         int                    `json:"reserve_cpu"`
	ReserveMemoryMiB   int                    `json:"reserve_memory_mib"`
	MaxRunners         int                    `json:"max_runners"`
	WarmPool           int                    `json:"warm_pool"`
	OnlyOnAC           bool                   `json:"only_on_ac"`
	IdleOnly           bool                   `json:"idle_only"`
	SmartSharing       bool                   `json:"smart_sharing"`
	SmartSupported     bool                   `json:"smart_supported"`
	Schedule           string                 `json:"schedule"`
	TotalCPU           int                    `json:"total_cpu"`
	TotalMemoryMiB     int                    `json:"total_memory_mib"`
	AvailableMemoryMiB int                    `json:"available_memory_mib"`
	ShareableCPU       int                    `json:"shareable_cpu"`
	ShareableMemoryMiB int                    `json:"shareable_memory_mib"`
	CapacityKnown      bool                   `json:"capacity_known"`
	Message            string                 `json:"message"`
	PairingResult      string                 `json:"pairing_result"`
	PairingIssue       string                 `json:"pairing_issue,omitempty"`
	CoordinatorState   string                 `json:"coordinator_state"`
	ConnectionIssue    string                 `json:"connection_issue,omitempty"`
	LastHeartbeat      string                 `json:"last_heartbeat,omitempty"`
}

// runnerState is shared by the panel, command output and coordinator heartbeat.
func runnerState(phase, workState string, recoveryFailed bool) string {
	switch phase {
	case "drain":
		return "draining"
	case "recover":
		return "recovering"
	case "share":
		switch workState {
		case "working":
			return "working"
		case "cleanup":
			return "cleaning"
		case "error":
			return "error"
		default:
			return "accepting"
		}
	default:
		if recoveryFailed {
			return "error"
		}
		return "paused"
	}
}

// While sharing is enabled, the worker can be connecting or locally blocked
// on capacity before it makes its first claim.
func runnerActivity(state, workState string) string {
	if state == "accepting" {
		switch workState {
		case "waiting":
			return "waiting_for_job"
		case "waiting_for_capacity", "waiting_for_connection", protocol.WaitingForLoad, protocol.WaitingForPower, protocol.WaitingForDisk, protocol.WaitingForIdle, protocol.WaitingForSchedule:
			return workState
		default:
			return "connecting"
		}
	}
	return state
}

func (a *runnerApp) snapshot() runnerSnapshot {
	a.mu.Lock()
	p, phase, status, failed := a.prefs, a.phase, a.status, a.recoveryFailed
	multipassState := a.multipassState
	pairResult, pairIssue, connection, connectionAt := a.pairResult, a.pairIssue, a.connection, a.connectionAt
	connections := a.connectionViews()
	retryAt, attempts := a.cleanupRetryAt, a.cleanupAttempts
	var connectionIssue string
	if len(connections) > 0 {
		connectionIssue = connections[0].ConnectionIssue
	}
	if phase == "share" && len(a.activeLeases) == 0 && !p.enabled() && p.Token != "" {
		status.State, status.Message = "waiting_for_connection", "所有团队均已暂停，请在团队连接中恢复共享"
	}
	a.mu.Unlock()

	if pairResult == "" {
		pairResult = "not_attempted"
	}
	if connection == "" {
		connection = "unchecked"
	}
	var lastHeartbeat string
	if !connectionAt.IsZero() {
		lastHeartbeat = connectionAt.UTC().Format(time.RFC3339)
	}
	cpu, total, available, err := worker.Capacity()
	plan := a.load.Plan(cpu, total, available, p.Resources, status)
	shareCPU, shareMemory := plan.CPUs, plan.MemoryMiB
	if phase != "share" || !p.enabled() {
		plan.Sharing = nil
	}
	state := runnerState(phase, status.State, failed)
	var capacity *worker.VMCapacity
	// Native Mac status can stat the VM volume directly. Avoid spawning the
	// Linux systemd lookup on a six-second CLI or browser polling loop.
	if runtime.GOOS == "darwin" && err == nil {
		v := plan.EstimateCapacity(context.Background(), p.Resources, status)
		capacity = &v
	}
	result := runnerSnapshot{
		Sharing: plan.Sharing, VMCapacity: capacity, Connections: connections, LocalActivity: p.localActivity(phase, status, time.Now()), MaxRunners: p.Resources.Limit(), WarmPool: p.WarmPool,
		ResumeAt: p.ResumeAt, ShareAtLogin: p.ShareAtLogin,
		phase: phase, State: state, Activity: runnerActivity(state, status.State), Message: status.Message, MultipassState: multipassState,
		Paired: p.Token != "", Name: p.Name, CoordinatorURL: p.CoordinatorURL,
		ReserveCPU: p.ReserveCPUs, ReserveMemoryMiB: p.ReserveMemoryMiB,
		SmartSharing: p.SmartSharing, SmartSupported: worker.SmartSupported(),
		OnlyOnAC: p.OnlyOnAC, IdleOnly: p.IdleOnly, Schedule: p.Window.String(), PairingResult: pairResult, CoordinatorState: connection, LastHeartbeat: lastHeartbeat,
		PairingIssue: pairIssue, ConnectionIssue: connectionIssue,
		TotalCPU: cpu, TotalMemoryMiB: total, AvailableMemoryMiB: available,
		ShareableCPU: shareCPU, ShareableMemoryMiB: shareMemory, CapacityKnown: err == nil,
	}
	result.Health = result.health(retryAt, attempts)
	return result
}

func (a *runnerApp) cli(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/cli/status" || r.URL.Path == "/cli/diagnostics" {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			writeCLIError(w, http.StatusMethodNotAllowed, errors.New("状态接口需要 GET"))
			return
		}
		s := a.snapshot()
		if r.URL.Path == "/cli/diagnostics" {
			writeCLIJSON(w, http.StatusOK, s.diagnostics())
		} else {
			writeCLIJSON(w, http.StatusOK, s)
		}
		return
	}
	var connection struct {
		ID     string `json:"id"`
		Action string `json:"action"`
	}
	var pair struct {
		Add    bool   `json:"add"`
		Target string `json:"connection_id"`
		URL    string `json:"url"`
		Name   string `json:"name"`
		Code   string `json:"code"`
	}
	var reserve struct {
		CPU       *int `json:"cpu"`
		MemoryMiB *int `json:"memory_mib"`
		admissionEdits
	}
	var args any
	var pause struct {
		For   string `json:"for"`
		Until string `json:"until"`
	}
	emptyOK := false
	switch r.URL.Path {
	case "/cli/connection":
		args = &connection
	case "/cli/pair":
		args = &pair
	case "/cli/reserve":
		args = &reserve
	case "/cli/start":
		args, emptyOK = &struct{}{}, true
	case "/cli/pause":
		args, emptyOK = &pause, true
	default:
		writeCLIError(w, http.StatusNotFound, errors.New("未知 Runner 命令"))
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeCLIError(w, http.StatusMethodNotAllowed, errors.New("此命令需要 POST"))
		return
	}
	if err := decodeCLIRequest(w, r, args, emptyOK); err != nil {
		writeCLIError(w, http.StatusBadRequest, err)
		return
	}

	// Serialize mutations with the panel only after the request is fully read.
	a.actions.Lock()
	defer a.actions.Unlock()
	var err error
	switch r.URL.Path {
	case "/cli/connection":
		err = a.connectionAction(connection.ID, connection.Action)
	case "/cli/pair":
		err = a.pairTeam(r.Context(), pair.URL, pair.Name, pair.Code, pair.Add, pair.Target)
	case "/cli/reserve":
		if reserve.CPU == nil || reserve.MemoryMiB == nil {
			err = errors.New("需提供 cpu 和 memory_mib 两个整数")
		} else {
			err = a.reserve(*reserve.CPU, float64(*reserve.MemoryMiB), reserve.admissionEdits)
		}
	case "/cli/start":
		err = a.start(r)
	case "/cli/pause":
		err = a.pauseSharing(pause.For, pause.Until)
	}
	if err != nil {
		writeCLIError(w, http.StatusBadRequest, err)
		return
	}
	writeCLIJSON(w, http.StatusOK, a.snapshot())
}
