package apps

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/localui"
	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

// A control owns exactly one repository. Its engine, GitHub credentials,
// workflow checks, history, lease journal and async observers never change
// identity when the operator switches the visible repository.
type repositorySlot struct {
	Slot                         string
	PoolID, GitHubID, SavedAppID string
	Settings                     coordinator.Settings
	Paused, Draining             bool
	panel                        *control
}
type repositorySet struct {
	SchemaVersion int `json:"schema_version"`
	Selected      string
	Repositories  []repositorySlot
	Pools         []runnerPool
	Accounts      []githubConnection
}

type repositoryHub struct {
	ctx      context.Context
	dir      string
	reg      *deviceapi.Registry
	onboard  *control
	poolGate sync.RWMutex
	edit     sync.Mutex // serialize membership changes, never held by device requests
	// Lock order: a single control.mu, then hub.mu. Never call into a control
	// or GitHub holding hub.mu. Persist the entire roster in one atomic rename.
	mu          sync.Mutex
	state       repositorySet
	cursor      map[string]int
	claiming    map[string]bool
	updateDrain bool // process-local; never change saved repository or connection policies
}

var slotPattern = regexp.MustCompile("^[a-zA-Z0-9_-]{24}$")
var errChanged = errors.New("仓库连接已更改，请刷新后重试")
var errPaused = errors.New("此仓库已暂停，请先恢复接单")

func (c *control) keyDir() string {
	if c.hub != nil {
		return c.hub.dir
	}
	return c.dir
}

func (h *repositoryHub) newPanel(slot string) (*control, error) {
	dir := h.dir
	if slot != "legacy" {
		if !slotPattern.MatchString(slot) {
			return nil, errors.New("Invalid repository storage ID")
		}
		dir = filepath.Join(dir, "repositories", slot)
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
	}
	tracker, err := coordinator.NewSmokeTracker(dir)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(h.ctx)
	return &control{ctx: ctx, cancel: cancel, dir: dir, reg: h.reg, smoke: tracker, hub: h}, nil
}

func loadRepositories(ctx context.Context, dir string) (*repositoryHub, error) {
	reg, err := deviceapi.Open(dir)
	if err != nil {
		return nil, err
	}
	h := &repositoryHub{ctx: ctx, dir: dir, reg: reg, cursor: map[string]int{}, claiming: map[string]bool{}}
	file := filepath.Join(dir, "settings.json")
	var old savedConfiguration
	if err = store.Load(file, &old); err != nil {
		return nil, err
	}
	if old.SchemaVersion < 2 {
		// Lazy migration: merely opening the app must leave the existing profile
		// and all its journals byte-for-byte unchanged.
		h.state = repositorySet{SchemaVersion: 2, Selected: "legacy", Repositories: []repositorySlot{{Slot: "legacy", Settings: old.Settings}}}
	} else if old.SchemaVersion != 2 && old.SchemaVersion != 3 {
		return nil, errors.New("Unsupported repository settings version")
	} else if err = store.Load(file, &h.state); err != nil {
		return nil, err
	}
	if err := h.state.loadAccounts(); err != nil {
		return nil, err
	}
	if err := h.state.validatePools(); err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			h.close()
		}
	}()
	setupCtx, stop := context.WithCancel(ctx)
	h.onboard = &control{ctx: setupCtx, cancel: stop, dir: filepath.Join(dir, "github-connections"), hub: h, standalone: true}
	h.onboard.restoreSetup()
	selected := false
	slots, ids := map[string]bool{}, map[string]bool{}
	for i, row := range h.state.Repositories {
		id := strings.ToLower(row.Settings.Repository)
		if slots[row.Slot] || ids[id] || id == "" && len(h.state.Repositories) > 1 || row.Draining && !row.Paused {
			return nil, errors.New("Invalid repository roster")
		}
		slots[row.Slot], ids[id] = true, true
		selected = selected || row.Slot == h.state.Selected
		c, err := h.newPanel(row.Slot)
		if err != nil {
			return nil, err
		}
		h.state.Repositories[i].panel = c
		c.paused, c.draining = row.Paused, row.Draining
		c.githubPaused = h.state.blocked(row.GitHubID)
	}
	if !selected {
		return nil, errors.New("Unknown selected repository")
	}
	for _, row := range h.snapshot().Repositories {
		c, s := row.panel, row.Settings
		if s.Repository != "" {
			if err = c.apply(s, false, nil); err != nil {
				return nil, err
			}
		} else {
			c.settings.SmartScheduling = s.SmartScheduling
		}
		c.restoreSetup()
	}
	ok = true
	return h, nil
}

func (h *repositoryHub) close() {
	if p := h.onboard; p != nil {
		p.cancel()
		p.mu.Lock()
		p.retired = true
		p.stopSetupLocked()
		p.mu.Unlock()
	}
	for _, row := range h.snapshot().Repositories {
		if c := row.panel; c != nil {
			c.cancel()
			c.mu.Lock()
			c.retired = true
			c.stopMaintain()
			c.mu.Unlock()
		}
	}
}
func (h *repositoryHub) snapshot() repositorySet {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.copyLocked()
}
func (h *repositoryHub) copyLocked() repositorySet {
	out := h.state
	out.Repositories = slices.Clone(out.Repositories)
	out.Pools = slices.Clone(out.Pools)
	out.Accounts = slices.Clone(out.Accounts)
	return out
}
func (s repositorySet) find(id string) *repositorySlot {
	for i, r := range s.Repositories {
		if id == "" && r.Slot == s.Selected || id != "" && strings.EqualFold(r.Settings.Repository, id) {
			return &s.Repositories[i]
		}
	}
	return nil
}
func (h *repositoryHub) current() *control { return h.snapshot().find("").panel }
func (h *repositoryHub) commitLocked(next repositorySet) error {
	// Keep a single copy of each App credential reference on disk.
	next.Accounts = slices.DeleteFunc(next.Accounts, func(a githubConnection) bool {
		if a.App != nil {
			return false
		}
		r := next.find(a.Anchor)
		return r == nil || r.GitHubID != a.ID
	})
	disk := next
	disk.Repositories = slices.Clone(next.Repositories)
	for i := range disk.Repositories {
		r := &disk.Repositories[i]
		r.SavedAppID = appID(r.Settings.GitHubApp)
		r.Settings.GitHubApp = nil
	}
	if err := store.Save(filepath.Join(h.dir, "settings.json"), disk); err != nil {
		return err
	}
	h.state = next
	return nil
}

// The empty slot can hold a preference for the first repository. It has
// no engine or account binding and cannot authorize work on its own.
func (c *control) setFirstScheduling(enabled bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	h := c.hub
	if h == nil || c.retired || c.engine != nil || c.settings.Repository != "" {
		return errors.New("请指定 --repo、至少 1 个 CPU 和 1024MiB 内存")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.updateDrain {
		return errUpdatePending
	}
	next := h.copyLocked()
	row := next.find("")
	if row == nil || row.panel != c || row.Settings.Repository != "" {
		return errChanged
	}
	row.Settings.SmartScheduling = enabled
	if err := h.commitLocked(next); err != nil {
		return err
	}
	c.settings.SmartScheduling = enabled
	return nil
}

func (h *repositoryHub) save(c *control, s coordinator.Settings) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	next := h.copyLocked()
	for i, r := range next.Repositories {
		if r.panel == c {
			row := &next.Repositories[i]
			row.Settings = s
			if err := next.bind(row); err != nil {
				return err
			}
			a := next.account(row.GitHubID)
			if a == nil || a.Draining || next.blocked(r.GitHubID) && r.GitHubID != row.GitHubID {
				return errChanged
			}
			if a.App == nil && r.Settings.GitHubToken != s.GitHubToken {
				// Invalidate any pending check before publishing a replacement PAT.
				a.checkSequence++
				a.problem = ""
				a.verified = true
			}
			if err := h.commitLocked(next); err != nil {
				return err
			}
			c.githubPaused = next.blocked(row.GitHubID)
			return nil
		}
	}
	return errChanged
}

type repositoryView struct {
	GitHubID     string `json:"github_id"`
	PoolID       string `json:"pool_id"`
	GitHubPaused bool   `json:"github_paused"`
	ID           string `json:"id"`
	Repository   string `json:"repository"`
	Selected     bool   `json:"selected"`
	Paused       bool   `json:"paused"`
	Draining     bool   `json:"draining"`
	Active       int    `json:"active_leases"`
	AuthMode     string `json:"auth_mode"`
	AppSlug      string `json:"app_slug"`
	HasApp       bool   `json:"has_app"`
}

func (c *control) connections() ([]repositoryView, int) {
	views := []repositoryView{}
	total := 0
	if c.hub == nil {
		return views, 0
	}
	state := c.hub.snapshot()
	for _, r := range state.Repositories {
		if r.Settings.Repository == "" {
			continue
		}
		v := repositoryView{GitHubID: r.GitHubID, PoolID: normalizePoolID(r.PoolID), GitHubPaused: state.blocked(r.GitHubID), ID: r.Settings.Repository, Repository: r.Settings.Repository, Selected: r.panel == c, Paused: r.Paused, Draining: r.Draining, AuthMode: r.Settings.AuthMode}
		if a := r.Settings.GitHubApp; a != nil {
			v.AppSlug, v.HasApp = a.Slug, true
		}
		if e := r.panel.routing.Load(); e != nil {
			v.Active = e.Active()
		}

		total += v.Active
		views = append(views, v)
	}
	return views, total
}

func (h *repositoryHub) DeviceReported() error {
	var first error
	for _, r := range h.snapshot().Repositories {
		if !r.Paused && r.Settings.DefaultArch == "" {
			if err := r.panel.DeviceReported(); err != nil && first == nil {
				first = err
			}
		}
	}
	return first
}

var errUpdatePending = errors.New("正在准备软件更新，请在重启后重试。")

func (h *repositoryHub) updatePending() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.updateDrain
}

// UpdateDrain shuts the admission gate under the same lock used to register
// claims. A request admitted just before this point can still receive a JIT.
// Leave renewals, finishes and registration cleanup running across all repos.
func (h *repositoryHub) UpdateDrain(enable bool) (active int, ready bool) {
	h.mu.Lock()
	h.updateDrain = enable
	ready = enable && len(h.claiming) == 0
	h.mu.Unlock()
	if !enable {
		return 0, false
	}
	// A settings save can be waiting for GitHub. Do not stall the updater
	// or hold hub.mu while inspecting a repository.
	if h.edit.TryLock() {
		defer h.edit.Unlock()
	} else {
		ready = false
	}
	state := h.snapshot()
	for _, account := range state.Accounts {
		if account.Draining {
			ready = false
		}
	}
	for _, row := range state.Repositories {
		if e := row.panel.routing.Load(); e != nil {
			active += e.Active()
			// Active excludes finished and expired leases. Their registrations
			// must also have been retired by the cleanup loop.
			if e.HasReservation("", "", nil) {
				ready = false
			}
		}
		if row.Draining || !row.panel.readyForUpdate() {
			ready = false
		}
	}
	return active, ready && active == 0 && h.onboard.readyForUpdate()
}

func (c *control) readyForUpdate() bool {
	if c == nil {
		return true
	}
	if !c.smokeAction.TryLock() {
		return false
	}
	defer c.smokeAction.Unlock()
	if !c.mu.TryRLock() {
		return false
	}
	defer c.mu.RUnlock()
	switch c.setupStatusLocked().Stage {
	case "", "connected", "paused":
		return true
	}
	return false
}

// Only one in-flight claim per device, including while the GitHub API is
// slow. Different devices can make progress independently. Rotate the
// starting repository so a busy queue cannot starve its neighbours.
func (h *repositoryHub) Claim(ctx context.Context, device string, cpus, mem int, arch string) (*protocol.Lease, error) {
	return h.ClaimOffer(ctx, device, protocol.Offer{CPUs: cpus, MemoryMiB: mem, Arch: arch})
}
func (h *repositoryHub) ClaimOffer(ctx context.Context, device string, offer protocol.Offer) (*protocol.Lease, error) {
	h.mu.Lock()
	if h.updateDrain || h.claiming[device] {
		h.mu.Unlock()
		return nil, nil
	}
	h.claiming[device] = true
	state := h.copyLocked()
	rows := state.Repositories
	start := h.cursor[device] % len(rows)
	next := start
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.claiming, device)
		h.cursor[device] = next
		if len(h.cursor) > len(h.reg.List()) {
			for id := range h.cursor {
				if !h.reg.HasDevice(id) {
					delete(h.cursor, id)
				}
			}
		}
	}()
	occupied := 0
	for _, r := range rows {
		if e := r.panel.routing.Load(); e != nil {
			occupied += e.ReservationsFor(device, h.reg)
		}
	}
	if occupied >= max(1, offer.MaxRunners) {
		return nil, nil
	}
	next = (start + 1) % len(rows)
	var first error
	for i := range rows {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		r := rows[(i+start)%len(rows)]
		if r.Paused || state.blocked(r.GitHubID) || !state.poolFor(r.panel).Contains(device) {
			continue
		}
		lease, err := r.panel.ClaimOffer(ctx, device, offer)
		if lease != nil {
			next = (start + i + 1) % len(rows)
			return lease, err
		}
		if err != nil {
			if r.panel.owns(device, "") {
				return nil, err
			}
			if first == nil {
				first = err
			}
		}
	}
	return nil, first
}
func (c *control) owns(device, id string) bool {
	e := c.routing.Load()
	return e != nil && e.HasReservation(device, id, c.reg)
}
func (h *repositoryHub) Renew(ctx context.Context, device, id string) error {
	if id == "" {
		return coordinator.ErrLeaseInvalid
	}
	for _, r := range h.snapshot().Repositories {
		if r.panel.owns(device, id) {
			return r.panel.Renew(ctx, device, id)
		}
	}
	return coordinator.ErrLeaseInvalid
}
func (h *repositoryHub) Finish(ctx context.Context, device, id string) error {
	if id == "" {
		return coordinator.ErrLeaseInvalid
	}
	for _, r := range h.snapshot().Repositories {
		if r.panel.owns(device, id) {
			return r.panel.Finish(ctx, device, id)
		}
	}
	return nil // a duplicate finish after successful cleanup is idempotent
}
func (h *repositoryHub) MenuState() localui.MenuState { return h.current().MenuState() }
func (h *repositoryHub) DesktopSnapshot(lang string) (any, map[string]any) {
	return h.current().DesktopSnapshot(lang)
}
func (h *repositoryHub) DesktopAction(ctx context.Context, action string, f map[string]string, lang string) (any, error) {
	c := h.current()
	if id := f["connection_id"]; id != "" {
		row := h.snapshot().find(id)
		if row == nil || row.panel != c {
			return nil, errChanged
		}
	}
	switch action {
	case "github-inspect", "github-import", "github-replace-key", "github-secure-key",
		"github-connect", "github-cancel", "github-connection", "pool-save", "pool-delete", "pool-assign":
		return h.manage(ctx, action, f)
	case "app-repositories":
		repos, err := h.appRepositories(ctx, f["id"])
		return map[string]any{"repositories": repos}, err
	case "connection-add":
		source := f["id"]
		if source == "" {
			source = f["connection_id"]
		}
		return nil, h.addWithPool(ctx, source, f["auth_mode"], f["repository"], f["repositories"], f["token"], f["pool_id"])
	case "connection":
		return nil, h.change(f["id"], f["action"])
	}
	return c.DesktopAction(ctx, action, f, lang)
}
func (h *repositoryHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.serveConnections(w, r) {
		return
	}
	// Pending App registrations belong to their starting controller, even if
	// the selected repository has changed in another window.
	c := h.current()
	if r.Method == "GET" && (r.URL.Path == "/github-app/start" || r.URL.Path == "/github-app/return") {
		for _, row := range append(h.snapshot().Repositories, repositorySlot{panel: h.onboard}) {
			p := row.panel
			if p == nil {
				continue
			}
			p.mu.RLock()
			s := p.setup
			match := s != nil && (s.start != "" && s.start == r.URL.Query().Get("ticket") || s.state != "" && s.state == r.URL.Query().Get("state"))
			p.mu.RUnlock()
			if match {
				c = p
				break
			}
		}
	}
	if r.Method == "GET" && r.URL.Path == "/cli/smoke" {
		if id := r.URL.Query().Get("check_id"); id != "" {
			for _, row := range h.snapshot().Repositories {
				if row.panel.smoke.Current().ID == id {
					c = row.panel
					break
				}
			}
		}
	}
	if r.Method == "GET" && r.URL.Path == "/activity" && r.URL.Query().Has("repository") && r.URL.Query().Get("repository") != c.statusReport()["repository"] {
		http.Error(w, errChanged.Error(), 409)
		return
	}
	if r.Method == "POST" && (r.URL.Path == "/smoke" || r.URL.Path == "/github-app/cancel" || r.URL.Path == "/github-app/new" || r.URL.Path == "/settings") && (r.ParseForm() != nil || r.PostForm.Get("connection_id") != c.statusReport()["repository"]) {
		http.Error(w, errChanged.Error(), 409)
		return
	}
	c.ServeHTTP(w, r)
}
func (h *repositoryHub) watchDrains(ctx context.Context) {
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			for _, a := range h.snapshot().Accounts {
				if a.Draining {
					if err := h.changeAccount(a.ID, "finalize"); err != nil {
						h.current().record(err)
					}
				}
			}
			for _, r := range h.snapshot().Repositories {
				if r.Draining && !r.panel.owns("", "") {
					if err := h.change(r.Settings.Repository, "finalize"); err != nil {
						r.panel.record(err)
					}
				}
			}
		}
	}
}
