// Package localui serves a device-local, authenticated browser panel.
package localui

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/rx1223/sparemill/internal/cli"
	"github.com/rx1223/sparemill/internal/store"
	"github.com/rx1223/sparemill/internal/updatefeed"
)

const Version = "0.19.0"

type Build func(context.Context, string) (http.Handler, func(), error)

func openBrowser(url string) {
	command := "xdg-open"
	if runtime.GOOS == "darwin" {
		command = "open"
	}
	cmd := exec.Command(command, url)
	if cmd.Start() == nil {
		go func() { _ = cmd.Wait() }()
	}
}

func proof(secret, nonce string) string {
	h := hmac.New(sha256.New, []byte(secret))
	h.Write([]byte(nonce))
	return hex.EncodeToString(h.Sum(nil))
}
func existing(addr, secret string) bool {
	nonce := store.Secret(16)
	client := http.Client{Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get("http://" + addr + "/instance?n=" + nonce)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 80))
	return err == nil && hmac.Equal([]byte(proof(secret, nonce)), b)
}
func Run(role, addr string, build Build) error {
	launch := flag.NewFlagSet(role, flag.ContinueOnError)
	launch.SetOutput(io.Discard)
	desktopBridge := launch.Bool("desktop-bridge", false, "macOS desktop transport")
	noBrowser := launch.Bool("no-browser", false, "前台运行服务")
	version := launch.Bool("version", false, "显示版本")
	dataDir := launch.String("data-dir", "", "本地状态目录")
	jsonMode := launch.Bool("json", false, "输出 JSON")
	args := os.Args[1:]
	wantsJSON := slices.Contains(args, "--json")
	parseErr := launch.Parse(args)
	if parseErr == nil && *version {
		if wantsJSON {
			return cli.WriteResult(os.Stdout, map[string]any{"version": Version}, true, nil)
		}
		fmt.Println(Version)
		return nil
	}
	root, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	// Keep the original state directory so upgrades reuse pairing, leases and VM recovery journals.
	dir := filepath.Join(root, "Local CI", role)
	if *dataDir != "" {
		dir = *dataDir
	}
	language, err := newLanguagePreference(dir)
	if err != nil {
		return err
	}
	var english func(string) string
	if language.current() == "en" {
		english = EnglishMessage
	}
	if parseErr != nil {
		if errors.Is(parseErr, flag.ErrHelp) {
			return cli.WriteResult(os.Stdout, map[string]any{"content": cli.Help(role, english != nil)}, wantsJSON, nil)
		}
		msg := "启动参数无效，请查看 --help"
		if english != nil {
			msg = english(msg)
		}
		return cli.WriteResult(os.Stdout, nil, wantsJSON, errors.New(msg))
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if launch.NArg() != 0 || *jsonMode {
		return cli.Run(ctx, role, dir, launch.Args(), *jsonMode, os.Stdin, os.Stdout, english)
	}
	if *desktopBridge {
		return runDesktopBridge(ctx, role, dir, os.Stdin, os.Stdout)
	}
	if bundle := bundledDesktop(role); bundle != "" && !*noBrowser {
		return openDesktop(bundle, *dataDir)
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	sessionPath := filepath.Join(dir, "panel.json")
	listener, err := net.Listen("tcp4", addr)
	var secret string
	if err != nil {
		if store.Load(sessionPath, &secret) != nil || secret == "" || !existing(addr, secret) {
			return fmt.Errorf("本地管理端口 %s 被占用: %w", addr, err)
		}
	} else {
		defer listener.Close()
		// Shutdown closes the browser listener before the worker finishes VM
		// cleanup. Keep ownership of this journal until all cleanup returns.
		// Leave the lock file in place so every launcher locks the same inode.
		lock, err := os.OpenFile(filepath.Join(dir, role+".lock"), os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return err
		}
		defer lock.Close()
		if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			if errors.Is(err, syscall.EWOULDBLOCK) {
				return errors.New("此数据目录的上一实例仍在运行或退出清理中，请稍后重试")
			}
			return err
		}
		secret = store.Secret(32)
		if err := store.Save(sessionPath, secret); err != nil {
			return err
		}
	}
	panelURL := "http://" + addr + "/open?key=" + secret
	if listener == nil {
		fmt.Println(panelURL)
		if !*noBrowser {
			openBrowser(panelURL)
		}
		return nil
	}
	resumeToken := os.Getenv(resumeEnvironment)
	_ = os.Unsetenv(resumeEnvironment)
	handler, cleanup, err := build(ctx, dir)
	if err != nil {
		return err
	}
	defer func() { cancel(); cleanup() }()
	resumeErr := resumeUpdatedRunner(handler, dir, role, bundledDesktop(role), resumeToken, Version, time.Now())
	var desktopPeer atomic.Pointer[net.UnixConn]
	updates := newDesktopUpdates(ctx, role, dir, updatefeed.Open, bundledSparkle(role, &desktopPeer))
	defer updates.close()
	if resumeErr != nil {
		updates.mu.Lock()
		updates.view.Message = "更新已安装，但未能恢复共享。请检查共享状态。"
		updates.mu.Unlock()
	}
	stopCLI, err := cli.Serve(role, dir, desktopCommands(handler, language, updates, &desktopPeer), cancel)
	if err != nil {
		return err
	}
	defer stopCLI()
	panel := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/updates", "/updates/status", "/updates.js":
			updates.serve(w, r)
		default:
			handler.ServeHTTP(w, r)
		}
	})
	srv := &http.Server{Handler: guard(role, addr, secret, cancel, language.panel(panel), language.current), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 90 * time.Second, IdleTimeout: 45 * time.Second}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(listener) }()
	fmt.Println(panelURL)
	if !*noBrowser {
		openBrowser(panelURL)
	}
	select {
	case err := <-done:
		cancel()
		return err
	case <-ctx.Done():
		shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		err := srv.Shutdown(shutdown)
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
func guard(role, addr, secret string, cancel func(), handler http.Handler, language func() string) http.Handler {
	cookieName := "localci_" + role
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/cli/") {
			http.NotFound(w, r)
			return
		}
		if r.Host != addr {
			http.Error(w, "Invalid host", 403)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Method == "GET" && r.URL.Path == "/instance" {
			n := r.URL.Query().Get("n")
			if len(n) != 22 {
				w.WriteHeader(400)
				return
			}
			fmt.Fprint(w, proof(secret, n))
			return
		}
		if r.Method == "GET" && r.URL.Path == "/open" && hmac.Equal([]byte(r.URL.Query().Get("key")), []byte(secret)) {
			http.SetCookie(w, &http.Cookie{Name: cookieName, Value: proof(secret, "session"), Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
			http.Redirect(w, r, menuDestination(r.URL.Query().Get("next")), http.StatusSeeOther)
			return
		}
		// These exact GET endpoints use separate short-lived, single-use
		// capabilities. The native browser has no panel cookie and GitHub's
		// cross-site callback cannot carry the Strict session cookie.
		if role == "coordinator" && r.Method == http.MethodGet && (r.URL.Path == "/github-app/start" || r.URL.Path == "/github-app/return") {
			handler.ServeHTTP(w, r)
			return
		}
		cookie, err := r.Cookie(cookieName)
		if err != nil || !hmac.Equal([]byte(cookie.Value), []byte(proof(secret, "session"))) {
			http.Error(w, localMessage(language(), "请重新打开余力应用以访问控制面板。", "Reopen SpareMill to access the control panel."), 403)
			return
		}
		// A native form inherits the document's referrer policy. Chrome sends
		// Origin: null on a same-origin POST under no-referrer. Keep that policy
		// for the secret-bearing /open redirect above, then allow only local
		// referrers on authenticated pages so the exact origin check still works.
		w.Header().Set("Referrer-Policy", "same-origin")
		if r.Method == http.MethodPost {
			if r.Header.Get("Origin") != "http://"+addr {
				http.Error(w, "Invalid origin", 403)
				return
			}
			limit := cli.ManagementLimit(r.URL.Path)
			switch r.URL.Path {
			case "/workflows/connect":
				limit = 1 << 20 // URL-encoded local YAML preview.
			case "/invite":
				limit = 64 << 10 // Up to 50 percent-encoded Unicode recipient labels.
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
			if r.URL.Path == "/quit" {
				fmt.Fprint(w, localMessage(language(), "余力正在退出，可以关闭此页面。", "SpareMill is quitting. You can close this page."))
				cancel()
				return
			}
		}
		handler.ServeHTTP(w, r)
	})
}

const layout = `{{define "page"}}<!doctype html><html lang="{{lang}}"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>{{title}} · {{brand}}</title><style>
*{box-sizing:border-box}html{color-scheme:light}body{margin:0;background:#f4f6f3;color:#18261f;font:16px/1.6 "Inter",-apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif}header{border-bottom:1px solid #d9e0d8;background:#fff}header>div,main{max-width:840px;margin:auto;padding:16px 24px}header>div{display:flex;gap:14px;align-items:center}.language-switch{margin-left:auto}.language-switch button{background:white;color:#185c42;border-color:#acb6ae;margin:0;padding:3px 10px}header strong{font-weight:750}header span{color:#496153;border-left:1px solid #d3dcd4;padding-left:14px}main{padding-top:32px;padding-bottom:64px}h1,h2,h3,p{margin:0 0 .65em}h1{font-size:34px;letter-spacing:-.035em}h2{font-size:21px}h3{font-size:17px}.card{margin:18px 0;padding:22px 24px;background:#fff;border:1px solid #d5dfd5;border-radius:12px}.row{display:flex;gap:16px;flex-wrap:wrap;align-items:end}.row>label{flex:1;min-width:150px}label{display:block;font-weight:600;margin:10px 0}input:not([type=checkbox]){display:block;width:100%;padding:10px 12px;margin-top:5px;border:1px solid #9baa9f;border-radius:7px;font:inherit}button{cursor:pointer;background:#185c42;color:#fff;border:1px solid #185c42;border-radius:7px;font:inherit;font-weight:600;padding:8px 16px;margin:5px 4px 0 0}button:focus-visible,input:focus-visible,a:focus-visible{outline:3px solid #32946c;outline-offset:2px}button.secondary{background:white;border-color:#acb6ae;color:#233c30}button:disabled{opacity:.55;cursor:default}.muted,small{color:#536358}.notice,.error{padding:10px 14px;background:#e3f1e7;border-radius:7px;margin:10px 0}.error{background:#f8e6db;color:#703410}.pill{display:inline-block;padding:2px 9px;border-radius:20px;background:#dcece0;color:#18442e}code,pre{font-family:ui-monospace,monospace;background:#eff3ee;border-radius:4px;overflow-wrap:anywhere}pre{padding:10px;white-space:pre-wrap}a{color:#13553c}form{margin:0}hr{border:0;border-top:1px solid #d8dfd8;margin:20px 0}
</style></head><body><header><div><strong>{{brand}}</strong><span>{{title}}</span><form method="post" action="/language" class="language-switch">{{if eq lang "en"}}<button type="submit" name="language" value="zh-CN" lang="zh-CN" aria-label="Switch to Chinese">中文</button>{{else}}<button type="submit" name="language" value="en" lang="en" aria-label="切换到英语">English</button>{{end}}</form></div></header><main>{{template "content" .}}</main></body></html>{{end}}`
