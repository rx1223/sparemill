package apps

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/rx1223/sparemill/internal/appsecret"
	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/githubapp"
	"github.com/rx1223/sparemill/internal/store"
)

// An installation can remain connected with zero repositories. A PAT stays
// private to its original slot, including when retained as a fallback.
// Verification is a point-in-time observation, never a persisted entitlement.
type githubConnection struct {
	ID, Anchor       string
	App              *coordinator.AppInstallation
	Paused, Draining bool
	verified         bool
	problem          string
	checkSequence    uint64 // in memory only, latest verification wins
}
type githubConnectionView struct {
	ID              string   `json:"id"`
	Owner           string   `json:"owner"`
	AuthMode        string   `json:"auth_mode"`
	AppSlug         string   `json:"app_slug"`
	KeyStorage      string   `json:"key_storage"`
	Paused          bool     `json:"paused"`
	Draining        bool     `json:"draining"`
	RepositoryCount int      `json:"repository_count"`
	Repositories    []string `json:"repositories"`
	Status          string   `json:"status"`
	Error           string   `json:"error"`
}

func appID(a *coordinator.AppInstallation) string {
	if a == nil {
		return ""
	}
	return fmt.Sprintf("app-%d-%d", a.AppID, a.InstallationID)
}
func ownerOf(repo string) string { owner, _, _ := strings.Cut(repo, "/"); return owner }
func (s repositorySet) account(id string) *githubConnection {
	for i := range s.Accounts {
		if s.Accounts[i].ID == id {
			return &s.Accounts[i]
		}
	}
	return nil
}
func (s repositorySet) source(id string) *githubConnection {
	if id == "" {
		return nil
	}
	if a := s.account(id); a != nil {
		return a
	}
	// Repository names are still accepted from 0.13 clients.
	if row := s.find(id); row != nil && !row.Draining {
		return s.account(appID(row.Settings.GitHubApp))
	}
	return nil
}
func (s repositorySet) blocked(id string) bool {
	if id == "" {
		return false
	}
	a := s.account(id)
	return a == nil || a.Paused || a.Draining
}
func (s *repositorySet) ensureApp(repo string, app *coordinator.AppInstallation) error {
	id := appID(app)
	if app == nil || app.AppID <= 0 || app.InstallationID <= 0 || githubapp.InstallURL(app.Slug) == "" || app.KeyRef == "" {
		return errAppScope
	}
	if a := s.account(id); a != nil {
		if a.App == nil || *a.App != *app || !strings.EqualFold(ownerOf(a.Anchor), ownerOf(repo)) {
			return errAppScope
		}
		return nil
	}
	s.Accounts = append(s.Accounts, githubConnection{ID: id, Anchor: repo, App: app})
	return nil
}
func (s *repositorySet) bind(r *repositorySlot) error {
	cfg := &r.Settings
	if cfg.Repository == "" {
		return nil
	}
	if cfg.GitHubApp != nil {
		if err := s.ensureApp(cfg.Repository, cfg.GitHubApp); err != nil {
			return err
		}
		cfg.GitHubApp = s.account(appID(cfg.GitHubApp)).App
	}
	if cfg.AuthMode == "app" {
		r.GitHubID = appID(cfg.GitHubApp)
		if r.GitHubID == "" {
			return errAppScope
		}
	} else {
		cfg.AuthMode = "pat"
		r.GitHubID = "pat-" + r.Slot
		if a := s.account(r.GitHubID); a == nil {
			s.Accounts = append(s.Accounts, githubConnection{ID: r.GitHubID, Anchor: cfg.Repository})
		} else {
			a.Anchor = cfg.Repository
		}
	}
	return nil
}
func (s *repositorySet) loadAccounts() error {
	if s.SchemaVersion < 3 {
		s.Accounts = nil
		for i := range s.Repositories {
			r := &s.Repositories[i]
			r.PoolID = allDevices
			if r.Settings.Repository == "" {
				r.PoolID = noDevices
			}
			if err := s.bind(r); err != nil {
				return err
			}
		}
		s.SchemaVersion = 3
		return nil
	}
	seen := map[string]bool{}
	for _, a := range s.Accounts {
		if a.ID == "" || seen[a.ID] || a.Draining && !a.Paused || repositorySlug(a.Anchor) == "" {
			return errChanged
		}
		seen[a.ID] = true
		if a.App != nil {
			if appID(a.App) != a.ID || s.ensureApp(a.Anchor, a.App) != nil {
				return errAppScope
			}
		} else if row := s.find(a.Anchor); row == nil || row.GitHubID != a.ID || a.ID != "pat-"+row.Slot {
			return errChanged
		}
	}
	for i := range s.Repositories {
		r := &s.Repositories[i]
		if r.PoolID == "" {
			return errPoolChanged
		}
		if r.Settings.Repository == "" {
			if r.GitHubID != "" || r.SavedAppID != "" || r.PoolID != noDevices {
				return errChanged
			}
			continue
		}
		if r.Settings.GitHubApp != nil {
			return errChanged
		}
		if r.SavedAppID != "" {
			a := s.account(r.SavedAppID)
			if a == nil || a.App == nil || !strings.EqualFold(ownerOf(a.Anchor), ownerOf(r.Settings.Repository)) {
				return errAppScope
			}
			r.Settings.GitHubApp = a.App
		}
		a := s.account(r.GitHubID)
		if a == nil {
			return errChanged
		}
		switch r.Settings.AuthMode {
		case "app":
			if a.App == nil || a.ID != r.SavedAppID {
				return errAppScope
			}
		case "pat":
			if a.App != nil || a.ID != "pat-"+r.Slot {
				return errChanged
			}
		default:
			return errChanged
		}
	}
	return nil
}

func (h *repositoryHub) installConnection(repo string, app coordinator.AppInstallation) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	next := h.copyLocked()
	if err := next.ensureApp(repo, &app); err != nil {
		return err
	}
	next.account(appID(&app)).verified = true
	return h.commitLocked(next)
}
func (h *repositoryHub) githubSetupStatus() appStatus {
	p := h.onboard
	if p == nil {
		return appStatus{}
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	v := p.setupStatusLocked()
	if v.Stage == "connected" {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.state.blocked(v.ConnectionID) {
			return appStatus{}
		}
		for _, row := range h.state.Repositories {
			if row.GitHubID == v.ConnectionID {
				return appStatus{}
			}
		}
	}
	return v
}

func (c *control) managementViews() ([]githubConnectionView, []runnerPool, appStatus) {
	h := c.hub
	out := []githubConnectionView{}
	var setup appStatus
	if h == nil {
		return out, []runnerPool{}, setup
	}
	setup = h.githubSetupStatus()
	s := h.snapshot()
	for _, a := range s.Accounts {
		v := githubConnectionView{ID: a.ID, Owner: ownerOf(a.Anchor), AuthMode: "pat", Paused: a.Paused, Draining: a.Draining, Status: "unchecked", Error: a.problem, Repositories: []string{}}
		if a.App != nil {
			v.AuthMode = "app"
			v.AppSlug = a.App.Slug
			v.KeyStorage = appsecret.Storage(a.App.KeyRef)
		}
		for _, r := range s.Repositories {
			if r.GitHubID == a.ID {
				v.Repositories = append(v.Repositories, r.Settings.Repository)
			}
		}
		v.RepositoryCount = len(v.Repositories)
		switch {
		case a.Draining:
			v.Status = "draining"
		case a.Paused:
			v.Status = "paused"
		case a.problem != "":
			v.Status = "error"
		case a.verified:
			v.Status = "connected"
		}
		out = append(out, v)
	}
	return out, h.poolViews(), setup
}

// A repository can move between credentials while GitHub is responding.
// Pin each check to its original controllers and credential versions.
type verificationTarget struct {
	repository string
	panel      *control
	engine     *coordinator.Coordinator
}

func (s repositorySet) verificationTargets(id string) []verificationTarget {
	var targets []verificationTarget
	for _, r := range s.Repositories {
		if r.GitHubID == id {
			targets = append(targets, verificationTarget{
				repository: r.Settings.Repository, panel: r.panel,
				engine: r.panel.routing.Load(),
			})
		}
	}
	return targets
}

func (h *repositoryHub) verifyAccount(ctx context.Context, id string) error {
	h.mu.Lock()
	live := h.state.account(id)
	if live == nil || live.Draining {
		h.mu.Unlock()
		return errChanged
	}
	live.checkSequence++
	a := *live
	targets := h.state.verificationTargets(id)
	h.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var err error
	var names []string
	if a.App != nil {
		names, err = coordinator.AppRepositories(ctx, coordinator.Settings{Repository: a.Anchor, GitHubApp: a.App}, h.dir)
	} else if len(targets) != 1 {
		return errChanged
	}
	for _, target := range targets {
		if err != nil {
			break
		}
		if a.App != nil && !slices.ContainsFunc(names, func(name string) bool { return strings.EqualFold(name, target.repository) }) {
			err = errAppScope
			break
		}
		// A settings save publishes the roster before swapping the engine.
		// Wait for that critical section, but never hold a lock across HTTP.
		target.panel.mu.RLock()
		stale := target.panel.retired || target.engine == nil || target.panel.engine != target.engine
		target.panel.mu.RUnlock()
		if stale {
			return errChanged
		}
		err = target.engine.Check(ctx)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	current := h.state.account(id)
	if current == nil || current.Draining || current.App != a.App || current.Anchor != a.Anchor ||
		current.checkSequence != a.checkSequence || !slices.Equal(targets, h.state.verificationTargets(id)) {
		return errChanged
	}
	current.verified = err == nil
	current.problem = ""
	if err != nil {
		current.problem = "GitHub verification failed"
	}
	return err
}

// Atomically suspend the matching controllers. Existing leases still renew
// and finish. Keep their keys until every reservation has been cleaned up.
func (h *repositoryHub) changeAccount(id, action string) error {
	h.edit.Lock()
	defer h.edit.Unlock()
	before := h.snapshot()
	old := before.account(id)
	if old == nil {
		return errChanged
	}
	if action == "finalize" && !old.Draining {
		return nil
	}
	if old.Draining && action == "resume" {
		return errDraining
	}
	if action != "pause" && action != "resume" && action != "disconnect" && action != "finalize" {
		return errors.New("无效的连接操作")
	}
	disconnect := action == "disconnect" || action == "finalize"
	busy := false
	locked := map[*control]bool{}
	for _, r := range before.Repositories {
		if r.GitHubID != id && !(disconnect && appID(r.Settings.GitHubApp) == id) {
			continue
		}
		c := r.panel
		c.mu.Lock()
		defer c.mu.Unlock()
		locked[c] = true
		if c.retired || c.setup != nil && c.setup.stage == "exchanging" {
			return errChanged
		}
		if r.GitHubID == id && c.owns("", "") {
			busy = true
		}
	}
	if action == "finalize" && busy {
		return nil
	}
	if action != "resume" {
		for _, r := range before.Repositories {
			c := r.panel
			if r.GitHubID == id && c.engine != nil && c.settings.HostedFallback {
				defer c.restoreMonitorLocked()
				if err := c.resetBeforeDetachLocked(); err != nil {
					return err
				}
			}
		}
	}
	h.mu.Lock()
	next := h.copyLocked()
	a := next.account(id)
	if a == nil {
		h.mu.Unlock()
		return errChanged
	}
	a.Paused = action != "resume"
	a.Draining = disconnect && busy
	remove := disconnect && !busy
	var retired []*control
	kept := next.Repositories[:0]
	for _, r := range next.Repositories {
		if r.GitHubID == id || disconnect && appID(r.Settings.GitHubApp) == id {
			if !locked[r.panel] {
				h.mu.Unlock()
				return errChanged
			}
			if remove {
				if r.GitHubID == id {
					retired = append(retired, r.panel)
					continue
				}
				r.Settings.GitHubApp = nil
				r.SavedAppID = ""
			}
		}
		kept = append(kept, r)
	}
	next.Repositories = kept
	if remove {
		next.Accounts = slices.DeleteFunc(next.Accounts, func(x githubConnection) bool { return x.ID == id })
	}
	var blank *control
	if len(kept) == 0 {
		slot := store.Secret(18)
		var err error
		blank, err = h.newPanel(slot)
		if err != nil {
			h.mu.Unlock()
			return err
		}
		next.Repositories = []repositorySlot{{Slot: slot, panel: blank, PoolID: noDevices}}
	}
	if next.find("") == nil {
		next.Selected = next.Repositories[0].Slot
	}
	err := h.commitLocked(next)
	h.mu.Unlock()
	if err != nil {
		if blank != nil {
			blank.cancel()
		}
		return err
	}
	for _, c := range retired {
		c.retired = true
		c.cancel()
		c.stopSetupLocked()
		c.stopMaintain()
	}
	for _, r := range next.Repositories {
		c := r.panel
		if !locked[c] {
			continue
		}
		c.settings.GitHubApp = r.Settings.GitHubApp
		if r.GitHubID != id {
			continue
		}
		c.githubPaused = next.blocked(id)
		c.stopMaintain()
		if c.engine != nil {
			c.startMaintain()
		}
	}
	if remove && old.App != nil {
		return h.deleteUnusedKey(old.App.KeyRef)
	}
	return nil
}

func (h *repositoryHub) deleteUnusedKey(ref string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, a := range h.state.Accounts {
		if a.App != nil && a.App.KeyRef == ref {
			return nil
		}
	}
	return appsecret.Delete(h.dir, ref)
}
func (h *repositoryHub) startConnection(ctx context.Context, f map[string]string) (string, error) {
	kind, org, repo := f["account_type"], strings.TrimSpace(f["organization"]), f["repository"]
	read := f["workflow_read"] == "true"
	if err := os.MkdirAll(h.onboard.dir, 0700); err != nil {
		return "", err
	}
	if kind == "" && org == "" {
		// Older desktops and the --repo CLI option supply a known repository.
		return h.onboard.startAppSetup(ctx, repo, read)
	}
	if repo != "" || kind != "personal" && kind != "organization" || kind == "personal" && org != "" {
		return "", errors.New("请选择个人账号或组织")
	}
	if kind == "organization" && !githubapp.ValidOwner(org) {
		return "", errors.New("请填写有效的 GitHub 组织名（无需仓库地址）")
	}
	return h.onboard.startRegistration(ctx, pendingRegistration{AccountType: kind, Organization: org}, githubapp.RegistrationOptions{
		WorkflowRead: read, VariablesWrite: f["variables_write"] == "true", SmartFallback: f["smart_fallback_permissions"] == "true",
	})
}
