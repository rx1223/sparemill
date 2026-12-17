package apps

import (
	"encoding/json"
	"errors"
	"net/url"
	"runtime"

	"github.com/rx1223/sparemill/internal/localui"
)

// The copy button and CLI use this explicit allowlist. Device names, addresses,
// invitations, credentials, error text and subprocess output stay out of reports.
type runnerDiagnostics struct {
	Health           runnerHealth `json:"health"`
	Version          string       `json:"version"`
	OS               string       `json:"os"`
	Arch             string       `json:"arch"`
	Paired           bool         `json:"paired"`
	PairingResult    string       `json:"pairing_result"`
	PairingIssue     string       `json:"pairing_issue,omitempty"`
	CoordinatorState string       `json:"coordinator_state"`
	ConnectionIssue  string       `json:"connection_issue,omitempty"`
	LastHeartbeat    string       `json:"last_heartbeat,omitempty"`
	MultipassState   string       `json:"multipass_state"`
	State            string       `json:"state"`
	Activity         string       `json:"activity"`
	OnlyOnAC         bool         `json:"only_on_ac"`
	CapacityKnown    bool         `json:"capacity_known"`
	ShareableCPU     int          `json:"shareable_cpu"`
	ShareableMiB     int          `json:"shareable_memory_mib"`
}

func (s runnerSnapshot) diagnostics() runnerDiagnostics {
	return runnerDiagnostics{
		Health:  s.Health,
		Version: localui.Version, OS: runtime.GOOS, Arch: runtime.GOARCH,
		Paired: s.Paired, PairingResult: s.PairingResult, PairingIssue: s.PairingIssue, MultipassState: s.MultipassState,
		ConnectionIssue:  s.ConnectionIssue,
		CoordinatorState: s.CoordinatorState, LastHeartbeat: s.LastHeartbeat,
		State: s.State, Activity: s.Activity, OnlyOnAC: s.OnlyOnAC,
		CapacityKnown: s.CapacityKnown, ShareableCPU: s.ShareableCPU, ShareableMiB: s.ShareableMemoryMiB,
	}
}

func (d runnerDiagnostics) text() string {
	b, _ := json.MarshalIndent(d, "", "  ")
	return string(b)
}

func (a *runnerApp) recordPair(result, message string) error {
	return a.recordPairIssue(result, "", message)
}

func (a *runnerApp) recordPairIssue(result, issue, message string) error {
	a.mu.Lock()
	a.pairResult, a.pairIssue = result, issue
	a.mu.Unlock()
	if message != "" {
		return errors.New(message)
	}
	return nil
}

func coordinatorResult(err error) string {
	if err == nil {
		return "connected"
	}
	var status interface{ StatusCode() int }
	if errors.As(err, &status) {
		if status.StatusCode() == 401 || status.StatusCode() == 403 {
			return "access_denied"
		}
		return "unexpected_response"
	}
	var transport *url.Error
	if errors.As(err, &transport) {
		return "unreachable"
	}
	return "unexpected_response"
}

func (s runnerSnapshot) nextAction() string {
	if !s.Paired {
		return ""
	}
	if s.CoordinatorState != "access_denied" && len(s.Connections) > 0 && s.Connections[0].ConnectionHint != "" {
		return s.Connections[0].ConnectionHint
	}
	switch s.CoordinatorState {
	case "unreachable":
		return "上次连接 Coordinator 失败。请连接公司的 Tailscale 或 VPN，再确认管理员提供的设备 API 地址。"
	case "access_denied":
		if s.phase == "share" {
			return "Coordinator 拒绝了这台设备的凭据。请先暂停接新任务，再请管理员核对设备授权，使用新邀请重新配对。"
		}
		return "Coordinator 拒绝了这台设备的凭据。请管理员核对设备授权，如已撤销，请用新邀请重新配对。"
	case "unexpected_response":
		return "Coordinator 未能接收最近的设备报告。请让管理员检查设备 API 地址和服务状态。"
	}
	if (s.State == "paused" || s.State == "accepting") && s.LocalActivity.WarmVMs == 0 && s.CapacityKnown && (s.ShareableCPU < 1 || s.ShareableMemoryMiB < 512) {
		return "当前可共享资源不足。等本机释放内存，或调整「资源设置」中的预留量。"
	}
	return ""
}
