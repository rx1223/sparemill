package apps

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/rx1223/sparemill/internal/deviceapi"
)

// v0.12 stored exactly one pairing and unqualified VM / progress journals.
// That pairing alone keeps the legacy ID, even after another team is selected.
// New IDs are independent of device credentials, names and addresses.
const legacyTeamID = "legacy"

type runnerTeam struct {
	ID, Name, CoordinatorURL, Token string
	PairingDigest                   string `json:",omitempty"`
	Paused                          bool   `json:",omitempty"`
	Draining                        bool   `json:",omitempty"`
}

type runnerConnectionView struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	CoordinatorURL   string `json:"coordinator_url"`
	Selected         bool   `json:"selected"`
	Paused           bool   `json:"paused"`
	Draining         bool   `json:"draining"`
	Busy             bool   `json:"busy"`
	ActiveLeases     int    `json:"active_leases"`
	CoordinatorState string `json:"coordinator_state"`
	ConnectionIssue  string `json:"connection_issue,omitempty"`
	ConnectionHint   string `json:"connection_hint,omitempty"`
	LastHeartbeat    string `json:"last_heartbeat,omitempty"`
}

type runnerPresence struct {
	result  string
	at      time.Time
	problem deviceapi.NetworkProblem
}

func teamAddress(address string) string {
	return strings.ToLower(strings.TrimRight(strings.TrimSpace(address), "/"))
}

// Always return a copy. The selected pairing stays in the original fields so
// loading a v0.12 profile requires neither a rewrite nor a fresh invitation.
func (p runnerPrefs) teams() []runnerTeam {
	if p.Token == "" {
		return nil
	}
	id := p.ConnectionID
	if id == "" {
		id = legacyTeamID
	}
	selected := runnerTeam{ID: id, Name: p.Name, CoordinatorURL: p.CoordinatorURL, Token: p.Token, PairingDigest: p.PairingDigest, Paused: p.Paused, Draining: p.Draining}
	return append([]runnerTeam{selected}, p.OtherTeams...)
}

func (p *runnerPrefs) setTeams(teams []runnerTeam) {
	if len(teams) == 0 {
		*p = runnerPrefs{Name: p.Name, Resources: p.Resources}
		return
	}
	t := teams[0]
	p.Name, p.CoordinatorURL, p.Token, p.PairingDigest = t.Name, t.CoordinatorURL, t.Token, t.PairingDigest
	p.ConnectionID, p.Paused, p.Draining = t.ID, t.Paused, t.Draining
	if p.ConnectionID == legacyTeamID {
		p.ConnectionID = ""
	}
	p.OtherTeams = slices.Clone(teams[1:])
}

func (p runnerPrefs) team(id string) (runnerTeam, bool) {
	for _, t := range p.teams() {
		if t.ID == id {
			return t, true
		}
	}
	return runnerTeam{}, false
}

// A draining team is retained only until its last VM is reclaimed.
func (p runnerPrefs) hasPairing() bool {
	return slices.ContainsFunc(p.teams(), func(t runnerTeam) bool { return !t.Draining })
}

func (p runnerPrefs) enabled() bool {
	for _, t := range p.teams() {
		if !t.Paused && !t.Draining {
			return true
		}
	}
	return false
}

func (p runnerPrefs) validateTeams() error {
	ids := map[string]bool{}
	hosts := map[string]bool{}
	if p.Token == "" && len(p.OtherTeams) > 0 {
		return errors.New("团队连接设置无效")
	}
	for _, t := range p.teams() {
		addr := teamAddress(t.CoordinatorURL)
		if t.ID == "" || strings.ContainsAny(t.ID, "/.\\") || ids[t.ID] || t.Token == "" || hosts[addr] {
			return errors.New("团队连接设置无效")
		}
		if _, err := deviceapi.NewClient(t.CoordinatorURL, t.Token); err != nil {
			return err
		}
		ids[t.ID], hosts[addr] = true, true
	}
	return nil
}

// The host cap is small. Count the leases rather than maintaining a second
// mutable table that could get out of sync after a duplicate finish.
func (a *runnerApp) activeFor(team string) int {
	n := 0
	for _, owner := range a.activeLeases {
		if owner == team {
			n++
		}
	}
	return n
}

// Caller holds mu. No pairing token or invitation digest is in the DTO.
func (a *runnerApp) connectionViews() []runnerConnectionView {
	teams := a.prefs.teams()
	out := make([]runnerConnectionView, 0, len(teams))
	for i, t := range teams {
		info := a.presence[t.ID]
		if i == 0 {
			info.result, info.at = a.connection, a.connectionAt
		}
		active := a.activeFor(t.ID)
		v := runnerConnectionView{ID: t.ID, Name: t.Name, CoordinatorURL: t.CoordinatorURL, Selected: i == 0, Paused: t.Paused, Draining: t.Draining, Busy: active != 0, ActiveLeases: active, CoordinatorState: info.result}
		if v.CoordinatorState == "" {
			v.CoordinatorState = "unchecked"
		}
		v.ConnectionIssue, v.ConnectionHint = info.problem.Code, info.problem.Hint
		if !info.at.IsZero() {
			v.LastHeartbeat = info.at.UTC().Format(time.RFC3339)
		}
		out = append(out, v)
	}
	return out
}

func (a *runnerApp) connectionForm(r *http.Request) error {
	return a.connectionAction(r.PostForm.Get("id"), r.PostForm.Get("action"))
}

func canStartWith(teams []runnerConnectionView) bool {
	for _, t := range teams {
		if !t.Paused && !t.Draining && t.CoordinatorState != "access_denied" {
			return true
		}
	}
	return false
}

// Caller holds actions. A request racing an in-flight claim is rechecked by
// the router when the offer comes back. Once accepted, work always drains.
func (a *runnerApp) connectionAction(id, action string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed || a.updateReady || a.ctx.Err() != nil {
		return errors.New("程序正在退出")
	}
	if a.phase == "recover" || a.recoveryFailed {
		return errors.New("重新配对前，请先完成上一台虚拟机的回收")
	}
	teams := a.prefs.teams()
	i := slices.IndexFunc(teams, func(t runnerTeam) bool { return t.ID == id })
	if i < 0 {
		return errors.New("找不到此团队连接，请刷新后重试")
	}
	if teams[i].Draining && action != "disconnect" {
		return errors.New("当前任务结束后将断开此连接")
	}
	switch action {
	case "pause":
		teams[i].Paused = true
	case "resume":
		teams[i].Paused = false
	case "switch":
		teams[0], teams[i] = teams[i], teams[0]
	case "disconnect":
		if a.activeFor(id) > 0 {
			teams[i].Paused, teams[i].Draining = true, true
		} else {
			teams = slices.Delete(teams, i, i+1)
		}
	default:
		return errors.New("未知团队连接操作")
	}
	if err := a.saveTeamsLocked(teams); err != nil {
		return err
	}
	if action == "switch" {
		a.nextTeam = id
		a.switchVersion++
	}
	return nil
}

// Caller holds actions and mu. Only remove a draining pairing after the host
// has purged its VM or successfully recovered it following an interruption.
func (a *runnerApp) removeDrainedLocked() error {
	teams := a.prefs.teams()
	keep := slices.DeleteFunc(teams, func(t runnerTeam) bool { return t.Draining && a.activeFor(t.ID) == 0 })
	if len(keep) == len(teams) {
		return nil
	}
	return a.saveTeamsLocked(keep)
}

func (a *runnerApp) saveTeamsLocked(teams []runnerTeam) error {
	p := a.prefs
	p.setTeams(teams)
	if !p.hasPairing() {
		p.ShareAtLogin = false
	}
	if !p.enabled() {
		p.ResumeAt = nil
	}
	if err := a.saveLocked(p); err != nil {
		return err
	}
	if !p.enabled() {
		a.clearResumeLocked()
	}
	if len(teams) == 0 && a.phase == "share" {
		close(a.drain)
		a.phase = "drain"
	}
	select {
	case a.resourcesChanged <- struct{}{}:
	default:
	}
	return nil
}
