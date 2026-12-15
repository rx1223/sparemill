// Package cli connects command-line operations to the same local application
// instance and state used by the browser panel.
package cli

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Keep paths below Darwin's sockaddr_un limit even for long user config paths.
func socketPath(role, dir string) (string, error) {
	if role != "coordinator" && role != "runner" {
		return "", errors.New("unknown application role")
	}
	full, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(full); err == nil {
		full = resolved
	}
	base := filepath.Join("/tmp", "local-ci-"+strconv.Itoa(os.Getuid()))
	if err := os.Mkdir(base, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	info, err := os.Lstat(base)
	if err != nil {
		return "", err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 || !ok || int(stat.Uid) != os.Getuid() {
		return "", fmt.Errorf("CLI socket directory must be owned by the current user with mode 0700: %s", base)
	}
	key := sha256.Sum256([]byte(full))
	return filepath.Join(base, fmt.Sprintf("%s-%x.sock", role, key[:12])), nil
}

// ManagementLimit allows a single 32 KiB PEM, including form or JSON
// escaping, on just the local endpoints that accept a key.
func ManagementLimit(path string) int64 {
	switch path {
	case "/cli/github-inspect", "/cli/github-import", "/cli/github-replace-key":
		return 64 << 10
	case "/github-inspect", "/github-import", "/github-replace-key":
		return 128 << 10
	default:
		return 16 << 10
	}
}

// Serve is called only after the application's fixed loopback port has been
// acquired. The caller owns this role, and may remove a stale socket after a crash.
func Serve(role, dir string, handler http.Handler, quit func()) (func(), error) {
	path, err := socketPath(role, dir)
	if err != nil {
		return nil, err
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("unexpected file at %s", path)
		}
		if err = os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err = os.Chmod(path, 0600); err != nil {
		listener.Close()
		return nil, err
	}
	local := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "local-ci" || !strings.HasPrefix(r.URL.Path, "/cli/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		limit := ManagementLimit(r.URL.Path)
		if r.URL.Path == "/cli/desktop" {
			limit = 2 << 20
		} // The local workflow advisor accepts pasted YAML.
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		if r.Method == "GET" && r.URL.Path == "/cli/ping" {
			io.WriteString(w, `{"ok":true}`)
			return
		}
		if r.Method == "POST" && r.URL.Path == "/cli/quit" {
			io.WriteString(w, `{"stopping":true}`)
			quit()
			return
		}
		handler.ServeHTTP(w, r)
	})
	srv := &http.Server{ConnContext: ContextWithDesktopPeer, Handler: local, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 85 * time.Second, IdleTimeout: 15 * time.Second}
	go func() { _ = srv.Serve(listener) }()
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			_ = srv.Close()
		}
	}, nil
}

// ConnectDesktop attaches the packaged macOS window to the same local service
// commands use, starting the backend if it is not already running.
func ConnectDesktop(ctx context.Context, role, dir string) (*http.Client, error) {
	return connect(ctx, role, dir, true)
}

func connect(ctx context.Context, role, dir string, auto bool) (*http.Client, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path, err := socketPath(role, dir)
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	client := &http.Client{Transport: tr, Timeout: 70 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ping := func() error {
		short, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
		defer cancel()
		req, _ := http.NewRequestWithContext(short, "GET", "http://local-ci/cli/ping", nil)
		resp, e := client.Do(req)
		if e != nil {
			return e
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return errors.New("本机 CLI 服务响应异常，请检查运行版本")
		}
		_, err := io.Copy(io.Discard, resp.Body)
		return err
	}
	probeErr := ping()
	if probeErr == nil {
		return client, nil
	}
	if !errors.Is(probeErr, os.ErrNotExist) && !errors.Is(probeErr, syscall.ECONNREFUSED) {
		client.CloseIdleConnections()
		return nil, fmt.Errorf("本机 CLI 连接失败：%w", probeErr)
	}
	if !auto {
		client.CloseIdleConnections()
		return nil, nil
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	child := exec.Command(executable, "--no-browser", "--data-dir", dir)
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	// The application normally prints a private browser login URL. Never inherit
	// command stdout/stderr or stdin from the calling agent for this child.
	if err = child.Start(); err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	tick := time.NewTicker(80 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			client.CloseIdleConnections()
			return nil, ctx.Err()
		case <-timer.C:
			client.CloseIdleConnections()
			return nil, errors.New("本地程序未就绪，请确认面板和 CLI 均为 v0.3 或更高版本，且使用同一数据目录")
		case <-done:
			if ping() == nil {
				return client, nil
			}
			// Another simultaneous invocation can win startup and still be booting.
			done = nil
		case <-tick.C:
			if ping() == nil {
				return client, nil
			}
		}
	}
}
