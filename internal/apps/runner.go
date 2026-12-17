package apps

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/localui"
	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
	"github.com/rx1223/sparemill/internal/worker"
)

//go:embed runner.html
var runnerHTML string

//go:embed runner-diagnostics.js
var runnerDiagnosticsJS string

var runnerPage = localui.NewPage("Runner · 共享端", runnerHTML)

type runnerPrefs struct {
	ConnectionID   string       `json:",omitempty"`
	Paused         bool         `json:",omitempty"`
	Draining       bool         `json:",omitempty"`
	OtherTeams     []runnerTeam `json:",omitempty"`
	Name           string
	CoordinatorURL string
	Token          string
	worker.Resources
	// Remember a consumed invitation for idempotent retries, never the invitation itself.
	PairingDigest string     `json:",omitempty"`
	ResumeAt      *time.Time `json:",omitempty"`
	ShareAtLogin  bool       `json:",omitempty"` // Native login event only, never a normal launch.
}

type runnerApp struct {
	ctx  context.Context
	dir  string
	host runnerHost
	load worker.LoadMonitor

	// Serialize GUI and CLI operations, including pairing and settings writes.
	actions          sync.Mutex
	mu               sync.Mutex
	prefs            runnerPrefs
	phase            string    // empty when paused, or recover, share, drain
	resumeRetryAt    time.Time // Back off when the local host slot or runtime is unavailable.
	status           worker.Status
	multipassState   string // Last explicit check, or the initial executable lookup.
	pairResult       string // Most recent local attempt; stores only a fixed result code.
	pairIssue        string // Optional detail, never the address or the underlying error.
	connection       string // Result of the most recent heartbeat with the current credential.
	connectionAt     time.Time
	presence         map[string]runnerPresence
	claiming         bool
	updating         bool              // Temporary claim barrier, never saved in runner.json.
	updateReady      bool              // No further settings changes until restart or cancellation.
	resumeOnUpdate   bool              // One-shot consent from a verified update handoff.
	resumeOnLogin    bool              // Queued once per login, never persisted.
	activeLeases     map[string]string // Qualified lease ID -> team, through VM cleanup.
	nextTeam         string
	switchVersion    uint64 // A manual switch wins over an in-flight scheduling turn.
	drain            chan struct{}
	resourcesChanged chan struct{}
	recoveryFailed   bool
	cleanupRetryAt   time.Time
	cleanupAttempts  int
	closed           bool
	wg               sync.WaitGroup
	stateChanged     chan struct{}
	pauseChanged     chan struct{}
}

// One worker owns VM recovery and the host's shared resource budget.
type runnerHost struct {
	recover      func(context.Context, string, worker.Client) error
	retryCleanup func(context.Context, string, worker.Client) error
	run          func(context.Context, worker.Config, worker.Client, func(worker.Status)) error
}

// Ordinary launches start paused unless the employee's saved timed pause expires.
func Runner(ctx context.Context, dir string) (http.Handler, func(), error) {
	return newRunner(ctx, dir, runnerHost{recover: worker.Recover, retryCleanup: worker.RetryCleanup, run: worker.Run})
}

func newRunner(ctx context.Context, dir string, host runnerHost) (http.Handler, func(), error) {
	name, _ := os.Hostname()
	if strings.TrimSpace(name) == "" {
		name = "我的电脑"
	}
	cpus, total, _, err := worker.Capacity()
	if err != nil {
		cpus, total = 4, 8192
	}
	prefs := runnerPrefs{Name: name, Resources: worker.Resources{ReserveCPUs: (cpus + 1) / 2, ReserveMemoryMiB: max(1, total/512) * 256}}
	if err := store.Load(filepath.Join(dir, "runner.json"), &prefs); err != nil {
		return nil, nil, fmt.Errorf("无法读取共享设置: %w", err)
	}
	if err := prefs.validateTeams(); err != nil {
		return nil, nil, err
	}
	if prefs.MaxRunners < 0 || prefs.MaxRunners > protocol.MaxSlots {
		return nil, nil, errMaxRunners
	}
	if prefs.WarmPool < 0 || prefs.WarmPool > prefs.Resources.Limit() {
		return nil, nil, errWarmPool
	}
	ctx, cancel := context.WithCancel(ctx)
	a := &runnerApp{ctx: ctx, dir: dir, host: host, prefs: prefs, stateChanged: make(chan struct{}, 1), pauseChanged: make(chan struct{}, 1)}
	a.multipassState = "missing"
	if worker.MultipassInstalled() {
		a.multipassState = "unchecked"
	}
	if prefs.Token != "" || worker.HasVMJournal(dir) {
		a.beginRecovery()
	}
	a.wg.Add(3)
	go a.monitorLoad()
	go a.reportPresence()
	go a.resumeWhenDue()
	mux := http.NewServeMux()
	mux.HandleFunc("/cli/", a.cli)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		a.render(w, http.StatusOK, "", r.URL.Query().Get("saved"))
	})
	mux.HandleFunc("GET /runner-diagnostics.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		localui.Script(w, runnerDiagnosticsJS)
	})
	mux.HandleFunc("POST /pair", a.action(a.pair))
	mux.HandleFunc("POST /connection", a.action(a.connectionForm))
	mux.HandleFunc("POST /settings", a.action(a.settings))
	mux.HandleFunc("POST /check-runtime", a.action(func(r *http.Request) error {
		if _, err := a.idlePrefs(); err != nil {
			return err
		}
		// The result is shown in the setup card after redirect.
		_ = a.checkMultipass(r.Context())
		return nil
	}))
	mux.HandleFunc("POST /start", a.action(a.start))
	mux.HandleFunc("POST /pause", a.action(a.pause))
	mux.HandleFunc("POST /recover", a.action(a.retryRecovery))
	return &runnerPanel{ServeMux: mux, app: a}, func() {
		a.mu.Lock()
		a.closed = true
		cancel()
		a.mu.Unlock()
		a.wg.Wait()
	}, nil
}

func (a *runnerApp) action(f func(*http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if err := r.ParseForm(); err != nil {
			a.render(w, http.StatusBadRequest, "表单过大或格式有误。", "")
			return
		}
		a.actions.Lock()
		err := f(r)
		a.actions.Unlock()
		if err != nil {
			a.render(w, http.StatusBadRequest, err.Error(), "")
			return
		}
		location := "/"
		if r.URL.Path == "/settings" {
			location = "/?saved=resources"
		} else if r.URL.Path == "/pair" && r.PostForm.Get("share") != "start" {
			location = "/?saved=paired"
		}
		http.Redirect(w, r, location, http.StatusSeeOther)
	}
}

// idlePrefs protects operations that require the current worker to finish, such as pairing.
func (a *runnerApp) idlePrefs() (runnerPrefs, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed || a.updateReady || a.ctx.Err() != nil {
		return runnerPrefs{}, errors.New("程序正在退出")
	}
	if a.phase != "" {
		return runnerPrefs{}, errors.New("请先暂停共享并等待当前操作结束")
	}
	return a.prefs, nil
}

func (a *runnerApp) save(p runnerPrefs) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.saveLocked(p)
}

func (a *runnerApp) saveLocked(p runnerPrefs) error {
	if err := store.Save(filepath.Join(a.dir, "runner.json"), p); err != nil {
		return fmt.Errorf("保存设置失败: %w", err)
	}
	if a.prefs.Token != p.Token || a.prefs.CoordinatorURL != p.CoordinatorURL {
		a.connection, a.connectionAt = "", time.Time{}
		if teams := p.teams(); len(teams) > 0 {
			info := a.presence[teams[0].ID]
			a.connection, a.connectionAt = info.result, info.at
		}
	}
	if a.phase == "share" && a.prefs.Resources != p.Resources {
		a.status.OfferState = ""
		select {
		case a.resourcesChanged <- struct{}{}:
		default:
		}
		if a.status.State == "waiting" || a.status.State == "waiting_for_capacity" || protocol.AdmissionBlocked(a.status.State) {
			// Occupancy remains charged until the worker confirms VM cleanup.
			a.status.State, a.status.Message = "connecting", "正在按新设置检查接单条件"
		}
	}
	for id := range a.presence {
		if _, ok := p.team(id); !ok {
			delete(a.presence, id)
		}
	}
	a.prefs = p
	a.changed()
	return nil
}

func (a *runnerApp) pair(r *http.Request) error {
	address := strings.TrimSpace(r.PostForm.Get("url"))
	parts := strings.Fields(r.PostForm.Get("code"))
	var code string
	switch len(parts) {
	case 1:
		if address == "" {
			return a.recordPair("incomplete_invitation", "请粘贴管理员发来的整行团队邀请。只有配对码时，请在可选设置中填写 Coordinator 地址")
		}
		code = parts[0]
	case 2:
		address, code = parts[0], parts[1]
	default:
		return a.recordPair("incomplete_invitation", "请复制完整的团队邀请，包含 Coordinator 地址和一个配对码")
	}
	name := strings.TrimSpace(r.PostForm.Get("name"))
	add := r.PostForm.Get("add")
	target, primary := r.PostForm.Get("connection_id"), r.PostForm.Get("repair_primary")
	if add != "" && add != "true" && add != "false" ||
		primary != "" && (target == "" || primary != "true" && primary != "false") ||
		target != "" && (add == "true" || r.PostForm.Get("share") == "start") {
		return errors.New("未知团队连接操作")
	}
	if name == "" {
		a.mu.Lock()
		name = a.prefs.Name
		if t, ok := a.prefs.team(target); ok {
			name = t.Name
		}
		a.mu.Unlock()
	}
	if err := a.pairAt(r.Context(), address, name, code, add == "true", target, primary == "false"); err != nil {
		return err
	}
	if r.PostForm.Get("share") != "start" {
		return nil
	}
	if err := a.start(r); err != nil {
		return fmt.Errorf("设备已配对。%w。准备好后可点击「开始共享」重试", err)
	}
	return nil
}

func invitationDigest(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

func (a *runnerApp) pairDevice(ctx context.Context, address, name, code string) error {
	return a.pairTeam(ctx, address, name, code, false, "")
}

// Legacy clients address the primary only. Never reinterpret their stale
// request as permission to change a connection that is no longer primary.
func (a *runnerApp) pairTeam(ctx context.Context, address, name, code string, add bool, target string) error {
	return a.pairAt(ctx, address, name, code, add, target, false)
}

// All callers hold actions throughout pairing. A paused team stays paused,
// so the router cannot accept a late claim for it while we contact its API.
func (a *runnerApp) pairAt(ctx context.Context, address, name, code string, add bool, target string, secondary bool) error {
	a.mu.Lock()
	p, phase, closed, recoveryFailed := a.prefs, a.phase, a.closed || a.updateReady, a.recoveryFailed
	views := a.connectionViews()
	a.mu.Unlock()
	if closed || a.ctx.Err() != nil {
		return errors.New("程序正在退出")
	}
	if recoveryFailed || phase == "recover" {
		return errors.New("重新配对前，请先完成上一台虚拟机的回收")
	}
	address, name, code = strings.TrimSpace(address), strings.TrimSpace(name), strings.TrimSpace(code)
	if len(name) == 0 || len(name) > 100 || code == "" {
		return a.recordPair("invalid_input", "请提供设备名称（最多 100 字节）和配对码")
	}
	digest := invitationDigest(code)
	teams := p.teams()
	index := 0
	if target != "" {
		index = slices.IndexFunc(teams, func(t runnerTeam) bool { return t.ID == target })
		if add || index < 0 || (index != 0) != secondary {
			return errors.New("找不到此团队连接，请刷新后重试")
		}
	}
	for i, t := range teams {
		if teamAddress(t.CoordinatorURL) != teamAddress(address) {
			continue
		}
		if t.PairingDigest == digest && views[i].CoordinatorState == "access_denied" {
			return a.recordPair("invitation_rejected", "这份邀请已用过，请向管理员索取新邀请")
		}
		if t.Name == name && t.PairingDigest == digest && !t.Draining {
			if add || i == index {
				return a.recordPair("paired", "")
			}
		}
		if i != index || add {
			return errors.New("已连接此管理端。如需修复，请暂停共享并重新配对")
		}
	}
	if !add && len(teams) > 0 && (views[index].Busy || teams[index].Draining ||
		phase == "share" && (target == "" || !teams[index].Paused)) {
		return errors.New("请先暂停此团队，等待任务和清理结束后再重新配对")
	}
	if phase != "" && phase != "share" {
		return errors.New("请先暂停共享并等待当前操作结束")
	}
	if (add || target != "") && p.ResumeAt != nil {
		return errors.New("添加新团队前，请先取消定时恢复")
	}
	client, err := deviceapi.NewClient(address, "")
	if err != nil {
		message := "邀请中的 Coordinator 地址无效。请复制管理员提供的完整 HTTPS 地址和配对码"
		if hint := deviceapi.ConnectionHint(address, nil); hint != "" {
			return a.recordPairIssue("invalid_address", "tailnet_ip", message+" "+hint)
		}
		return a.recordPair("invalid_address", message)
	}
	token, err := client.Pair(ctx, name, code)
	if err != nil {
		result := coordinatorResult(err)
		problem := deviceapi.DiagnoseConnection(address, err)
		if result == "access_denied" {
			result = "invitation_rejected"
			// Pair returns 403 when an invitation is refused. A 401 can
			// come from an upstream proxy before the request reaches us.
			if problem.Code == "http_403" {
				problem.Hint = "Coordinator 未接受本次邀请。配对码可能已过期、用过或被替换，请管理员重新生成邀请并粘贴整行"
			}
		}
		return a.recordPairIssue(result, problem.Code, problem.Hint)
	}
	team := runnerTeam{ID: store.Secret(12), Name: name, CoordinatorURL: address, Token: token, PairingDigest: digest}
	if add || len(teams) == 0 {
		teams = append(teams, team)
	} else {
		if teamAddress(teams[index].CoordinatorURL) != teamAddress(team.CoordinatorURL) {
			p.ShareAtLogin = false
		}
		team.Paused = teams[index].Paused
		teams[index] = team
	}
	p.setTeams(teams)
	p.ResumeAt = nil // Consent to resume on the previous team does not transfer.
	a.mu.Lock()
	// A worker failure while pairing may have started a recovery requirement.
	// Never replace the owner of an unfinished VM or its cleanup journal.
	if a.closed || a.updateReady || a.recoveryFailed || a.phase == "recover" ||
		(target != "" && a.activeFor(target) != 0) {
		a.mu.Unlock()
		return a.recordPair("local_save_failed", "请先暂停此团队，等待任务和清理结束后再重新配对")
	}
	err = a.saveLocked(p)
	if err == nil {
		a.clearResumeLocked() // Consent never transfers to a new pairing.
	}
	if err == nil && a.phase == "share" {
		select {
		case a.resourcesChanged <- struct{}{}:
		default:
		}
	}
	a.mu.Unlock()
	if err != nil {
		return a.recordPair("local_save_failed", "Coordinator 已接受邀请，但本机未能保存配对。请检查配置目录是否可写，再请管理员生成新邀请")
	}
	return a.recordPair("paired", "")
}

// Compare only durable resource preferences. A heartbeat or a VM transition
// must not invalidate an employee's edit, and no device identity is needed.
func runnerReserveRevision(cpu, memory, slots, warm int, ac, idle, smart bool, schedule string) string {
	return fmt.Sprintf("%d/%d/%d/%d/%t/%t/%t/%s", cpu, memory, slots, warm, ac, idle, smart, schedule)
}

func (s runnerSnapshot) reserveRevision() string {
	return runnerReserveRevision(s.ReserveCPU, s.ReserveMemoryMiB, s.MaxRunners, s.WarmPool, s.OnlyOnAC, s.IdleOnly, s.SmartSharing, s.Schedule)
}

func (a *runnerApp) savedReserveRevision() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	// An unpaired or temporarily paused worker may have prewarming disabled
	// at runtime while the saved user preference is still enabled.
	r := a.prefs.Resources
	return runnerReserveRevision(r.ReserveCPUs, r.ReserveMemoryMiB, r.Limit(), r.WarmPool, r.OnlyOnAC, r.IdleOnly, r.SmartSharing, r.Window.String())
}

func (a *runnerApp) settings(r *http.Request) error {
	if r.PostForm.Has("revision") && r.PostForm.Get("revision") != a.savedReserveRevision() {
		return errReserveChanged
	}
	cores, err := strconv.Atoi(r.PostForm.Get("cpus"))
	if err != nil {
		return errors.New("请填写整数 CPU 数量")
	}
	gib, err := strconv.ParseFloat(r.PostForm.Get("memoryGiB"), 64)
	if err != nil {
		return errors.New("请填写有效的内存 GiB 数量")
	}
	var policy admissionEdits
	if r.PostForm.Has("max_runners") {
		if err := policy.setMaxRunners(r.PostForm.Get("max_runners")); err != nil {
			return err
		}
	}
	if r.PostForm.Has("warm_pool") {
		if err := policy.setWarmPool(r.PostForm.Get("warm_pool")); err != nil {
			return err
		}
	}
	if r.PostForm.Has("onlyOnAC") {
		value := r.PostForm.Get("onlyOnAC") == "on"
		policy.OnlyOnAC = &value
	}
	if r.PostForm.Has("idleOnly") {
		value := r.PostForm.Get("idleOnly") == "on"
		policy.IdleOnly = &value
	}
	if r.PostForm.Has("smart_sharing") {
		value := r.PostForm.Get("smart_sharing")
		if value != "true" && value != "false" {
			return errors.New("请选择智能或固定共享模式")
		}
		smart := value == "true"
		policy.SmartSharing = &smart
	}
	if r.PostForm.Has("scheduleDays") {
		value := r.PostForm.Get("scheduleDays")
		if value != "off" {
			value += "@" + r.PostForm.Get("scheduleStart") + "-" + r.PostForm.Get("scheduleEnd")
		}
		policy.Schedule = &value
	}
	return a.reserve(cores, gib*1024, policy)
}

type admissionEdits struct {
	MaxRunners   *int    `json:"max_runners"`
	WarmPool     *int    `json:"warm_pool"`
	OnlyOnAC     *bool   `json:"only_on_ac"`
	IdleOnly     *bool   `json:"idle_only"`
	SmartSharing *bool   `json:"smart_sharing"`
	Schedule     *string `json:"schedule"`
}

var errMaxRunners = errors.New("并发任务数须为 1 到 4 之间的整数")

var errReserveChanged = errors.New("设置已在别处更改。请核对最新设置后再次保存。")
var errWarmPool = errors.New("预热虚拟机数量须为 0 到并发上限之间的整数")

func (p *admissionEdits) setWarmPool(raw string) error {
	n, err := strconv.Atoi(raw)
	if err != nil {
		return errWarmPool
	}
	p.WarmPool = &n
	return nil
}

func (p *admissionEdits) setMaxRunners(raw string) error {
	n, err := strconv.Atoi(raw)
	if err != nil {
		return errMaxRunners
	}
	p.MaxRunners = &n
	return nil
}

func (a *runnerApp) currentResources() worker.Resources {
	a.mu.Lock()
	defer a.mu.Unlock()
	r := a.prefs.Resources
	if a.updating || a.closed || !a.prefs.enabled() {
		r.WarmPool = 0
	}
	return r
}

// Settings mutations (including the timed pause scheduler) share the actions lock.
// The worker snapshots only the persisted resources, never a partially saved draft.
func (a *runnerApp) reserve(cores int, memoryMiB float64, policy admissionEdits) error {
	a.mu.Lock()
	p, closed := a.prefs, a.closed || a.updateReady
	a.mu.Unlock()
	if closed || a.ctx.Err() != nil {
		return errors.New("程序正在退出")
	}
	cpus, total, _, err := worker.Capacity()
	if err != nil {
		return err
	}
	if cores < 0 || cores > cpus {
		return fmt.Errorf("本机保留的 CPU 数量须为 0 到 %d 之间的整数", cpus)
	}
	if !(memoryMiB >= 0 && memoryMiB <= float64(total)) {
		return fmt.Errorf("本机保留的内存须为 0 到 %d MiB 之间的数值", total)
	}
	p.ReserveCPUs, p.ReserveMemoryMiB = cores, int(math.Round(memoryMiB))
	if policy.MaxRunners != nil {
		if *policy.MaxRunners < 1 || *policy.MaxRunners > protocol.MaxSlots {
			return errMaxRunners
		}
		p.MaxRunners = *policy.MaxRunners
		p.WarmPool = min(p.WarmPool, p.MaxRunners)
	}
	if policy.WarmPool != nil {
		if *policy.WarmPool < 0 || *policy.WarmPool > p.Resources.Limit() {
			return errWarmPool
		}
		p.WarmPool = *policy.WarmPool
	}
	if policy.OnlyOnAC != nil {
		p.OnlyOnAC = *policy.OnlyOnAC
	}
	if policy.IdleOnly != nil {
		p.IdleOnly = *policy.IdleOnly
	}
	if policy.SmartSharing != nil {
		if *policy.SmartSharing && !worker.SmartSupported() {
			return errors.New("当前版本不支持智能共享，请使用固定模式")
		}
		p.SmartSharing = *policy.SmartSharing
	}
	if policy.Schedule != nil {
		p.Window, err = worker.ParseTimeWindow(*policy.Schedule)
		if err != nil {
			return err
		}
	}
	return a.save(p)
}

func (a *runnerApp) checkMultipass(ctx context.Context) error {
	err := worker.CheckMultipass(ctx)
	state := "ready"
	if err != nil {
		state = "unavailable"
		if errors.Is(err, worker.ErrMultipassAccessDenied) {
			state = "access_denied"
		} else if !worker.MultipassInstalled() {
			state = "missing"
		}
	}
	a.mu.Lock()
	a.multipassState = state
	a.mu.Unlock()
	return err
}

func (a *runnerApp) start(r *http.Request) error {
	return a.startSharing(r.Context())
}

func (a *runnerApp) startSharing(ctx context.Context) error {
	// Both the panel and CLI hold actions throughout this transition.
	a.mu.Lock()
	if a.updating {
		a.mu.Unlock()
		return errors.New("程序正在退出")
	}
	alreadySharing := a.phase == "share" && !a.closed
	a.mu.Unlock()
	if alreadySharing {
		return nil
	}
	p, err := a.idlePrefs()
	if err != nil {
		return err
	}
	if p.Token == "" {
		return errors.New("请先将这台电脑与协调端配对")
	}
	if !p.enabled() {
		return errors.New("所有团队均已暂停，请在团队连接中恢复共享")
	}
	client := &runnerRouter{app: a}
	if err := a.checkMultipass(ctx); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed || a.ctx.Err() != nil {
		return errors.New("程序正在退出")
	}
	if a.recoveryFailed {
		return errors.New("请先点击「重试回收」并等待完成")
	}
	a.phase, a.drain = "share", make(chan struct{})
	a.changed()
	a.status = worker.Status{State: "connecting", Message: "正在连接协调端"}
	a.resourcesChanged = make(chan struct{}, 1)
	cfg := worker.Config{StateDir: a.dir, Load: &a.load, Resources: a.currentResources, ResourcesChanged: a.resourcesChanged, Drain: a.drain}
	if p.ResumeAt != nil {
		cfg.OnReady = func() error { return a.consumeTimedPause(p.ResumeAt) }
	} else if a.resumePendingLocked() {
		cfg.OnReady = func() error {
			a.mu.Lock()
			defer a.mu.Unlock()
			a.clearResumeLocked()
			return nil
		}
	}
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		err := a.host.run(a.ctx, cfg, client, func(s worker.Status) {
			a.mu.Lock()
			a.status = s
			a.changed()
			a.mu.Unlock()
		})
		canRetry := a.repairable(err)
		a.mu.Lock()
		defer a.mu.Unlock()
		startupFailed := a.phase == "share" && (a.resumePendingLocked() || p.ResumeAt != nil && a.prefs.ResumeAt == p.ResumeAt)
		a.phase, a.drain = "", nil
		canRetry = canRetry && a.cleanupIdleLocked()
		a.changed()
		a.status = worker.Status{}
		if err != nil && a.ctx.Err() == nil {
			a.status = worker.Status{State: "error", Message: err.Error()}
			if startupFailed {
				a.delayResume(err)
			} else {
				a.recoveryFailed = true
				if canRetry {
					a.scheduleCleanupLocked()
				}
			}
		}
	}()
	return nil
}

func (a *runnerApp) retryRecovery(*http.Request) error {
	p, err := a.idlePrefs()
	if err != nil {
		return err
	}
	if p.Token == "" && !worker.HasVMJournal(a.dir) {
		a.mu.Lock()
		failed := a.recoveryFailed
		a.mu.Unlock()
		if !failed {
			return errors.New("请先与协调端配对")
		}
	}
	a.beginRecovery()
	return nil
}

func (a *runnerApp) beginRecovery() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.beginRecoveryLocked(false)
}

func (a *runnerApp) beginRecoveryLocked(automatic bool) {
	if a.closed || a.ctx.Err() != nil || a.phase != "" || a.updateReady {
		return
	}
	recoverVMs := a.host.recover
	a.cleanupRetryAt = time.Time{}
	if automatic {
		a.cleanupAttempts++
		recoverVMs = a.host.retryCleanup
	} else {
		a.cleanupAttempts = 0
	}
	a.phase = "recover"
	a.changed()
	a.status = worker.Status{Message: "正在检查上次退出时留下的虚拟机"}
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		err := recoverVMs(a.ctx, a.dir, &runnerRouter{app: a})
		canRetry := a.repairable(err)
		a.actions.Lock()
		defer a.actions.Unlock()
		a.mu.Lock()
		if err == nil {
			a.activeLeases = nil
			err = a.removeDrainedLocked()
		}
		defer a.mu.Unlock()
		a.phase = ""
		a.changed()
		a.recoveryFailed = err != nil
		a.status = worker.Status{}
		if err != nil {
			a.status = worker.Status{State: "error", Message: err.Error()}
			if canRetry {
				a.scheduleCleanupLocked()
			}
		} else {
			a.cleanupAttempts = 0
		}
	}()
}

func (s runnerSnapshot) sharingReason() string {
	if s.Sharing == nil || s.Sharing.Reason == "" {
		return ""
	}
	return localui.SharingReason(s.Sharing.Reason)
}

type runnerView struct {
	Health                                                          runnerHealth
	LocalActivity                                                   localui.RunnerActivity
	MaxRunners, WarmPool                                            int
	ReserveRevision                                                 string
	Connections                                                     []runnerConnectionView
	IdleOnly, SmartSharing, SmartSupported, SmartActive             bool
	SharingReason                                                   string
	MaxCPUs                                                         int
	MaxGiB                                                          float64
	Window                                                          worker.TimeWindow
	ResumeLabel                                                     string
	MultipassState                                                  string
	MacOS                                                           bool
	Name, URL, Error, Message, State                                string
	NextAction, DiagnosticJSON, Confirmation, Phase                 string
	OnlyOnAC, ShowRepair                                            bool
	CPUs, ReserveCPUs, OfferCPUs                                    int
	TotalGiB, ReserveGiB, OfferGiB                                  float64
	CapacityKnown, Paired, Idle, CanStart, CanPair, CanPause, Retry bool
}

func (a *runnerApp) render(w http.ResponseWriter, code int, message, saved string) {
	s := a.snapshot()
	idle := s.phase == ""
	window, _ := worker.ParseTimeWindow(s.Schedule)
	if window.Start == "" {
		window.Start, window.End = "18:00", "08:00"
	}
	v := runnerView{Health: s.Health, LocalActivity: s.LocalActivity, MaxRunners: s.MaxRunners, WarmPool: s.WarmPool, ReserveRevision: s.reserveRevision(), Connections: s.Connections, IdleOnly: s.IdleOnly, Window: window,
		SmartSharing: s.SmartSharing, SmartSupported: s.SmartSupported, SmartActive: s.Sharing != nil, SharingReason: s.sharingReason(),
		MaxCPUs: max(0, s.TotalCPU-s.ReserveCPU), MaxGiB: float64(max(0, s.TotalMemoryMiB-s.ReserveMemoryMiB)) / 1024,
		MultipassState: s.MultipassState, MacOS: runtime.GOOS == "darwin",
		ResumeLabel: resumeLabel(s.ResumeAt),
		Name:        s.Name, URL: s.CoordinatorURL, Error: message, Message: s.Message,
		CPUs: s.TotalCPU, TotalGiB: float64(s.TotalMemoryMiB) / 1024, ReserveCPUs: s.ReserveCPU, ReserveGiB: float64(s.ReserveMemoryMiB) / 1024,
		OfferCPUs: s.ShareableCPU, OfferGiB: float64(s.ShareableMemoryMiB) / 1024,
		CapacityKnown: s.CapacityKnown, Paired: s.Paired, Idle: idle,
		CanStart: canStartWith(s.Connections) && s.State == "paused", CanPair: s.State == "paused",
		CanPause: s.phase == "share", Retry: idle && s.State == "error",
		NextAction: s.nextAction(), DiagnosticJSON: s.diagnostics().text(), OnlyOnAC: s.OnlyOnAC, Phase: s.phase,
		ShowRepair: s.Paired && s.State == "paused" && s.CoordinatorState == "access_denied",
	}
	switch saved {
	case "resources":
		v.Confirmation = "资源设置已保存。下次接单按新设置检查。"
	case "paired":
		if s.Paired && s.State == "paused" {
			v.Confirmation = "配对成功。准备接任务时，点击「开始共享」。"
		}
	}
	switch s.State {
	case "accepting":
		v.State = "正在等待任务"
		switch s.Activity {
		case protocol.WaitingForLoad, protocol.WaitingForPower, protocol.WaitingForDisk, protocol.WaitingForIdle, protocol.WaitingForSchedule, "waiting_for_capacity", "waiting_for_connection":
			v.State = "共享已开启 · 等待接单条件"
		case "connecting":
			v.State = "正在连接"
		}
	case "working":
		v.State = "临时 Runner 运行中"
		if s.LocalActivity.Stage == "preparing" {
			v.State = "正在准备运行环境"
		}
	case "cleaning":
		v.State = "正在回收虚拟机"
	case "draining":
		v.State = "正在暂停 · 等待已领取的任务结束"
		if s.LocalActivity.Stage == "cleaning" {
			v.State = "正在回收虚拟机"
		}
	case "recovering":
		v.State = "正在检查上次任务"
	case "error":
		v.State = "共享遇到问题"
		if idle {
			v.State = "已暂停 · 需要检查现场"
		}
	default:
		v.State = "已暂停"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_ = runnerPage.ExecuteTemplate(w, "page", v)
}

// Signal phase changes promptly, coalescing transitions while a report is in flight.
func (a *runnerApp) changed() {
	select {
	case a.stateChanged <- struct{}{}:
	default:
	}
	select {
	case a.pauseChanged <- struct{}{}:
	default:
	}
}

func (a *runnerApp) monitorLoad() {
	defer a.wg.Done()
	a.load.Run(a.ctx, a.dir, func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.phase == "share" && a.prefs.SmartSharing && a.prefs.enabled() && !a.closed
	}, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		select {
		case a.resourcesChanged <- struct{}{}:
		default:
		}
		a.changed()
	})
}

func (a *runnerApp) reportPresence() {
	defer a.wg.Done()
	ticker := time.NewTicker(12 * time.Second)
	defer ticker.Stop()
	for {
		a.updatePresence()
		select {
		case <-a.ctx.Done():
			return
		case <-ticker.C:
		case <-a.stateChanged:
		}
	}
}

func (a *runnerApp) updatePresence() {
	a.mu.Lock()
	p, phase, status, failed := a.prefs, a.phase, a.status, a.recoveryFailed
	a.mu.Unlock()
	if p.Token == "" {
		return
	}
	h := protocol.Heartbeat{State: runnerState(phase, status.State, failed)}
	arch, err := worker.GuestArch()
	if err != nil {
		return
	}
	h.Arch = arch
	h.MaxRunners, h.Docker = p.Resources.Limit(), true
	offerState := status.State
	switch h.State {
	case "working", "cleaning":
		// Only advertise a spare slot after worker admission checks passed.
		h.State = "busy"
		offerState = status.OfferState
		if offerState == "waiting" && status.ForClaim().ActiveVMs < h.MaxRunners {
			h.State = "available"
		} else if protocol.AdmissionBlocked(offerState) {
			h.State = offerState
		}
	case "accepting":
		h.State = "available"
		if protocol.AdmissionBlocked(offerState) {
			h.State = offerState
		}
	}
	offer := h.State == "available" && (offerState == "waiting" || offerState == "waiting_for_capacity")
	if offer || (p.SmartSharing && phase == "share") {
		logical, total, available, err := worker.Capacity()
		plan := a.load.Plan(logical, total, available, p.Resources, status.ForClaim())
		h.Sharing = plan.Sharing
		if offer && err == nil {
			h.CPUs, h.MemoryMiB, h.CapacityKnown = plan.CPUs, plan.MemoryMiB, true
		}
		if h.State == "available" && plan.LoadBlocked() {
			h.State = protocol.WaitingForLoad
		} else if offer && status.ActiveVMs > 0 && (!h.CapacityKnown || h.CPUs < 1 || h.MemoryMiB < 512) {
			h.State = "busy"
		}
	}
	var group sync.WaitGroup
	for _, team := range p.teams() {
		group.Add(1)
		go func() { defer group.Done(); a.teamHeartbeat(team, h, p.Resources, status) }()
	}
	group.Wait()
	if phase == "" && a.actions.TryLock() {
		a.mu.Lock()
		stillPaused := a.phase == "" && !a.closed && !a.recoveryFailed
		a.mu.Unlock()
		if stillPaused && worker.HasPendingReceipt(a.dir) {
			_ = worker.RetryReceipt(a.ctx, &runnerRouter{app: a}, a.dir)
		}
		a.actions.Unlock()
	}
}

func (a *runnerApp) teamHeartbeat(team runnerTeam, h protocol.Heartbeat, resources worker.Resources, status worker.Status) {
	c, err := deviceapi.NewClient(team.CoordinatorURL, team.Token)
	if err != nil {
		return
	}
	a.mu.Lock()
	current, ok := a.prefs.team(team.ID)
	if !ok || a.closed {
		a.mu.Unlock()
		return
	}
	switch {
	case (a.updating || current.Paused || current.Draining) && a.activeFor(team.ID) > 0:
		h.State = "draining"
	case a.updating || current.Paused || current.Draining:
		h.State = "paused"
	case h.State == "available" && (a.phase != "share" || a.prefs.Resources != resources || a.status != status ||
		len(a.activeLeases) != status.ActiveVMs-status.WarmVMs || len(a.activeLeases) >= resources.Limit()):
		// A lease, pause, or edit raced the OS probes. Notify conservatively;
		// the next stateChanged pass recomputes the offer.
		h.State = "busy"
	}
	if h.State != "available" {
		h.CPUs, h.MemoryMiB, h.CapacityKnown = 0, 0, false
	}
	// Never leak host activity to a paused or disconnected team. Each team
	// gets its own copy because heartbeats are sent in parallel.
	if h.Sharing != nil {
		if h.State == "paused" || h.State == "draining" || a.phase != "share" || !a.prefs.SmartSharing {
			h.Sharing = nil
		} else {
			info := *h.Sharing
			info.CPUs, info.MemoryMiB = h.CPUs, h.MemoryMiB
			h.Sharing = &info
		}
	}
	a.mu.Unlock()
	ctx, cancel := context.WithTimeout(a.ctx, 4*time.Second)
	err = c.Heartbeat(ctx, h)
	cancel()
	a.mu.Lock()
	if _, ok := a.prefs.team(team.ID); !ok {
		a.mu.Unlock()
		return
	}
	if a.presence == nil {
		a.presence = make(map[string]runnerPresence)
	}
	info := runnerPresence{result: coordinatorResult(err), at: time.Now().UTC(), problem: deviceapi.DiagnoseConnection(team.CoordinatorURL, err)}
	a.presence[team.ID] = info
	if a.prefs.Token == team.Token && a.prefs.CoordinatorURL == team.CoordinatorURL {
		a.connection, a.connectionAt = info.result, info.at
	}
	retry := err == nil && a.phase != "recover" && a.activeFor(team.ID) == 0 && !a.closed
	a.mu.Unlock()
	if retry {
		router := &runnerRouter{app: a}
		dir := router.receiptDir(team.ID)
		if worker.HasPendingReceipt(dir) {
			_ = worker.RetryReceipt(a.ctx, router, dir)
		}
	}
}
