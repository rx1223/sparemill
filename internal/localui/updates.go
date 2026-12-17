package localui

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rx1223/sparemill/internal/cli"
	"github.com/rx1223/sparemill/internal/store"
	"github.com/rx1223/sparemill/internal/updatefeed"
)

type openUpdateFeed func(context.Context, string) (*updatefeed.Feed, error)

//go:embed updates.html
var updatesBody string

//go:embed updates.js
var updatesJS string

var updatesPage = NewPage("软件更新", updatesBody)

type updatePreferences struct {
	Automatic bool `json:"automatic"`
	updateBackoff
}

type updateView struct {
	Role, Version, Message, LastCheck, NextCheck, Target string
	Candidate                                            string // checked by the native app, not yet authorized for installation
	Postponed, RateLimited                               bool
	Available, Automatic, Busy, Staged                   bool
}

type updateAction int

const (
	probeUpdate updateAction = iota
	stageInBackground
	stageWithAuthorization
)

type runSparkle func(context.Context, string, updateAction) int

// Sparkle stages the update. The native bridge owns the idle restart.
type desktopUpdates struct {
	ctx       context.Context
	stop      context.CancelFunc
	wg        sync.WaitGroup
	openFeed  openUpdateFeed
	prefsPath string
	bundle    string
	execute   runSparkle

	mu          sync.Mutex
	view        updateView
	cancelCheck context.CancelFunc
	gate        updateGate
	lastPoll    time.Time
	expire      *time.Timer
	committed   bool
	next        *time.Timer
	nextAt      time.Time
	backoff     updateBackoff
}

func bundledSparkle(role string, peer *atomic.Pointer[net.UnixConn]) runSparkle {
	if runtime.GOOS != "darwin" {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return nil
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return nil
	}
	macos := filepath.Dir(exe)
	contents := filepath.Dir(macos)
	app := filepath.Dir(contents)
	if filepath.Base(exe) != "sparemill-"+role || filepath.Base(macos) != "MacOS" || filepath.Base(contents) != "Contents" || !strings.HasSuffix(app, ".app") {
		return nil
	}
	helper := filepath.Join(contents, "Helpers", "SpareMill Updater.app", "Contents", "MacOS", "sparkle")
	if stat, err := os.Stat(helper); err != nil || !stat.Mode().IsRegular() || stat.Mode()&0111 == 0 {
		return nil
	}
	return func(ctx context.Context, feed string, action updateAction) int {
		args := []string{"--feed-url", "-", "--user-agent-name", "SpareMill"}
		if action == probeUpdate {
			args = append(args, "--probe")
		} else {
			args = append(args, "--check-immediately", "--defer-install")
			// An automatic startup check can finish before the first menu poll.
			for deadline := time.Now().Add(10 * time.Second); peer.Load() == nil && time.Now().Before(deadline); {
				select {
				case <-ctx.Done():
					return -1
				case <-time.After(100 * time.Millisecond):
				}
			}
			if pid := cli.DesktopPeerPID(peer.Load()); pid > 1 {
				args = append(args, "--desktop-peer", strconv.Itoa(pid))
			}
			if action == stageWithAuthorization {
				args = append(args, "--interactive")
			}
		}
		cmd := exec.CommandContext(ctx, helper, append(args, app)...)
		cmd.Stdin = strings.NewReader(feed + "\n")
		if err := cmd.Run(); err != nil {
			var failure *exec.ExitError
			if errors.As(err, &failure) {
				return failure.ExitCode()
			}
			return -1
		}
		return 0
	}
}

func newDesktopUpdates(ctx context.Context, role, dir string, openFeed openUpdateFeed, run runSparkle) *desktopUpdates {
	ctx, cancel := context.WithCancel(ctx)
	u := &desktopUpdates{ctx: ctx, stop: cancel, openFeed: openFeed, execute: run, prefsPath: filepath.Join(dir, "updates.json"), bundle: bundledDesktop(role),
		view: updateView{Role: role, Version: Version, Available: run != nil && openFeed != nil}}
	var prefs updatePreferences
	if err := store.Load(u.prefsPath, &prefs); err != nil {
		u.view.Message = "无法读取更新偏好，请重新保存。"
	} else {
		u.view.Automatic, u.backoff = prefs.Automatic, prefs.updateBackoff
	}
	u.mu.Lock()
	u.scheduleLocked(startupDelay())
	u.mu.Unlock()
	return u
}

func (u *desktopUpdates) close() {
	u.mu.Lock()
	u.stop()
	u.stopScheduleLocked()
	if u.expire != nil {
		u.expire.Stop()
		u.expire = nil
	}
	u.mu.Unlock()
	u.wg.Wait()
}

func (u *desktopUpdates) start(manual bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.startLocked(manual)
}

func (u *desktopUpdates) startLocked(manual bool) {
	mode := stageInBackground
	if manual {
		mode = stageWithAuthorization
	}
	u.beginLocked(mode, "")
}

// The native Check button only probes. An explicit install revalidates the
// selected version against the signed feed before Sparkle can stage it.
func (u *desktopUpdates) nativeCheck(install bool, version string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !install {
		u.beginLocked(probeUpdate, "")
		return nil
	}
	if version == "" || version != u.view.Candidate || !newerRelease(version, Version) {
		return errors.New("可用版本已变更，请重新检查更新。")
	}
	u.beginLocked(stageWithAuthorization, version)
	return nil
}

func (u *desktopUpdates) beginLocked(mode updateAction, expected string) {
	if u.ctx.Err() != nil || !u.view.Available || u.view.Busy || u.view.Staged || (mode == stageInBackground && !u.view.Automatic) {
		return
	}
	if u.backoff.RetryAt > time.Now().Unix() {
		u.scheduleLocked(0)
		return
	}
	var resumeAt time.Time
	if mode == probeUpdate && !u.view.RateLimited {
		resumeAt = u.nextAt
	}
	u.stopScheduleLocked()
	ctx, cancel := context.WithTimeout(u.ctx, 10*time.Minute)
	u.view.Busy, u.view.Message = true, "正在检查 GitHub 上的 SpareMill 更新…"
	u.view.Target, u.view.Candidate = "", ""
	u.cancelCheck = cancel
	u.wg.Add(1)
	go func() {
		defer u.wg.Done()
		defer cancel()
		message, staged, limited := u.check(ctx, mode, expected)
		u.mu.Lock()
		defer u.mu.Unlock()
		if ctx.Err() != nil && !staged {
			u.view.Candidate = ""
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				message = "检查超时，请确认网络连接后重试。"
			} else {
				message = "此次检查已取消。"
			}
		}
		u.view.Busy, u.view.Staged, u.view.Message = false, staged, message
		u.view.LastCheck = time.Now().Format("2006-01-02 15:04")
		u.cancelCheck = nil
		u.finishScheduleLocked(limited, ctx.Err() != nil, resumeAt)
		if staged {
			// Stop accepting jobs at the staging acknowledgement, rather
			// than waiting for the next six-second menu poll.
			if ctx.Err() != nil {
				u.postponeLocked(true)
			} else if u.gate != nil {
				u.advanceLocked(false)
			}
		}
	}()
}

func (u *desktopUpdates) check(ctx context.Context, mode updateAction, expected string) (string, bool, *updatefeed.RateLimitError) {
	feed, err := u.openFeed(ctx, u.view.Role)
	if err != nil {
		var limited *updatefeed.RateLimitError
		errors.As(err, &limited)
		return err.Error(), false, limited
	}
	defer feed.Close()
	if expected != "" && feed.Version != expected {
		return "可用版本已变更，请重新检查更新。", false, nil
	}
	code := u.execute(ctx, feed.URL, probeUpdate)
	if code == 0 && ctx.Err() == nil {
		if mode == probeUpdate {
			if !newerRelease(feed.Version, Version) {
				return fmt.Sprintf("已检查 GitHub 发布的 v%s，当前没有更新的兼容版本。", feed.Version), false, nil
			}
			u.mu.Lock()
			u.view.Candidate = feed.Version
			u.mu.Unlock()
			return fmt.Sprintf("有可用更新 v%s。", feed.Version), false, nil
		}
		code = u.execute(ctx, feed.URL, mode)
		if code == 0 {
			u.mu.Lock()
			u.view.Target = feed.Version
			u.mu.Unlock()
			return "新版已准备好，正在检查设备状态。", true, nil
		}
	}
	if limited := feed.RateLimit(); limited != nil {
		return limited.Error(), false, limited
	}
	// These results require user action even when automatic checks are on.
	if (code == 2 || code == 3 || code == 6 || code == 8) && ctx.Err() == nil {
		u.mu.Lock()
		u.view.Target = feed.Version
		if (code == 3 || code == 6) && newerRelease(feed.Version, Version) {
			u.view.Candidate = feed.Version
		}
		u.mu.Unlock()
	}
	switch code {
	case 4:
		return fmt.Sprintf("已检查 GitHub 发布的 v%s，当前没有更新的兼容版本。", feed.Version), false, nil
	case 3, 6:
		return "macOS 需要你的确认。点「立即检查更新」，按系统提示继续。", false, nil
	case 5:
		return "已取消系统授权，稍后可再检查。", false, nil
	case 8:
		return "当前账号无法替换这个 App。请让管理员授权，或通过公司软件渠道升级。", false, nil
	case 9:
		return "无法确认正在运行的应用。请从访达的「应用程序」打开余力，再检查更新。", false, nil
	case 2:
		return "发现需要手动升级的主版本，请查看发布页。", false, nil
	default:
		return "暂时无法验证或下载 SpareMill 更新。请检查网络或前往 GitHub 发布页。", false, nil
	}
}

func (u *desktopUpdates) setAutomatic(enabled bool) error {
	u.mu.Lock()
	if err := store.Save(u.prefsPath, updatePreferences{Automatic: enabled, updateBackoff: u.backoff}); err != nil {
		u.mu.Unlock()
		return err
	}
	u.view.Automatic = enabled
	if !enabled && u.view.Staged && !u.committed {
		u.postponeLocked(true)
	}
	if !enabled && u.cancelCheck != nil {
		u.cancelCheck()
	}
	if enabled {
		// Explicit opt-in checks immediately, without requesting authorization.
		u.startLocked(false)
	} else {
		u.scheduleLocked(0)
	}
	u.mu.Unlock()
	return nil
}

func (u *desktopUpdates) nativeView(lang string) map[string]any {
	v := u.snapshot()
	if v.Candidate != "" && v.Target == v.Candidate && !v.Staged && !v.Busy && !v.RateLimited {
		v.Message = fmt.Sprintf("安装 v%s 需要 macOS 授权。点「空闲时安装」并按系统提示确认。", v.Candidate)
	}
	if lang == "en" {
		v.Message = EnglishMessage(v.Message)
	}
	return map[string]any{
		"available": v.Available, "automatic": v.Automatic, "busy": v.Busy,
		"staged": v.Staged, "postponed": v.Postponed, "target": v.Target, "candidate": v.Candidate,
		"message": v.Message, "last_check": v.LastCheck, "next_check": v.NextCheck,
		"rate_limited": v.RateLimited, "version": v.Version, "role": v.Role,
	}
}

func (u *desktopUpdates) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method == "POST" && r.URL.Path == "/updates" && u.execute != nil && u.openFeed != nil {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "无法读取更新偏好", 400)
			return
		}
		switch r.PostForm.Get("action") {
		case "check":
			u.start(true)
		case "later", "resume":
			if err := u.postpone(r.PostForm.Get("action") == "later"); err != nil {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
		case "enable", "disable":
			if err := u.setAutomatic(r.PostForm.Get("action") == "enable"); err != nil {
				http.Error(w, "未能保存更新偏好，请检查数据目录权限。", 500)
				return
			}
		default:
			http.Error(w, "未知的更新操作", 400)
			return
		}
		http.Redirect(w, r, "/updates", http.StatusSeeOther)
		return
	}
	if r.Method != "GET" {
		w.WriteHeader(405)
		return
	}
	if r.URL.Path == "/updates.js" {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		_, _ = w.Write([]byte(updatesJS))
		return
	}
	v := u.snapshot()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	page := "page"
	if r.URL.Path == "/updates/status" {
		page = "update-status"
	}
	_ = updatesPage.ExecuteTemplate(w, page, v)
}
