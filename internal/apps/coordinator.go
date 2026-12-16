package apps

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rx1223/sparemill/internal/appsecret"
	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/localui"
	"github.com/rx1223/sparemill/internal/protocol"
)

const deviceAddr = "127.0.0.1:8787"

//go:embed coordinator.html
var coordinatorBody string

//go:embed activity.html
var activityBody string

//go:embed monitor.js
var monitorJS string

//go:embed coordinator-invite.js
var inviteJS string

var monitorPage = localui.NewPage("运行状态", activityBody)
var coordinatorPage = localui.NewPage("Coordinator · 管理端", coordinatorBody)

type savedConfiguration struct {
	coordinator.Settings
	SchemaVersion int `json:"schema_version"`
}

type control struct {
	// Route by durable reservations without taking the UI lock of any other
	// repository. Configuration cannot replace an engine with active work.
	routing                   atomic.Pointer[coordinator.Coordinator]
	hub                       *repositoryHub
	cancel                    context.CancelFunc
	paused, draining, retired bool
	githubPaused, standalone  bool
	native                    nativeObservation
	setup                     *appSetup // protected by mu
	setupErr                  string
	smokeAction               sync.Mutex
	ctx                       context.Context
	dir                       string
	reg                       *deviceapi.Registry
	smoke                     *coordinator.SmokeTracker
	mu                        sync.RWMutex
	settings                  coordinator.Settings
	inviteTransport           http.RoundTripper // nil uses the same transport as a Runner.
	inviteAddress             string            // Last valid device address entered in this panel.
	engine                    *coordinator.Coordinator
	stop                      context.CancelFunc
	done                      chan struct{}
	statusMu                  sync.Mutex
	recentError               string
}

func (c *control) record(err error) {
	c.statusMu.Lock()
	defer c.statusMu.Unlock()
	if err == nil {
		c.recentError = ""
	} else {
		c.recentError = err.Error()
	}
}

// Caller holds c.mu. Pausing either scope blocks new work, but existing
// reservations keep their renew, finish and cleanup paths.
func (c *control) suspended() bool {
	return c.paused || c.githubPaused || c.retired
}

func (c *control) Claim(ctx context.Context, device string, cpus, mem int, arch string) (*protocol.Lease, error) {
	return c.ClaimOffer(ctx, device, protocol.Offer{CPUs: cpus, MemoryMiB: mem, Arch: arch})
}
func (c *control) ClaimOffer(ctx context.Context, device string, offer protocol.Offer) (*protocol.Lease, error) {
	if !c.mu.TryRLock() {
		return nil, nil
	}
	defer c.mu.RUnlock()
	if c.suspended() {
		return nil, nil
	}
	if c.hub != nil {
		if !c.hub.poolGate.TryRLock() {
			return nil, nil
		}
		defer c.hub.poolGate.RUnlock()
		if !c.assignedPool().Contains(device) || !c.reg.HasDevice(device) {
			return nil, nil
		}
	}
	if c.engine == nil {
		return nil, errors.New("尚未配置 GitHub")
	}
	var observe func() coordinator.Fleet
	if c.settings.SmartScheduling && c.reg != nil {
		observe = func() coordinator.Fleet { return c.schedulingFleet(device, offer) }
	}
	lease, err := c.engine.ClaimWithFleet(ctx, device, offer, observe)
	c.record(err)
	return lease, err
}
func (c *control) Renew(ctx context.Context, device, id string) error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.engine == nil {
		return coordinator.ErrLeaseInvalid
	}
	return c.engine.Renew(ctx, device, id)
}
func (c *control) Finish(ctx context.Context, device, id string) error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.engine == nil {
		return coordinator.ErrLeaseInvalid
	}
	return c.engine.Finish(ctx, device, id)
}
func (c *control) stopMaintain() {
	if c.stop != nil {
		c.stop()
		<-c.done
		c.stop = nil
	}
}
func (c *control) startMaintain() {
	ctx, stop := context.WithCancel(c.ctx)
	c.stop = stop
	c.done = make(chan struct{})
	runJobs := !c.suspended()
	go func(e *coordinator.Coordinator, done chan struct{}) {
		defer close(done)
		var group sync.WaitGroup
		if runJobs {
			group.Add(1)
			go func() { defer group.Done(); e.MaintainJobs(ctx, c.reg, c.eligibleDevices) }()
		}
		if runJobs && e.HostedStatus().Enabled {
			group.Add(1)
			go func() { defer group.Done(); e.MaintainHosted(ctx, c.eligibleDevices) }()
		}
		e.Maintain(ctx, c.reg)
		group.Wait()
	}(c.engine, c.done)
}

// Omitted options preserve this repository's policy when an older client
// saves other settings. New repositories use the zero-value defaults.
type repositoryOptions struct {
	Docker              *bool `json:"docker"`
	HostedFallback      *bool `json:"hosted_fallback"`
	SmartFallback       *bool `json:"smart_fallback"`
	SmartScheduling     *bool `json:"smart_scheduling"`
	SchedulingMinCPUs   *int  `json:"scheduling_min_cpus"`
	AutoRetryRunnerLoss *bool `json:"auto_retry_runner_loss"`
	TrustedBranches     *bool `json:"trusted_branches"`
}

func (options *repositoryOptions) update(s *coordinator.Settings) {
	if options == nil {
		return
	}
	if options.Docker != nil {
		s.Docker = *options.Docker
	}
	if options.SmartFallback != nil {
		s.SmartFallback = *options.SmartFallback
	}
	if options.SmartScheduling != nil {
		s.SmartScheduling = *options.SmartScheduling
	}
	if options.SchedulingMinCPUs != nil {
		s.SchedulingMinCPUs = *options.SchedulingMinCPUs
	}
	if options.HostedFallback != nil {
		s.HostedFallback = *options.HostedFallback
	}
	if options.AutoRetryRunnerLoss != nil {
		s.AutoRetryRunnerLoss = *options.AutoRetryRunnerLoss
	}
	if options.TrustedBranches != nil {
		s.TrustedBranches = *options.TrustedBranches
	}
}

func parseSchedulingMinimum(raw string) (*int, error) {
	minimum, err := strconv.Atoi(raw)
	if err != nil {
		return nil, errors.New("智能调度的最低 vCPU 必须介于 0 和仓库默认 vCPU 之间")
	}
	return &minimum, nil
}

func (c *control) apply(s coordinator.Settings, persist bool, options *repositoryOptions) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.applyLocked(s, persist, options)
}
func (c *control) applyLocked(s coordinator.Settings, persist bool, options *repositoryOptions) error {
	if c.retired || persist && c.draining {
		return errChanged
	}
	if persist && c.setup != nil && c.setup.stage == "exchanging" {
		return errors.New("正在保存 GitHub App，请稍后重试")
	}
	if persist {
		s.AutoRetryRunnerLoss = c.settings.AutoRetryRunnerLoss
		s.TrustedBranches = c.settings.TrustedBranches
		s.SmartFallback = c.settings.SmartFallback
		s.SmartScheduling, s.SchedulingMinCPUs = c.settings.SmartScheduling, c.settings.SchedulingMinCPUs
		s.Docker, s.HostedFallback = c.settings.Docker, c.settings.HostedFallback
		options.update(&s)
	}
	if s.AuthMode == "" {
		if s.GitHubToken != "" {
			s.AuthMode = "pat"
		} else {
			s.AuthMode = c.settings.AuthMode
		}
	}
	if s.AuthMode == "" {
		s.AuthMode = "pat"
	}
	if s.AuthMode != "app" && s.AuthMode != "pat" {
		return errors.New("Invalid GitHub authentication mode")
	}
	// A browser may autofill the PAT field even in the collapsed section.
	// Only an explicitly selected PAT can be validated and replaced.
	if s.GitHubToken == "" || (persist && s.AuthMode == "app") {
		s.GitHubToken = c.settings.GitHubToken
	}
	if s.GitHubApp == nil {
		s.GitHubApp = c.settings.GitHubApp
	}
	if s.AuthMode == "app" && s.GitHubApp == nil {
		return errors.New("请先连接 GitHub App")
	}

	if s.DefaultArch == "" {
		s.DefaultArch = c.settings.DefaultArch
	}
	if s.DefaultArch != "" && !coordinator.ValidArchPolicy(s.DefaultArch) {
		return errors.New("请选择 auto、arm64 或 x64 作为仓库默认架构")
	}
	s.Repository = repositorySlug(s.Repository)
	if s.Repository == "" {
		return errors.New("请填写 github.com 私有仓库的首页、克隆地址或 owner/repo")
	}
	if s.AuthMode == "pat" && s.GitHubToken == "" {
		return errors.New("请粘贴在 GitHub 生成的 Fine-grained personal access token")
	}
	if s.CPUs < 1 || s.CPUs > 256 || s.MemoryMiB < 1024 || s.MemoryMiB > 1048576 {
		return errors.New("请为每台 VM 设置 1–256 个 vCPU 和 1024–1048576 MiB 内存")
	}
	if c.engine != nil {
		if !strings.EqualFold(c.settings.Repository, s.Repository) {
			return errors.New("本控制器已绑定仓库，请使用同一仓库名称")
		}
		if c.engine.Active() != 0 {
			return errors.New("有运行中的租约，请在所有任务结束后修改配置")
		}
		c.stopMaintain()
	}
	learnedArch := false
	if s.DefaultArch == "" {
		s.DefaultArch = preferredArch(c.eligibleDevices(time.Now()), s.MinimumCPUs(), s.MemoryMiB, s.Docker)
		learnedArch = s.DefaultArch != ""
	}
	next, err := coordinator.NewWithKeyDir(s, c.dir, c.keyDir())
	if err == nil && persist && s.HostedFallback && (s.DefaultArch == "" || s.CPUs > 2 || s.MemoryMiB > 8192) {
		err = errors.New("GitHub 托管兜底需要确定默认架构，且默认规格不超过 2 vCPU 和 8192 MiB")
	}
	if err == nil && persist {
		checkCtx, cancel := context.WithTimeout(c.ctx, 25*time.Second)
		err = next.Check(checkCtx)
		if err == nil && s.SmartFallback {
			err = next.CheckSmartFallback(checkCtx)
		}
		if err == nil && s.HostedFallback {
			err = next.ResetHosted(checkCtx)
		} else if err == nil && c.settings.HostedFallback && c.engine != nil {
			// A replacement credential may no longer have Variables write.
			err = c.engine.ResetHosted(checkCtx)
		}
		cancel()
	}
	if err == nil && (persist || learnedArch) {
		err = c.saveSettings(s)
	}
	if err != nil {
		if c.engine != nil {
			c.startMaintain()
		}
		return err
	}
	c.engine = next
	c.routing.Store(next)
	c.settings = s
	if persist && c.setup != nil {
		c.stopSetupLocked()
	}
	c.record(nil)
	c.startMaintain()
	return nil
}

func (c *control) deviceHandler() http.Handler {
	var scheduler deviceapi.Scheduler = c
	if c.hub != nil {
		scheduler = c.hub
	}
	return deviceapi.Handler(c.reg, scheduler, coordinator.ErrLeaseInvalid)
}

func Coordinator(ctx context.Context, dir string) (http.Handler, func(), error) {
	peer, err := net.Listen("tcp4", deviceAddr)
	if err != nil {
		return nil, nil, fmt.Errorf("设备 API 端口 %s 无法使用: %w", deviceAddr, err)
	}
	ctx, cancel := context.WithCancel(ctx)
	h, err := loadRepositories(ctx, dir)
	if err != nil {
		cancel()
		peer.Close()
		return nil, nil, err
	}
	srv := &http.Server{Handler: h.current().deviceHandler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 90 * time.Second, IdleTimeout: 60 * time.Second, BaseContext: func(net.Listener) context.Context { return ctx }}
	go func() { _ = srv.Serve(peer) }()
	done := make(chan struct{})
	go func() { defer close(done); h.watchDrains(ctx) }()
	cleanup := func() { cancel(); _ = srv.Close(); <-done; h.close() }
	return h, cleanup, nil
}
func (c *control) ServeHTTP(w http.ResponseWriter, r *http.Request) { c.panel(w, r) }
func (c *control) panel(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/github-app/") {
		c.serveAppSetup(w, r)
		return
	}
	if c.cli(w, r) {
		return
	}
	var invite, invitation, msg string
	var issued []deviceapi.IssuedInvite
	archHint := r.URL.Query().Get("invite_arch")
	if archHint != "x64" && archHint != "arm64" {
		archHint = ""
	}
	var draftRepo, draftArch string
	var draftCPU, draftMemory int
	var draftOptions repositoryOptions
	var settingsError bool
	var err error
	switch {
	case r.URL.Path == "/workflows/connect" && (r.Method == "GET" || r.Method == "POST"):
		c.serveWorkflowConnect(w, r)
		return
	case r.URL.Path == "/workflow-connect.js" && r.Method == "GET":
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		localui.Script(w, workflowConnectJS)
		return
	case r.Method == "GET" && (r.URL.Path == "/activity" || r.URL.Path == "/monitor"):
		c.serveActivity(w, r)
		return
	case r.Method == "GET" && (r.URL.Path == "/jobs" || r.URL.Path == "/jobs.csv"):
		c.serveJobs(w, r)
		return
	case r.Method == "GET" && r.URL.Path == "/monitor.js":
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		localui.Script(w, monitorJS)
		return
	case r.Method == "GET" && r.URL.Path == "/coordinator-repository.js":
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		localui.Script(w, repositorySetupJS)
		return
	case r.Method == "GET" && r.URL.Path == "/coordinator-invite.js":
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		localui.Script(w, inviteJS)
		return
	case r.Method == "GET" && r.URL.Path == "/invite/status":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = coordinatorPage.ExecuteTemplate(w, "invite-rows", c.reg.Invitations())
		return
	case r.Method == "POST" && (r.URL.Path == "/invite/check" || r.URL.Path == "/invite/setup"):
		c.serveNetworkAction(w, r)
		return
	case r.Method == "GET" && r.URL.Path == "/invite/address":
		c.serveSuggestedAddress(w, r)
		return
	case r.Method == "GET" && r.URL.Path == "/smoke/setup":
		c.serveWorkflowSetup(w, r)
		return
	case r.Method == "GET" && r.URL.Path == "/smoke/workflow.yml":
		w.Header().Set("Content-Type", "application/yaml")
		w.Header().Set("Content-Disposition", `attachment; filename="smoke.yml"`)
		w.Write(coordinator.SmokeWorkflowYAML())
		return
	case r.Method == "POST" && r.URL.Path == "/smoke":
		ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
		err = c.startSmoke(ctx, r.FormValue("arch"))
		cancel()
		if err == nil {
			http.Redirect(w, r, "/#activity", http.StatusSeeOther)
			return
		}
	case r.Method == "GET" && r.URL.Path == "/":
		if r.URL.Query().Get("notice") == "revoked" {
			msg = "设备授权已撤销。重新加入需要新邀请。"
		}
	case r.Method == "POST" && r.URL.Path == "/settings":
		c.mu.RLock()
		firstSave := c.engine == nil
		c.mu.RUnlock()
		if r.URL.RawQuery != "" || r.ParseForm() != nil {
			err = errors.New("请在本机配置表单中填写仓库和令牌")
		} else {
			draftRepo = repositorySlug(r.PostForm.Get("repository"))
			draftArch = r.PostForm.Get("defaultArch")
			draftCPU, _ = strconv.Atoi(r.PostForm.Get("cpus"))
			draftMemory, _ = strconv.Atoi(r.PostForm.Get("memory"))
			checkbox := func(key string) *bool {
				if !r.PostForm.Has(key) {
					return nil
				}
				enabled := r.PostForm.Get(key) == "on"
				return &enabled
			}
			draftOptions.AutoRetryRunnerLoss = checkbox("autoRetryRunnerLoss")
			draftOptions.TrustedBranches = checkbox("trustedBranches")
			draftOptions.Docker = checkbox("docker")
			draftOptions.HostedFallback = checkbox("hostedFallback")
			draftOptions.SmartFallback = checkbox("smartFallback")
			draftOptions.SmartScheduling = checkbox("smartScheduling")
			if r.PostForm.Has("schedulingMinCPUs") {
				draftOptions.SchedulingMinCPUs, err = parseSchedulingMinimum(r.PostForm.Get("schedulingMinCPUs"))
			}
			if err == nil {
				err = c.apply(coordinator.Settings{Repository: draftRepo, AuthMode: r.PostForm.Get("auth_mode"), GitHubToken: strings.TrimSpace(r.PostForm.Get("token")), CPUs: draftCPU, MemoryMiB: draftMemory, DefaultArch: draftArch}, true, &draftOptions)
			}
		}
		settingsError = err != nil
		if !settingsError {
			next := "/?notice=configured"
			if firstSave {
				next += "#invite-devices"
			}
			http.Redirect(w, r, next, http.StatusSeeOther)
			return
		}
	case r.Method == "GET" && r.URL.Path == "/invite/current":
		issued = c.reg.PanelBatch(r.URL.Query().Get("batch"))
		if len(issued) == 0 {
			msg = "当前页没有可复制的邀请。请查看下方邀请记录；若待加入的码已找不到，可单独补发。"
		}
	case r.Method == "POST" && (r.URL.Path == "/invite" || r.URL.Path == "/invite/reissue" || r.URL.Path == "/invite/revoke"):
		if r.URL.RawQuery != "" || r.ParseForm() != nil {
			err = errors.New("请在本机表单中管理邀请")
			break
		}
		var batch string
		switch r.URL.Path {
		case "/invite/revoke":
			err = c.reg.RevokeInvite(r.PostForm.Get("id"))
			if err == nil {
				http.Redirect(w, r, "/#invite-devices", http.StatusSeeOther)
				return
			}
		case "/invite/reissue":
			var replacement deviceapi.IssuedInvite
			batch, replacement, err = c.reissueChecked(r.Context(), r.PostForm.Get("id"), true)
			if err == nil {
				issued = []deviceapi.IssuedInvite{replacement}
			}
		default:
			archHint = r.PostForm.Get("invite_arch")
			var names []string
			for _, line := range strings.Split(r.PostForm.Get("recipients"), "\n") {
				if name := strings.TrimSpace(line); name != "" {
					names = append(names, name)
				}
			}
			var count *int
			if raw := strings.TrimSpace(r.PostForm.Get("count")); raw != "" {
				n, parseErr := strconv.Atoi(raw)
				if parseErr != nil {
					err = errors.New("请填写 1–50 之间的邀请份数")
					break
				}
				count = &n
			}
			if names, err = inviteRecipients(count, names); err == nil {
				batch, issued, err = c.makePanelInvites(r.Context(), r.PostForm.Get("mode"), r.PostForm.Get("address"), archHint, names)
			}
		}
		if err == nil && (r.PostForm.Get("view") == "current" || r.URL.Path == "/invite/reissue") {
			http.Redirect(w, r, "/invite/current?batch="+batch+"#invite-devices", http.StatusSeeOther)
			return
		}
	case r.Method == "POST" && r.URL.Path == "/revoke":
		var revoked bool
		revoked, err = c.reg.Revoke(r.FormValue("id"))
		if err == nil {
			if revoked {
				http.Redirect(w, r, "/?notice=revoked#activity", http.StatusSeeOther)
				return
			}
			msg = "这台设备已不在配对列表中。"
		}
	default:
		http.NotFound(w, r)
		return
	}
	if len(issued) > 0 {
		archHint = issued[0].Arch
	}
	if len(issued) == 1 {
		invite = issued[0].Code
		if issued[0].Address != "" {
			invitation = issued[0].Text()
		}
	}
	c.mu.RLock()
	s := c.settings
	address := c.inviteAddress
	setupView := c.setupStatusLocked()
	hosted := coordinator.HostedStatus{RunsOn: coordinator.HostedRunsOn}
	if c.engine != nil {
		hosted = c.engine.HostedStatus()
	}
	if c.engine == nil {
		s.CPUs = protocol.DefaultCPUs
		s.MemoryMiB = protocol.DefaultMemoryMiB
	}
	c.mu.RUnlock()
	formRepo := s.Repository
	if formRepo == "" {
		formRepo = setupView.Repository
	}
	if r.Method == "GET" && r.URL.Path == "/" && r.URL.Query().Get("notice") == "configured" && s.Repository != "" {
		msg = "已连接 " + s.Repository + " 并保存配置。已验证任务列表和 Runner 列表的读取权限。"
	}
	if settingsError {
		if coordinator.ValidArchPolicy(draftArch) {
			s.DefaultArch = draftArch
		}
		draftOptions.update(&s)
		if formRepo == "" {
			formRepo = draftRepo
		}
		if draftCPU >= 1 && draftCPU <= 256 {
			s.CPUs = draftCPU
		}
		if draftMemory >= 1024 && draftMemory <= 1048576 {
			s.MemoryMiB = draftMemory
		}
	}
	c.statusMu.Lock()
	last := c.recentError
	c.statusMu.Unlock()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err != nil {
		w.WriteHeader(400)
	}
	connections, _ := c.connections()
	accounts, pools, githubSetup := c.managementViews()
	_ = coordinatorPage.ExecuteTemplate(w, "page", struct {
		Connections                           []repositoryView
		GitHubConnections                     []githubConnectionView
		KeychainAvailable                     bool
		Pools                                 []runnerPool
		GitHubSetup                           appStatus
		Repo, Message, Invite, Recent         string
		FormRepo, RepositoryPattern           string
		SettingsError                         bool
		App                                   appStatus
		AuthMode                              string
		HasPAT, HasApp                        bool
		AutoRetryRunnerLoss                   bool
		TrustedBranches                       bool
		Docker, HostedFallback, SmartFallback bool
		SmartScheduling                       bool
		SchedulingMinCPUs                     int
		SmartExample, SmartMatrix             string
		Hosted                                coordinator.HostedStatus
		CacheRecipes                          []coordinator.CacheRecipe
		DefaultArch, RecommendedArch          string
		Address, Invitation, InviteArch       string
		Issued                                []deviceapi.IssuedInvite
		Invitations                           []deviceapi.Invitation
		LocalInvitation                       bool
		Err                                   error
		CPUs, Memory                          int
		Devices                               []deviceapi.Device
	}{
		KeychainAvailable: appsecret.KeychainAvailable(),
		GitHubConnections: accounts, Pools: pools, GitHubSetup: githubSetup, Connections: connections, App: setupView, AuthMode: s.AuthMode, HasPAT: s.GitHubToken != "", HasApp: s.GitHubApp != nil, Repo: s.Repository, Message: msg, Invite: invite, InviteArch: archHint, Issued: issued, Invitations: c.reg.Invitations(), Recent: last, Address: address, Invitation: invitation, LocalInvitation: isLocalInviteAddress(strings.SplitN(invitation, " ", 2)[0]),
		FormRepo: formRepo, RepositoryPattern: repositoryInputPattern, SettingsError: settingsError,
		AutoRetryRunnerLoss: s.AutoRetryRunnerLoss, TrustedBranches: s.TrustedBranches, Docker: s.Docker, HostedFallback: s.HostedFallback, Hosted: hosted,
		SmartScheduling: s.SmartScheduling, SchedulingMinCPUs: s.SchedulingMinCPUs,
		SmartFallback: s.SmartFallback, SmartExample: smartWorkflow(s.TrustedBranches, false), SmartMatrix: smartWorkflow(s.TrustedBranches, true), CacheRecipes: coordinator.CacheRecipes(),
		DefaultArch: s.DefaultArch, RecommendedArch: preferredArch(c.eligibleDevices(time.Now()), s.MinimumCPUs(), s.MemoryMiB, s.Docker),
		Err: err, CPUs: s.CPUs, Memory: s.MemoryMiB, Devices: c.reg.List(),
	})
}

// A single unlabelled invitation is the default for older clients.
func inviteRecipients(count *int, names []string) ([]string, error) {
	if count == nil && len(names) == 0 {
		return []string{""}, nil
	}
	if count == nil {
		return names, nil
	}
	if *count < 1 || *count > deviceapi.MaxInviteBatch || len(names) > 0 && len(names) != *count {
		return nil, errors.New("邀请份数须在 1–50 之间，且与填写的备注数量一致")
	}
	if len(names) == 0 {
		return make([]string, *count), nil
	}
	return names, nil
}

func (c *control) makePanelInvites(ctx context.Context, mode, address, arch string, names []string) (string, []deviceapi.IssuedInvite, error) {
	address = strings.TrimSpace(address)
	switch mode {
	case "local":
		address = "http://" + deviceAddr
	case "code":
		address = ""
	case "team":
		if address == "" {
			return "", nil, errors.New("请填写员工设备能访问的 HTTPS 地址，或选择同机试跑")
		}
	case "": // Older local clients post a standalone address.
	default:
		return "", nil, errors.New("请选择邀请方式")
	}
	if address != "" {
		if err := c.checkInviteRoute(ctx, address, mode == "local"); err != nil {
			return "", nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.engine == nil || c.retired {
		return "", nil, errors.New("请先保存 GitHub 仓库配置")
	}
	address = strings.TrimRight(address, "/")
	batch, issued, err := c.reg.IssueInvitations(names, address, arch, true)
	if err == nil && address != "" && !isLocalInviteAddress(address) {
		c.inviteAddress = address
	}
	return batch, issued, err
}
