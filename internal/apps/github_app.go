package apps

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rx1223/sparemill/internal/appsecret"
	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/githubapp"
	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

const panelBase = "http://127.0.0.1:8786"

type pendingRegistration struct {
	Repository string
	// Repository-based setups predate account selection and still support
	// switching a specific repository away from a PAT. Owner is populated
	// only by GitHub's manifest conversion, never by the browser.
	AccountType  string `json:",omitempty"`
	Organization string `json:",omitempty"`
	Owner        string `json:",omitempty"`
	App          coordinator.AppInstallation
}

func (p pendingRegistration) validOwner() bool {
	if p.Repository != "" || !githubapp.ValidOwner(p.Owner) {
		return false
	}
	switch p.AccountType {
	case "personal":
		return p.Organization == ""
	case "organization":
		return strings.EqualFold(p.Organization, p.Owner)
	}
	return false
}

// Only metadata from a successful, one-time conversion survives a restart.
// A reboot or explicit settings edit always pauses an unfinished install.
type appSetup struct {
	pendingRegistration
	stage, start, state, endpoint, manifest string
	connectionID                            string
	until                                   time.Time
	cancel                                  context.CancelFunc
}

type appStatus struct {
	Stage        string `json:"stage"`
	Repository   string `json:"repository"`
	AccountType  string `json:"account_type,omitempty"`
	Organization string `json:"organization,omitempty"`
	Owner        string `json:"owner,omitempty"`
	ConnectionID string `json:"connection_id,omitempty"`
	Error        string `json:"error"`
}

func (c *control) setupStatusLocked() appStatus {
	v := appStatus{Error: c.setupErr}
	if s := c.setup; s != nil {
		v.Stage, v.Repository = s.stage, s.Repository
		v.AccountType, v.Organization, v.Owner = s.AccountType, s.Organization, s.Owner
		v.ConnectionID = s.connectionID
		if s.stage == "connected" && time.Now().After(s.until) {
			return appStatus{}
		}
		if s.stage == "creating" && time.Now().After(s.until) {
			v.Stage = ""
			v.Error = "创建链接已过期，请重新连接"
		}
	}
	return v
}

func (c *control) pendingPath() string { return filepath.Join(c.dir, "github-app-pending.json") }
func (c *control) restoreSetup() {
	var pending pendingRegistration
	if store.Load(c.pendingPath(), &pending) != nil || pending.App.AppID < 1 || githubapp.InstallURL(pending.App.Slug) == "" ||
		pending.App.KeyRef == "" || c.settings.Repository != "" && !strings.EqualFold(c.settings.Repository, pending.Repository) ||
		c.settings.GitHubApp != nil && c.settings.GitHubApp.KeyRef == pending.App.KeyRef {
		return
	}
	if pending.AccountType != "" {
		if !c.standalone || !pending.validOwner() {
			return
		}
	} else if repositorySlug(pending.Repository) == "" || pending.Owner != "" || pending.Organization != "" {
		return
	}
	if c.standalone {
		// A crash after committing the connection can leave a stale pending file.
		for _, a := range c.hub.snapshot().Accounts {
			if a.App != nil && a.App.KeyRef == pending.App.KeyRef {
				return
			}
		}
	}
	c.setup = &appSetup{pendingRegistration: pending, stage: "paused"}
}

func (c *control) stopSetupLocked() {
	c.setupErr = ""
	if s := c.setup; s != nil {
		if s.cancel != nil {
			s.cancel()
		}
		c.setup = nil
		if s.App.AppID > 0 {
			if c.settings.GitHubApp != nil && c.settings.GitHubApp.KeyRef == s.App.KeyRef {
				_ = os.Remove(c.pendingPath())
			} else {
				c.setup = &appSetup{pendingRegistration: s.pendingRegistration, stage: "paused"}
			}
		}
	}
}

func (c *control) cancelSetup() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s := c.setup; s != nil && s.stage == "exchanging" {
		return errors.New("正在保存 GitHub App，请稍后重试")
	}
	c.stopSetupLocked()
	if c.standalone && c.setup != nil {
		if err := os.Remove(c.pendingPath()); err != nil && !os.IsNotExist(err) {
			return err
		}
		ref := c.setup.App.KeyRef
		c.setup = nil
		return c.hub.deleteUnusedKey(ref)
	}
	return nil
}

func (c *control) startAppSetup(ctx context.Context, input string, preview bool) (string, error) {
	repo := repositorySlug(input)
	if repo == "" {
		return "", errors.New("请填写 github.com 私有仓库的首页、克隆地址或 owner/repo")
	}
	return c.startRegistration(ctx, pendingRegistration{Repository: repo}, githubapp.RegistrationOptions{WorkflowRead: preview})
}

func (c *control) startRegistration(ctx context.Context, target pendingRegistration, options githubapp.RegistrationOptions) (string, error) {
	repo := target.Repository
	c.mu.Lock()
	if c.retired || c.draining {
		c.mu.Unlock()
		return "", errChanged
	}
	if c.settings.Repository != "" && !strings.EqualFold(repo, c.settings.Repository) {
		c.mu.Unlock()
		return "", errors.New("本控制器已绑定仓库，请使用同一仓库名称")
	}
	if c.engine != nil && c.engine.Active() != 0 {
		c.mu.Unlock()
		return "", errors.New("有运行中的租约，请在所有任务结束后修改配置")
	}
	if s := c.setup; s != nil {
		if s.stage == "exchanging" {
			c.mu.Unlock()
			return "", errors.New("正在保存 GitHub App，请稍后重试")
		}
		if s.App.AppID > 0 {
			if target.AccountType != s.AccountType || !strings.EqualFold(target.Organization, s.Organization) || !strings.EqualFold(repo, s.Repository) {
				c.mu.Unlock()
				return "", errors.New("请先完成或取消当前 GitHub App 安装")
			}
			c.stopSetupLocked()
			again := c.setup
			c.watchInstallationLocked(again)
			c.mu.Unlock()
			return githubapp.InstallURL(again.App.Slug), nil
		}
	}
	if a := c.settings.GitHubApp; a != nil && c.settings.AuthMode == "app" {
		c.mu.Unlock()
		return "", errors.New("当前仓库已连接 GitHub App")
	}
	if c.hub != nil && c.hub.updatePending() {
		c.mu.Unlock()
		return "", errUpdatePending
	}
	// Only a new App for this already-bound PAT repository inherits its
	// saved fallback policy. A resumed installation keeps its original grants.
	if target.AccountType == "" {
		switching := !c.standalone && c.settings.Repository != "" && c.settings.AuthMode == "pat"
		options.SmartFallback = switching && c.settings.SmartFallback
		options.VariablesWrite = switching && c.settings.HostedFallback
	}
	s := &appSetup{pendingRegistration: target, stage: "creating", start: store.Secret(32), state: store.Secret(32), until: time.Now().Add(30 * time.Minute)}
	c.setup, c.setupErr = s, ""
	c.mu.Unlock()

	var suffix [3]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", err
	}
	var endpoint, manifest string
	var err error
	if target.AccountType != "" {
		endpoint, manifest, err = githubapp.RegistrationForOwner(ctx, target.Organization, s.state, panelBase+"/github-app/return", hex.EncodeToString(suffix[:]), options)
	} else {
		endpoint, manifest, err = githubapp.Registration(ctx, repo, s.state, panelBase+"/github-app/return", hex.EncodeToString(suffix[:]), options)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.setup != s {
		return "", errors.New("GitHub App 连接已取消")
	}
	if err != nil {
		c.setup = nil
		return "", err
	}
	s.endpoint, s.manifest = endpoint, manifest
	return panelBase + "/github-app/start?ticket=" + url.QueryEscape(s.start), nil
}

// Discover the actual installation with an App-signed request.
// Neither a setup URL nor a browser-provided installation ID is trusted.
func (c *control) watchInstallationLocked(s *appSetup) {
	ctx, cancel := context.WithTimeout(c.ctx, 15*time.Minute)
	s.cancel, s.stage, c.setupErr = cancel, "installing", ""
	go func() {
		defer cancel()
		key, err := appsecret.Load(c.keyDir(), s.App.KeyRef)
		var found githubapp.Credentials
		anchor := s.Repository
		if err == nil {
			creds := githubapp.Credentials{AppID: s.App.AppID, Slug: s.App.Slug, PrivateKey: key}
			for {
				if s.AccountType != "" {
					var names []string
					found, names, err = githubapp.DiscoverForOwner(ctx, creds, s.Owner)
					if err == nil {
						anchor, err = installationAnchor(names)
					}
				} else {
					found, err = githubapp.Discover(ctx, creds, s.Repository)
				}
				if !errors.Is(err, githubapp.ErrNotInstalled) {
					break
				}
				select {
				case <-ctx.Done():
				case <-time.After(5 * time.Second):
					continue
				}
				break
			}
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.setup != s || c.ctx.Err() != nil {
			return
		}
		s.stage = "paused"
		if ctx.Err() != nil {
			c.setupErr = "等待授权超时，安装后请继续"
			return
		}
		if err != nil {
			c.setupErr = err.Error()
			return
		}
		if !strings.EqualFold(found.Slug, s.App.Slug) {
			c.setupErr = "GitHub App 身份不匹配"
			return
		}
		installation := s.App
		installation.InstallationID = found.InstallationID
		installation.TokenPolicy = found.TokenPolicy
		if c.standalone {
			if err := c.hub.installConnection(anchor, installation); err != nil {
				c.setupErr = err.Error()
				return
			}
			c.setup = nil
			_ = os.Remove(c.pendingPath())
			if s.AccountType != "" {
				// A short-lived, non-secret hint lets the UI show the correct
				// repository picker even when other installations already exist.
				c.setup = &appSetup{stage: "connected", until: time.Now().Add(15 * time.Minute), connectionID: appID(&installation),
					pendingRegistration: pendingRegistration{AccountType: s.AccountType, Organization: s.Organization, Owner: s.Owner}}
			}
			return
		}
		// Keep the current PAT, resources, retry policy and device identities.
		next := c.settings
		if next.Repository == "" {
			next.Repository = s.Repository
			next.CPUs = protocol.DefaultCPUs
			next.MemoryMiB = protocol.DefaultMemoryMiB
		}
		next.GitHubApp = &installation
		next.AuthMode = "app"
		if err = c.applyLocked(next, true, nil); err != nil {
			c.setupErr = err.Error()
		}
	}()
}

var manifestForm = template.Must(template.New("github").Parse(`<!doctype html><html><head><meta charset="utf-8"><title>SpareMill · GitHub</title></head>
<body><form method="post" action="{{.Endpoint}}"><input type="hidden" name="manifest" value="{{.Manifest}}"><button>Continue to GitHub · 前往 GitHub</button></form>
<script nonce="{{.Nonce}}">document.forms[0].submit()</script></body></html>`))

func (c *control) serveAppSetup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	switch {
	case r.Method == "POST" && r.URL.Path == "/github-app/new" && r.URL.RawQuery == "" && r.ParseForm() == nil:
		next, err := c.startAppSetup(r.Context(), r.PostForm.Get("repository"), r.PostForm.Get("preview") == "on")
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		http.Redirect(w, r, next, http.StatusSeeOther)
	case r.Method == "POST" && r.URL.Path == "/github-app/cancel":
		if err := c.cancelSetup(); err != nil {
			http.Error(w, err.Error(), 409)
			return
		}
		http.Redirect(w, r, "/#repo-setup", http.StatusSeeOther)
	case r.Method == "GET" && r.URL.Path == "/github-app/start":
		c.mu.Lock()
		s := c.setup
		if s == nil || s.stage != "creating" || s.start == "" || s.endpoint == "" || time.Now().After(s.until) || !hmac.Equal([]byte(r.URL.Query().Get("ticket")), []byte(s.start)) {
			c.mu.Unlock()
			http.Error(w, "Reopen GitHub setup in SpareMill. 请在余力中重新连接。", 403)
			return
		}
		nonce := store.Secret(20)
		data := struct{ Endpoint, Manifest, Nonce string }{s.endpoint, s.manifest, nonce}
		s.start, s.endpoint, s.manifest = "", "", ""
		c.mu.Unlock()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'nonce-"+nonce+"'; frame-ancestors 'none'; base-uri 'none'; form-action https://github.com 'self'")
		_ = manifestForm.Execute(w, data)
	case r.Method == "GET" && r.URL.Path == "/github-app/return":
		c.completeManifest(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (c *control) completeManifest(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	c.mu.Lock()
	s := c.setup
	if s == nil || s.stage != "creating" || s.start != "" || s.state == "" || time.Now().After(s.until) || len(q["state"]) != 1 || len(q["code"]) != 1 || !hmac.Equal([]byte(q.Get("state")), []byte(s.state)) {
		c.mu.Unlock()
		http.Error(w, "Invalid or expired GitHub request. 请从余力重新连接。", 403)
		return
	}
	s.state, s.stage = "", "exchanging"
	c.mu.Unlock()
	// A browser closing the tab must not lose the one-use key after conversion.
	var creds githubapp.Credentials
	var owner string
	var err error
	if s.AccountType != "" {
		creds, owner, err = githubapp.ConvertForOwner(c.ctx, s.Organization, q.Get("code"))
	} else {
		creds, err = githubapp.Convert(c.ctx, s.Repository, q.Get("code"))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.setup != s {
		http.Error(w, "Setup cancelled", 409)
		return
	}
	if err == nil {
		var id string
		if id, err = appsecret.Store(c.keyDir(), creds.PrivateKey); err == nil {
			s.Owner = owner
			s.App = coordinator.AppInstallation{AppID: creds.AppID, Slug: creds.Slug, KeyRef: id}
			// Keep the in-memory, resumable setup if writing the pending
			// metadata fails. The manifest code cannot be redeemed twice.
			err = store.Save(c.pendingPath(), s.pendingRegistration)
		}
	}
	if err != nil {
		c.setupErr = err.Error()
		if s.App.AppID == 0 {
			c.setup = nil
		} else {
			s.stage = "paused"
		}
		http.Error(w, "SpareMill could not complete setup. Return to Coordinator. 请返回余力管理端查看连接状态。", 502)
		return
	}
	c.watchInstallationLocked(s)
	http.Redirect(w, r, githubapp.InstallURL(s.App.Slug), http.StatusSeeOther)
}
