// Package worker runs ephemeral Ubuntu VMs on an employee device.
package worker

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

type Client interface {
	Claim(context.Context, int, int, string) (*protocol.Lease, error)
	Renew(context.Context, string) error
	Finish(context.Context, string) error
}

type Config struct {
	StateDir string
	Load     *LoadMonitor
	// Called with the host lock held and the local runtime verified, before accepting work.
	OnReady func() error
	// Read employee preferences at each new offer and again before a VM starts.
	Resources        func() Resources
	ResourcesChanged <-chan struct{}
	// Closing Drain allows all current leases to finish and stops further claims.
	Drain <-chan struct{}
}

type Status struct {
	State   string
	Message string
	// Extra capacity is offered only when OfferState is waiting.
	OfferState              string
	ActiveVMs, RunningCount int
	// WarmVMs includes image construction and idle machines.
	WarmVMs, WarmReady int
	WarmError          string
	// Local display only. Do not keep a copy of the lease or JIT credentials.
	AllocatedCPUs, AllocatedMemoryMiB int
	RunnerStartedAt                   time.Time
}

func GuestArch() (string, error) {
	switch runtime.GOARCH {
	case "amd64":
		return "x64", nil
	case "arm64":
		return "arm64", nil
	default:
		return "", errors.New("此版本需要 x86-64 或 ARM64 宿主机")
	}
}

func hostLock() (net.Listener, error) {
	// Binding is atomic across users/config directories and the kernel releases
	// it on exit or a crash. The socket serves no requests.
	lock, err := net.Listen("tcp4", "127.0.0.1:47683")
	if err != nil {
		return nil, fmt.Errorf("无法取得本机共享锁（回环端口 47683），请确认仅有一个 Runner 在运行: %w", err)
	}
	return lock, nil
}

func finish(ctx context.Context, c Client, id string) error {
	if id == "" || c == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	return c.Finish(ctx, id)
}

// Run checks capacity before each allocation. Cancel ctx to interrupt the
// active tasks; close cfg.Drain for a graceful stop after all active tasks.
func Run(ctx context.Context, cfg Config, c Client, report func(Status)) error {
	if report == nil {
		report = func(Status) {}
	}
	if c == nil || cfg.StateDir == "" || cfg.Resources == nil {
		return errors.New("Runner 配置无效")
	}
	initial := cfg.Resources()
	if initial.WarmPool < 0 || initial.WarmPool > initial.Limit() {
		return errors.New("预热虚拟机数量超出并发上限")
	}
	if initial.ReserveCPUs < 0 || initial.ReserveMemoryMiB < 0 {
		return errors.New("Runner 预留量不能为负值")
	}
	if initial.MaxRunners < 0 || initial.MaxRunners > protocol.MaxSlots {
		return errors.New("并发任务数须为 1 到 4 之间的整数")
	}
	arch, err := GuestArch()
	if err != nil {
		return err
	}
	lock, err := hostLock()
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := os.MkdirAll(cfg.StateDir, 0700); err != nil {
		return err
	}
	path, err := binary()
	if err != nil {
		return err
	}
	if err := CheckMultipass(ctx); err != nil {
		return err
	}
	if cfg.OnReady != nil {
		if err := cfg.OnReady(); err != nil {
			return err
		}
	}
	return runSlots(ctx, cfg, c, path, arch, report, slotAdmission)
}

var releaseVersion = regexp.MustCompile(`^[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,4}$`)
var sha256Hex = regexp.MustCompile(`^[a-fA-F0-9]{64}$`)

func validateLease(lease *protocol.Lease, cpus, memory int) error {
	if lease.CPUs < 1 || lease.CPUs > cpus || lease.MemoryMiB < 512 || lease.MemoryMiB > memory {
		return errors.New("任务所需资源超出当前可共享额度")
	}
	if lease.ID == "" || !releaseVersion.MatchString(lease.RunnerVersion) || !sha256Hex.MatchString(lease.RunnerSHA256) ||
		lease.JITConfig == "" || len(lease.JITConfig) > 1<<20 || strings.ContainsAny(lease.JITConfig, "\x00\r\n") {
		return errors.New("协调端提供的临时 Runner 配置无效")
	}
	return nil
}

func runLease(ctx context.Context, c Client, m multipass, arch string, lease *protocol.Lease, report func(Status), mayLaunch func(context.Context) bool) (leaseErr error) {
	return runGuest(ctx, c, m, arch, lease, report, mayLaunch, nil)
}

func runGuest(ctx context.Context, c Client, m multipass, arch string, lease *protocol.Lease, report func(Status), mayLaunch func(context.Context) bool, provision func(context.Context, func(string)) (*intent, error)) (leaseErr error) {
	ctx, timeout := context.WithTimeout(ctx, 6*time.Hour)
	defer timeout()
	ctx, cancel := context.WithCancelCause(ctx)
	done := make(chan struct{})
	// An initial renewal proves the lease is still live before any VM starts.
	renew := func(rctx context.Context) error { return c.Renew(rctx, lease.ID) }
	firstCtx, release := context.WithTimeout(ctx, 8*time.Second)
	err := renew(firstCtx)
	release()
	if err != nil {
		cancel(err)
		return err
	}
	go func() {
		defer close(done)
		if err := maintainLease(ctx, 12*time.Second, 48*time.Second, renew); err != nil {
			cancel(err)
		}
	}()
	defer func() {
		if cause := context.Cause(ctx); cause != nil {
			leaseErr = cause
		}
		cancel(nil)
		<-done
	}()
	if !mayLaunch(ctx) {
		return nil
	}
	activity := Status{State: "working", Message: "正在创建全新的 Ubuntu 24.04 VM", AllocatedCPUs: lease.CPUs, AllocatedMemoryMiB: lease.MemoryMiB}
	var i *intent
	if provision != nil {
		i, err = provision(ctx, func(stage string) { activity.Message = stage; report(activity) })
		if err != nil {
			return err
		}
		if i == nil && imageCompatible(lease, arch) {
			if !mayLaunch(ctx) {
				return nil
			}
			activity.Message = "正在创建全新的 Ubuntu 24.04 VM"
		}
	}
	if i != nil {
		if err := m.bindWarm(ctx, i, lease.ID); err != nil {
			return err
		}
		reportProgress(ctx, c, lease.ID, protocol.VMCreated)
	} else {
		i, err = m.prepare(ctx, lease.ID)
		if err != nil {
			return err
		}
		report(activity)
		if err = m.launch(ctx, i, lease); err != nil {
			return err
		}
		if err = m.verify(ctx, i); err != nil {
			return err
		}
		reportProgress(ctx, c, lease.ID, protocol.VMCreated)
		activity.Message = "正在安装并校验 GitHub Actions Runner"
		report(activity)
		if err = m.guest(ctx, i.Name, bootstrap+guestScripts, nil, "sudo", "-n", "bash", "-s", "--", lease.RunnerVersion, arch, lease.RunnerSHA256); err != nil {
			return fmt.Errorf("VM 初始化失败，请检查 Ubuntu 软件源及 GitHub 下载连接: %w", err)
		}
	}
	if lease.Docker {
		activity.Message = "正在临时 VM 中准备无根 Docker 和 Buildx"
		report(activity)
		if err = m.guest(ctx, i.Name, dockerBootstrap, nil, "sudo", "-n", "bash", "-s", "--", "docker"); err != nil {
			return fmt.Errorf("无根 Docker 初始化失败，请检查虚拟机的网络、磁盘空间和 Docker 软件源: %w", err)
		}
	}
	i.RunnerExecuting = true
	if err := store.Save(m.journal(), i); err != nil {
		return err
	}
	reportProgress(ctx, c, lease.ID, protocol.RunnerStarting)
	// submit waits for the lifetime of the one-use Runner. The timer
	// includes time waiting for GitHub, but excludes VM setup and cleanup.
	activity.RunnerStartedAt = time.Now()
	activity.Message = "从临时 Runner 启动时开始计时，包含等待 GitHub 分配的时间。"
	report(activity)
	err = m.guest(ctx, i.Name, lease.JITConfig+"\n", nil, "sudo", "-n", "bash", "/usr/local/lib/local-ci-control", "submit")
	if err != nil && ctx.Err() == nil {
		// The service may have started even when its acknowledgement was lost.
		// Only reconnect to observe it; never submit the single-use JIT twice.
		err = m.waitForListener(ctx, i, 3*time.Second, 2*time.Minute)
	}
	cause := context.Cause(ctx)
	hostInterrupted := errors.Is(cause, context.Canceled) || errors.Is(cause, errRenewalLost)
	if err != nil && (hostInterrupted || errors.Is(err, errListenerUnreachable)) {
		// Cleanup also retries this observation after a host crash or network loss.
		reportProgress(context.WithoutCancel(ctx), c, lease.ID, protocol.RunnerInterrupted)
	} else {
		i.RunnerExecuting = false
		if saveErr := store.Save(m.journal(), i); saveErr != nil {
			return saveErr
		}
	}
	if cause != nil {
		return cause
	}
	if err != nil {
		return fmt.Errorf("GitHub 临时 Runner 退出: %w", err)
	}
	return nil
}

var errRenewalLost = errors.New("协调端租约续期超时，正在回收 VM")

// Deadline remains tied to the last successful acknowledgement even if the
// coordinator returns transient errors. Revocation takes effect immediately.
func maintainLease(ctx context.Context, interval, grace time.Duration, renew func(context.Context) error) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	deadline := time.Now().Add(grace)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if !time.Now().Before(deadline) {
				return errRenewalLost
			}
			rctx, cancel := context.WithTimeout(ctx, min(8*time.Second, time.Until(deadline)))
			err := renew(rctx)
			cancel()
			if err == nil {
				deadline = time.Now().Add(grace)
				continue
			}
			var status interface{ StatusCode() int }
			if errors.As(err, &status) {
				switch status.StatusCode() {
				case 401, 403, 404, 409:
					return fmt.Errorf("协调端已拒绝租约，正在回收 VM: %w", err)
				}
			}
			if !time.Now().Before(deadline) {
				return errRenewalLost
			}
		}
	}
}
