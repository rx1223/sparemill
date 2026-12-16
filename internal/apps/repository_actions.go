package apps

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rx1223/sparemill/internal/cli"
	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/githubapp"
	"github.com/rx1223/sparemill/internal/localui"
	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

var errRepositoryExists = errors.New("仓库已连接或在列表中重复")
var errDraining = errors.New("正在等待任务结束和临时 Runner 清理")
var errAppScope = errors.New("请选择同一 GitHub App 已获授权的私有仓库")

func (h *repositoryHub) appRepositories(ctx context.Context, id string) ([]string, error) {
	state := h.snapshot()
	source := state.source(id)
	if source == nil || source.App == nil || source.Paused || source.Draining {
		return nil, errAppScope
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	repos, err := coordinator.AppRepositories(ctx, coordinator.Settings{Repository: source.Anchor, GitHubApp: source.App}, h.dir)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, repo := range repos {
		if state.find(repo) == nil {
			out = append(out, repo)
		}
	}
	return out, nil
}

// Verify every selected repository before committing any part of the batch.
// The source PAT is never inherited, even when that source also has an App.
func (h *repositoryHub) addWithPool(ctx context.Context, id, mode, repo, repos, token, poolID string) error {
	state := h.snapshot()
	if poolID == "" {
		poolID = noDevices
	}
	if !state.validPool(poolID) {
		return errPoolChanged
	}
	source := state.source(id)
	token = strings.TrimSpace(token)
	var names []string
	switch mode {
	case "app":
		if source == nil || source.App == nil || source.Paused || source.Draining || token != "" || repo != "" {
			return errAppScope
		}
		names = strings.Fields(repos)
	case "pat":
		if token == "" || repos != "" {
			return errors.New("请粘贴在 GitHub 生成的 Fine-grained personal access token")
		}
		names = []string{repo}
	default:
		return errors.New("Invalid GitHub authentication mode")
	}
	if len(names) == 0 {
		return errors.New("请选择要添加的仓库")
	}
	seen := map[string]bool{}
	for i, name := range names {
		slug := repositorySlug(name)
		if slug == "" {
			return errors.New("请填写 github.com 私有仓库的首页、克隆地址或 owner/repo")
		}
		key := strings.ToLower(slug)
		if state.find(slug) != nil || seen[key] {
			return errRepositoryExists
		}
		if mode == "app" && !strings.EqualFold(strings.Split(slug, "/")[0], ownerOf(source.Anchor)) {
			return errAppScope
		}
		names[i], seen[key] = slug, true
	}
	ctx, cancel := context.WithTimeout(ctx, 32*time.Second)
	defer cancel()
	if mode == "app" {
		available, err := h.appRepositories(ctx, id)
		if err != nil {
			return err
		}
		for i, name := range names {
			j := slices.IndexFunc(available, func(s string) bool { return strings.EqualFold(name, s) })
			if j < 0 {
				return errAppScope
			}
			names[i] = available[j]
		}
	}
	// Only the first repository in the initial selection inherits the
	// empty slot's opt-in. Build its engine with the same setting we save.
	selected := state.find("")
	firstSmart := selected.Settings.Repository == "" && selected.Settings.SmartScheduling
	added := make([]repositorySlot, len(names))
	committed := false
	defer func() {
		if !committed {
			for _, r := range added {
				if r.panel != nil {
					r.panel.cancel()
					_ = os.Remove(r.panel.dir)
				}
			}
		}
	}()
	var group sync.WaitGroup
	var once sync.Once
	var failure error
	jobs := make(chan int, len(names))
	for i := range names {
		jobs <- i
	}
	close(jobs)
	for range min(4, len(names)) {
		group.Add(1)
		go func() {
			defer group.Done()
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				s := coordinator.Settings{Repository: names[i], CPUs: protocol.DefaultCPUs, MemoryMiB: protocol.DefaultMemoryMiB, AuthMode: mode, GitHubToken: token,
					SmartScheduling: i == 0 && firstSmart}
				if mode == "app" {
					s.GitHubApp = source.App
				}
				slot := store.Secret(18)
				p, err := h.newPanel(slot)
				if err == nil {
					added[i] = repositorySlot{Slot: slot, Settings: s, panel: p, PoolID: poolID}
					p.settings = s
					p.engine, err = coordinator.NewWithKeyDir(s, p.dir, h.dir)
					if err == nil {
						err = p.engine.Check(ctx)
						p.routing.Store(p.engine)
					}
				}
				if err != nil {
					once.Do(func() { failure = fmt.Errorf("%s · %w", s.Repository, err); cancel() })
					return
				}
			}
		}()
	}
	group.Wait()
	if failure != nil {
		return failure
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// Leave pause and disconnect usable during remote permission checks.
	h.edit.Lock()
	defer h.edit.Unlock()
	var empty *control
	if row := h.snapshot().find(""); row.Settings.Repository == "" {
		empty = row.panel
		empty.mu.Lock()
		defer empty.mu.Unlock()
		if empty.engine != nil || empty.setup != nil || empty.retired {
			return errChanged
		}
	}
	// The user may change the preference or connect another repository
	// while GitHub is checking permissions. Do not apply a stale opt-in.
	if firstSmart != (empty != nil && empty.settings.SmartScheduling) {
		return errChanged
	}
	h.mu.Lock()
	next := h.copyLocked()
	for _, name := range names {
		if next.find(name) != nil {
			h.mu.Unlock()
			return errRepositoryExists
		}
	}
	if !next.validPool(poolID) || h.ctx.Err() != nil || ctx.Err() != nil {
		h.mu.Unlock()
		return errChanged
	}
	if mode == "app" {
		now := next.source(id)
		if now == nil || now.App != source.App || now.Paused || now.Draining {
			h.mu.Unlock()
			return errChanged
		}
	}
	if empty != nil {
		next.Repositories = nil
	}
	// GitHub validation can take seconds. Choose the initial architecture
	// from the pool membership at commit time, not the stale picker snapshot.
	policy := runnerPool{ID: poolID}
	if i := next.poolIndex(poolID); i >= 0 {
		policy = next.Pools[i]
	}
	arch := recommendedArch(policy.eligible(h.reg.Snapshots(time.Now())), protocol.DefaultCPUs, protocol.DefaultMemoryMiB)
	for i := range added {
		if arch != "" {
			added[i].Settings.DefaultArch = arch
			added[i].panel.settings.DefaultArch = arch
			added[i].panel.engine.SetDefaultArch(arch)
		}
		if err := next.bind(&added[i]); err != nil {
			h.mu.Unlock()
			return err
		}
		a := next.account(added[i].GitHubID)
		a.verified = true
		a.problem = ""
	}
	next.Repositories = append(next.Repositories, added...)
	next.Selected = added[0].Slot
	err := h.commitLocked(next)
	h.mu.Unlock()
	if err != nil {
		return err
	}
	committed = true
	if empty != nil {
		empty.retired = true
		empty.cancel()
	}
	for _, row := range added {
		c := row.panel
		c.mu.Lock()
		if !c.retired && c.stop == nil {
			c.startMaintain()
		}
		c.mu.Unlock()
	}
	return nil
}

// Stop the writer before resetting the GitHub variable. A failed reset must
// leave credentials and the original monitoring policy intact for recovery.
// The caller holds control.mu, but must not hold hub.mu while waiting.
func (c *control) resetBeforeDetachLocked() error {
	c.stopMaintain()
	ctx, cancel := context.WithTimeout(c.ctx, 12*time.Second)
	defer cancel()
	return c.engine.ResetHosted(ctx)
}

func (c *control) restoreMonitorLocked() {
	if c.stop == nil && !c.retired && c.engine != nil {
		c.startMaintain()
	}
}

// Draining survives restarts. The last credentials are detached only once
// GitHub registration cleanup has completed, including expired leases.
func (h *repositoryHub) change(id, action string) error {
	if id == "" {
		return errChanged
	}
	h.edit.Lock()
	defer h.edit.Unlock()
	slot := h.snapshot().find(id)
	if slot == nil {
		return errChanged
	}
	c := slot.panel
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.retired {
		return errChanged
	}
	if action == "switch" {
		h.mu.Lock()
		defer h.mu.Unlock()
		next := h.copyLocked()
		next.Selected = slot.Slot
		return h.commitLocked(next)
	}
	if action == "finalize" && !c.draining {
		return nil
	}
	if c.draining && action != "finalize" && action != "disconnect" && action != "pause" {
		return errDraining
	}
	if c.setup != nil && c.setup.stage == "exchanging" {
		return errors.New("正在保存 GitHub App，请稍后重试")
	}
	remove, paused, draining := false, c.paused, c.draining
	switch action {
	case "pause":
		// Keeping a connection paused cancels a pending disconnect. This gives
		// admins a path to repair an expired credential needed for cleanup.
		paused, draining = true, false
	case "resume":
		paused = false
	case "disconnect", "finalize":
		paused = true
		draining = c.engine != nil && c.engine.HasReservation("", "", c.reg)
		remove = !draining
	default:
		return errors.New("无效的连接操作")
	}
	if !remove && c.paused == paused && c.draining == draining {
		return nil
	}
	if paused && c.engine != nil && c.settings.HostedFallback {
		defer c.restoreMonitorLocked()
		if err := c.resetBeforeDetachLocked(); err != nil {
			return err
		}
	}
	var blank repositorySlot
	if remove && len(h.snapshot().Repositories) == 1 {
		blank.PoolID = noDevices
		blank.Slot = store.Secret(18)
		var err error
		blank.panel, err = h.newPanel(blank.Slot)
		if err != nil {
			return err
		}
	}
	h.mu.Lock()
	next := h.copyLocked()
	for i, row := range next.Repositories {
		if row.panel != c {
			continue
		}
		if remove {
			next.Repositories = slices.Delete(next.Repositories, i, i+1)
			if len(next.Repositories) == 0 {
				next.Repositories = []repositorySlot{blank}
			}
			if next.Selected == slot.Slot {
				next.Selected = next.Repositories[0].Slot
			}
		} else {
			next.Repositories[i].Paused = paused
			next.Repositories[i].Draining = draining
		}
		break
	}
	err := h.commitLocked(next)
	h.mu.Unlock()
	if err != nil {
		if blank.panel != nil {
			blank.panel.cancel()
			_ = os.Remove(blank.panel.dir)
		}
		return err
	}
	c.paused, c.draining = paused, draining
	if remove {
		c.retired = true
		c.cancel()
		c.stopSetupLocked()
	}
	c.stopMaintain()
	if !remove && c.engine != nil {
		c.startMaintain()
	}
	return nil
}

func (h *repositoryHub) manage(ctx context.Context, action string, f map[string]string) (any, error) {
	switch action {
	case "github-inspect", "github-import", "github-replace-key", "github-secure-key":
		return h.manageKey(ctx, action, f)
	case "github-connect":
		link, err := h.startConnection(ctx, f)
		return map[string]string{"url": link}, err
	case "github-cancel":
		return nil, h.onboard.cancelSetup()
	case "github-connection":
		id := f["id"]
		switch f["action"] {
		case "verify":
			return nil, h.verifyAccount(ctx, id)
		case "reauthorize":
			a := h.snapshot().account(id)
			if a == nil || a.App == nil || a.Draining {
				return nil, errAppScope
			}
			return map[string]string{"url": githubapp.InstallURL(a.App.Slug)}, nil
		case "pause", "resume", "disconnect":
			return nil, h.changeAccount(id, f["action"])
		}
	case "pool-save", "pool-delete", "pool-assign":
		return nil, h.poolAction(action, f)
	}
	return nil, errChanged
}

func (h *repositoryHub) serveConnections(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path == "/github-setup-status" {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return true
		}
		v := h.githubSetupStatus()
		if w.Header().Get("Content-Language") == "en" {
			v.Error = localui.EnglishMessage(v.Error)
		}
		w.Header().Set("Cache-Control", "no-store")
		writeCLIJSON(w, http.StatusOK, v)
		return true
	}
	isCLI := strings.HasPrefix(r.URL.Path, "/cli/")
	path := strings.TrimPrefix(r.URL.Path, "/cli")
	switch path {
	case "/github-inspect", "/github-import", "/github-replace-key", "/github-secure-key",
		"/connection", "/connection-add", "/app-repositories", "/github-connect", "/github-cancel", "/github-connection", "/pool-save", "/pool-delete", "/pool-assign":
	default:
		return false
	}
	if r.Method != "POST" {
		w.Header().Set("Allow", "POST")
		writeCLIError(w, 405, errors.New("POST required"))
		return true
	}
	var err error
	fields := map[string]string{}
	if isCLI {
		var in struct {
			Identifier               string  `json:"identifier"`
			PEM                      string  `json:"pem"`
			InstallationID           string  `json:"installation_id"`
			ID                       string  `json:"id"`
			Action                   string  `json:"action"`
			Repository               string  `json:"repository"`
			AccountType              string  `json:"account_type"`
			Organization             string  `json:"organization"`
			Repositories             string  `json:"repositories"`
			AuthMode                 string  `json:"auth_mode"`
			Token                    string  `json:"token"`
			PoolID                   string  `json:"pool_id"`
			Name                     string  `json:"name"`
			Devices                  *string `json:"devices"`
			VariablesWrite           bool    `json:"variables_write"`
			SmartFallbackPermissions bool    `json:"smart_fallback_permissions"`
			WorkflowRead             bool    `json:"workflow_read"`
		}
		err = decodeCLIRequest(w, r, &in, path == "/github-cancel")
		fields = map[string]string{"id": in.ID, "action": in.Action, "repository": in.Repository, "repositories": in.Repositories, "auth_mode": in.AuthMode, "token": in.Token, "pool_id": in.PoolID, "name": in.Name}
		fields["identifier"], fields["pem"], fields["installation_id"] = in.Identifier, in.PEM, in.InstallationID
		fields["account_type"], fields["organization"] = in.AccountType, in.Organization
		if in.Devices != nil {
			fields["devices"] = *in.Devices
		}
		if in.SmartFallbackPermissions {
			fields["smart_fallback_permissions"] = "true"
		}
		if in.VariablesWrite {
			fields["variables_write"] = "true"
		}
		if in.WorkflowRead {
			fields["workflow_read"] = "true"
		}
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, cli.ManagementLimit(r.URL.Path))
		if r.URL.RawQuery != "" || r.ParseForm() != nil {
			err = errors.New("Invalid form")
		}
		for name, items := range r.PostForm {
			switch name {
			case "devices":
				fields[name] = strings.Join(items, ",")
			case "repositories":
				fields[name] = strings.Join(items, "\n")
			default:
				if len(items) != 1 {
					err = errors.New("Invalid form")
				} else {
					fields[name] = items[0]
				}
			}
		}
	}
	var result any
	if err == nil {
		result, err = h.DesktopAction(r.Context(), strings.TrimPrefix(path, "/"), fields, "en")
	}
	jsonReply := isCLI || path == "/app-repositories" || path == "/github-inspect"
	if err != nil {
		if jsonReply {
			if isCLI || w.Header().Get("Content-Language") == "en" {
				err = errors.New(localui.EnglishMessage(err.Error()))
			}
			writeCLIError(w, 400, err)
		} else {
			http.Error(w, err.Error(), 400)
		}
	} else if result != nil {
		if jsonReply {
			writeCLIJSON(w, 200, result)
		} else {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			link := result.(map[string]string)["url"]
			if strings.HasPrefix(link, "https://github.com/apps/") {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				fmt.Fprintf(w, `<a rel="noreferrer" href="%s">Continue to GitHub · 前往 GitHub</a>`, link)
			} else {
				http.Redirect(w, r, link, http.StatusSeeOther)
			}
		}
	} else if isCLI {
		h.current().cliStatus(w)
	} else {
		target := "/#connections"
		if strings.HasPrefix(path, "/github-") {
			target = "/#github-connections"
		}
		if path == "/pool-save" || path == "/pool-delete" {
			target = "/#runner-pools"
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
	}
	return true
}
