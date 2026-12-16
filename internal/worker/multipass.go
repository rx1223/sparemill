package worker

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

type multipass struct {
	bin string
	dir string
}

func binary() (string, error) {
	if path, err := exec.LookPath("multipass"); err == nil {
		return path, nil
	}
	// A GUI process may start with a shorter PATH than the user's shell.
	for _, path := range []string{"/usr/local/bin/multipass", "/snap/bin/multipass", "/Library/Application Support/com.canonical.multipass/bin/multipass"} {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 {
			return path, nil
		}
	}
	return "", errors.New("请先安装 Canonical Multipass，再启动共享")
}

// MultipassInstalled checks the CLI path without contacting the system service.
func MultipassInstalled() bool {
	_, err := binary()
	return err == nil
}

// CheckMultipass checks access to the local daemon as the current user.
func CheckMultipass(ctx context.Context) error {
	path, err := binary()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err = (multipass{bin: path}).instances(ctx)
	return err
}

func (m multipass) invoke(ctx context.Context, input string, output io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, m.bin, args...)
	cmd.Stdin = strings.NewReader(input)
	// Multipass's macOS SSH client can spin indefinitely when output is sent
	// to /dev/null. Non-file writers make os/exec create and drain real pipes.
	if output == nil {
		output = io.Discard
	}
	cmd.Stdout = output
	cmd.Stderr = io.Discard
	cmd.WaitDelay = 2 * time.Second
	// Multipass/guest diagnostics can contain workflow output or credentials.
	return cmd.Run()
}

type instance struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

var ErrMultipassAccessDenied = errors.New("当前账号无权使用 Multipass，请让管理员授权此账号，再重新检测")

func (m multipass) instances(ctx context.Context) ([]instance, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, m.bin, "list", "--format", "json")
	cmd.WaitDelay = 2 * time.Second
	raw, err := cmd.Output()
	if err != nil {
		// Output captures a bounded excerpt of stderr on exit failure. Only
		// classify known access errors here; never surface CLI output to IT.
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			detail := strings.ToLower(string(exit.Stderr))
			for _, hint := range []string{"permission denied", "not authenticated", "authenticate with", "multipass authenticate", "access denied"} {
				if strings.Contains(detail, hint) {
					return nil, ErrMultipassAccessDenied
				}
			}
		}
		return nil, errors.New("Multipass 服务暂不可用，请确认服务已启动且当前账号已获授权，再重新检测")
	}
	var result struct {
		List []instance `json:"list"`
	}
	if err := json.Unmarshal(raw, &result); err != nil || result.List == nil {
		return nil, errors.New("无法识别 Multipass 实例列表")
	}
	return result.List, nil
}

// A crashed app in another user account or configuration directory may have
// left a live guest without a journal accessible to this process.
func (m multipass) checkIdle(ctx context.Context) error {
	return m.checkInventory(ctx, nil)
}

// Concurrent dispatches may ignore only the verified local names of live
// siblings. Never infer ownership from the common VM prefix alone.
func (m multipass) checkInventory(ctx context.Context, owned func(string) bool) error {
	instances, err := m.instances(ctx)
	if err != nil {
		return err
	}
	for _, instance := range instances {
		runningBase := imageName.MatchString(instance.Name) && !strings.EqualFold(instance.State, "stopped")
		if (vmName.MatchString(instance.Name) || runningBase) && (owned == nil || !owned(instance.Name)) {
			return fmt.Errorf("本机仍有余力虚拟机 %s。请在原 Runner 配置中完成回收", instance.Name)
		}
	}
	return nil
}

// intent is persisted before launch. It deliberately contains no GitHub secrets.
type intent struct {
	Name            string
	Marker          string
	ParentMarker    string `json:",omitempty"`
	Lease           string
	Launching       bool
	Purging         bool // Only set after successfully verifying the existing VM's marker.
	RunnerExecuting bool // Saved across a host crash while the GitHub listener is running.
	Created         time.Time
}

var vmName = regexp.MustCompile(`^localci-[0-9a-f]{24}$`)
var vmMarker = regexp.MustCompile(`^[0-9a-f]{32}$`)

func randomHex(n int) (string, error) {
	raw := make([]byte, n)
	_, err := rand.Read(raw)
	return hex.EncodeToString(raw), err
}

func (m multipass) journal() string { return filepath.Join(m.dir, "active-vm.json") }

func (m multipass) prepare(ctx context.Context, leaseID string) (*intent, error) {
	if _, err := os.Lstat(m.journal()); !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("上一台 VM 的回收记录仍存在")
	}
	name, err := randomHex(12)
	if err != nil {
		return nil, err
	}
	marker, err := randomHex(16)
	if err != nil {
		return nil, err
	}
	i := intent{Name: "localci-" + name, Marker: marker, Lease: leaseID, Launching: true, Created: time.Now().UTC()}
	instances, err := m.instances(ctx)
	if err != nil {
		return nil, err
	}
	for _, existing := range instances {
		if existing.Name == i.Name {
			return nil, errors.New("Multipass 实例名称已占用")
		}
	}
	return &i, nil
}

func (m multipass) launch(ctx context.Context, i *intent, lease *protocol.Lease) error {
	// Persist intent immediately before the first command that can create a VM.
	if err := store.Save(m.journal(), i); err != nil {
		return err
	}
	// cloud-init is part of VM creation. A separate random marker allows recovery
	// to distinguish our machine from one that was recreated with the same name.
	config := "#cloud-config\nwrite_files:\n  - path: /etc/local-ci-owner\n    permissions: '0400'\n    content: '" + i.Marker + "'\nruncmd:\n  - [shutdown, -P, '+370']\n"
	if err := m.invoke(ctx, config, nil, "launch", "24.04", "--name", i.Name,
		"--cpus", strconv.Itoa(lease.CPUs), "--memory", strconv.Itoa(lease.MemoryMiB)+"M",
		"--disk", strconv.Itoa(guestDiskGiB)+"G", "--timeout", "600", "--cloud-init", "-"); err != nil {
		return fmt.Errorf("Ubuntu VM 启动失败，请检查磁盘空间、网络和虚拟化支持: %w", err)
	}
	i.Launching = false
	return store.Save(m.journal(), i)
}

func (m multipass) guest(ctx context.Context, name, stdin string, output io.Writer, args ...string) error {
	return m.invoke(ctx, stdin, output, append([]string{"exec", name, "--working-directory", "/", "--"}, args...)...)
}

func (m multipass) verify(ctx context.Context, i *intent) error {
	// A newly reachable guest can briefly return Multipass's SSH failure code.
	// Only repeat this read. A failed bootstrap or listener might have already run.
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for attempt := 1; ; attempt++ {
		var marker bytes.Buffer
		err := m.guest(ctx, i.Name, "", &marker, "sudo", "-n", "cat", "/etc/local-ci-owner")
		if err == nil {
			value := strings.TrimSpace(marker.String())
			cloning := i.Launching && i.Lease == "" && vmMarker.MatchString(i.ParentMarker)
			if value != i.Marker && !(cloning && value == i.ParentMarker) {
				return fmt.Errorf("VM %s 的所有权标记不匹配，请检查 Multipass 实例", i.Name)
			}
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var process *exec.ExitError
		if !errors.As(err, &process) || process.ExitCode() != 255 {
			return fmt.Errorf("等待 VM %s 的所有权标记: %w", i.Name, err)
		}
		if attempt == 3 {
			if runtime.GOOS == "darwin" {
				return fmt.Errorf("无法读取临时 VM %s 的所有权标记。请检查 Multipass 能否连接这台 VM。如果终端能连接，请查看「系统设置 → 隐私与安全性 → 本地网络」是否已允许余力共享端访问。", i.Name)
			}
			return fmt.Errorf("无法读取临时 VM %s 的所有权标记。请检查 Multipass 能否连接这台 VM。", i.Name)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt) * time.Second):
		}
	}
}

func (m multipass) isStopped(ctx context.Context, name string) bool {
	instances, err := m.instances(ctx)
	if err != nil {
		return false
	}
	for _, vm := range instances {
		if vm.Name == name {
			return strings.EqualFold(vm.State, "stopped") || strings.EqualFold(vm.State, "suspended")
		}
	}
	return false
}

var errListenerUnreachable = errors.New("无法确认临时 Runner 的执行状态")

// systemctl start waits for the oneshot to finish. When the connection that
// issued it breaks, read systemd's result from the same verified guest. A
// reachable, still executing service gets the entire remaining lease.
func (m multipass) waitForListener(ctx context.Context, i *intent, interval, grace time.Duration) error {
	deadline := time.Now().Add(grace)
	for {
		var state bytes.Buffer
		probe, cancel := context.WithTimeout(ctx, min(time.Until(deadline), 10*time.Second))
		err := m.guest(probe, i.Name, "", &state, "sudo", "-n", "bash", "/usr/local/lib/local-ci-control", "status")
		cancel()
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		marker, active, ok := strings.Cut(strings.TrimSpace(state.String()), "\n")
		if err == nil && ok && marker == i.Marker {
			switch active {
			case "active":
				return nil
			case "failed":
				return errors.New("临时 Runner 服务执行失败")
			case "activating":
				deadline = time.Now().Add(grace)
			}
		} else if m.isStopped(ctx, i.Name) {
			return errListenerUnreachable
		}
		if !time.Now().Before(deadline) {
			return errListenerUnreachable
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(min(interval, time.Until(deadline))):
		}
	}
}

// cleanup also settles intents that never created a VM. Only a verified VM
// followed by a purge and a successful absence check produces a deletion receipt.
func (m multipass) cleanup(ctx context.Context) (string, error) {
	if _, err := os.Stat(m.journal()); errors.Is(err, os.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	var i intent
	if err := store.Load(m.journal(), &i); err != nil {
		return "", err
	}
	base := filepath.Base(m.dir) == "warm-base" && i.Lease == "" && imageName.MatchString(i.Name)
	if (!vmName.MatchString(i.Name) && !base) || !vmMarker.MatchString(i.Marker) || i.Created.IsZero() {
		return "", errors.New("VM 回收记录无效，请检查 active-vm.json")
	}
	instances, err := m.instances(ctx)
	if err != nil {
		return "", err
	}
	found := false
	for _, instance := range instances {
		if instance.Name != i.Name {
			continue
		}
		found = true
		switch strings.ToLower(instance.State) {
		case "stopped", "suspended":
			if err := m.invoke(ctx, "", nil, "start", i.Name, "--timeout", "90"); err != nil {
				return "", fmt.Errorf("等待 %s 启动以确认所有权: %w", i.Name, err)
			}
		case "running":
		default:
			return "", fmt.Errorf("等待 Multipass 实例 %s（%s）可接受核验", i.Name, instance.State)
		}
		if err := m.verify(ctx, &i); err != nil {
			return "", err
		}
		i.Purging = true
		if err := store.Save(m.journal(), &i); err != nil {
			return "", err
		}
		if err := m.invoke(ctx, "", nil, "delete", "--purge", i.Name); err != nil {
			return "", fmt.Errorf("删除 VM %s 失败: %w", i.Name, err)
		}
		remaining, err := m.instances(ctx)
		if err != nil {
			return "", err
		}
		for _, v := range remaining {
			if v.Name == i.Name {
				return "", fmt.Errorf("等待 Multipass 确认已删除 %s", i.Name)
			}
		}
		break
	}
	if !found && !i.Purging && i.Launching && time.Since(i.Created) < 15*time.Minute {
		// Multipass can continue a timed-out launch in its daemon. Keep the
		// journal during the launch window and retry before taking new work.
		return "", fmt.Errorf("正在确认中断的 Multipass 启动请求 %s", i.Name)
	}
	if i.Purging && i.Lease != "" {
		// Persist the receipt separately: a network outage after the purge must
		// not lose the only evidence, nor should a restart recreate the VM.
		if i.RunnerExecuting {
			if err := store.Save(interruptionPath(m.dir), i.Lease); err != nil {
				return "", err
			}
		}
		if err := store.Save(receiptPath(m.dir), i.Lease); err != nil {
			return "", err
		}
	}
	if err := os.Remove(m.journal()); err != nil {
		return "", err
	}
	return i.Lease, nil
}
