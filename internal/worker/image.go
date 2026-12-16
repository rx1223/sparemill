package worker

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

// One host-local template. Only a stopped, completed disk is reusable. The
// template never gets a GitHub identity, a lease, or a checkout. Rebuild
// periodically even when the runner version and provisioning scripts match.
var imageName = regexp.MustCompile(`^sparemill-base-[0-9a-f]{24}$`)

func imageDir(root string) string      { return filepath.Join(root, "warm-base") }
func hasImage(root string) bool        { return hasJournal(imageDir(root)) }
func (b multipass) imageReady() string { return filepath.Join(b.dir, "ready.json") }

func imageKey(i *intent, arch string, spec *protocol.Lease) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join([]string{
		i.Name, i.Marker, "24.04", arch, spec.RunnerVersion, spec.RunnerSHA256,
		fmt.Sprint(spec.CPUs), fmt.Sprint(spec.MemoryMiB),
		bootstrap, guestScripts, installImageTools, prepareClone,
	}, "\x00"))))
}

func (b multipass) stoppedTemplate(ctx context.Context, name string) (bool, error) {
	instances, err := b.instances(ctx)
	if err != nil {
		return false, err
	}
	for _, v := range instances {
		if v.Name == name {
			return strings.EqualFold(v.State, "stopped"), nil
		}
	}
	return false, nil
}

func (b multipass) imageRecord() (*intent, error) {
	var i intent
	if err := store.Load(b.journal(), &i); err != nil {
		return nil, err
	}
	if !imageName.MatchString(i.Name) || !vmMarker.MatchString(i.Marker) || i.Created.IsZero() || i.Lease != "" || i.RunnerExecuting || i.ParentMarker != "" {
		return nil, errors.New("基础镜像记录无效")
	}
	return &i, nil
}

// Recover only incomplete builds. A stopped, fully built template occupies
// disk but no CPU, RAM or VM slot between sharing sessions.
func recoverImage(ctx context.Context, root, bin string) error {
	if !hasImage(root) {
		return nil
	}
	b := multipass{bin: bin, dir: imageDir(root)}
	i, err := b.imageRecord()
	if err != nil {
		return err
	}
	var key string
	if !i.Launching && !i.Purging && store.Load(b.imageReady(), &key) == nil && sha256Hex.MatchString(key) {
		stopped, err := b.stoppedTemplate(ctx, i.Name)
		if err != nil || stopped {
			return err
		}
	}
	return purgeImage(ctx, root, bin)
}

// Call under the host lock with one reserved slot. A stopped instance must
// be started temporarily to prove ownership before removal.
func purgeImage(ctx context.Context, root, bin string) error {
	b := multipass{bin: bin, dir: imageDir(root)}
	if hasImage(root) {
		if _, err := b.imageRecord(); err != nil {
			return err
		}
		if _, err := b.cleanup(ctx); err != nil {
			return err
		}
	}
	if err := os.Remove(b.imageReady()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (b multipass) baseImage(ctx context.Context, root, arch string, spec *protocol.Lease) (*intent, error) {
	if err := recoverImage(ctx, root, b.bin); err != nil {
		return nil, err
	}
	if hasImage(root) {
		i, err := b.imageRecord()
		if err != nil {
			return nil, err
		}
		var key string
		if age := time.Since(i.Created); age >= 0 && age < 7*24*time.Hour && store.Load(b.imageReady(), &key) == nil && key == imageKey(i, arch, spec) {
			return i, nil
		}
		if err := purgeImage(ctx, root, b.bin); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(b.dir, 0700); err != nil {
		return nil, err
	}
	id, err := randomHex(12)
	if err != nil {
		return nil, err
	}
	marker, err := randomHex(16)
	if err != nil {
		return nil, err
	}
	i := &intent{Name: "sparemill-base-" + id, Marker: marker, Launching: true, Created: time.Now().UTC()}
	instances, err := b.instances(ctx)
	if err != nil {
		return nil, err
	}
	for _, v := range instances {
		if v.Name == i.Name {
			return nil, errors.New("基础镜像名称已被占用")
		}
	}
	if err := b.launch(ctx, i, spec); err != nil {
		return nil, err
	}
	if err := b.verify(ctx, i); err != nil {
		return nil, err
	}
	if err := b.guest(ctx, i.Name, bootstrap+guestScripts, nil, "sudo", "-n", "bash", "-s", "--", spec.RunnerVersion, arch, spec.RunnerSHA256); err != nil {
		return nil, fmt.Errorf("准备基础镜像中的 GitHub Actions Runner 失败: %w", err)
	}
	if err := b.guest(ctx, i.Name, installImageTools, nil, "sudo", "-n", "bash", "-s", "--", arch); err != nil {
		return nil, fmt.Errorf("预装 Node.js 和 pnpm 失败: %w", err)
	}
	if err := b.invoke(ctx, "", nil, "stop", i.Name); err != nil {
		return nil, fmt.Errorf("停止基础镜像失败: %w", err)
	}
	if stopped, err := b.stoppedTemplate(ctx, i.Name); err != nil {
		return nil, err
	} else if !stopped {
		return nil, errors.New("基础镜像仍在运行")
	}
	if err := store.Save(b.imageReady(), imageKey(i, arch, spec)); err != nil {
		return nil, err
	}
	return i, nil
}

// The dispatch loop reserves a full slot before calling this function. Only
// one VM runs at a time in that slot, even while refreshing the base image.
// Caller cleans up the destination journal on every error.
func (m multipass) fromImage(ctx context.Context, root string, i *intent, arch string, spec *protocol.Lease) error {
	if root == "" || i == nil || i.Lease != "" || !vmName.MatchString(i.Name) || !vmMarker.MatchString(i.Marker) || !i.Launching || i.Purging || i.RunnerExecuting || hasJournal(m.dir) ||
		spec == nil || spec.ID != "" || spec.JITConfig != "" || !warmMatch(spec, arch) {
		return errors.New("预热镜像参数无效")
	}
	if err := m.invoke(ctx, "", nil, "help", "clone"); err != nil {
		return errors.New("预热需要支持 clone 的 Multipass")
	}
	b := multipass{bin: m.bin, dir: imageDir(root)}
	base, err := b.baseImage(ctx, root, arch, spec)
	if err != nil {
		clean, stop := context.WithTimeout(context.Background(), 110*time.Second)
		defer stop()
		return errors.Join(err, recoverImage(clean, root, m.bin))
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// A crash during rotation can leave either the inherited or fresh marker
	// in the new disk. Persist both until a read proves rotation succeeded.
	i.ParentMarker = base.Marker
	i.Created = time.Now().UTC()
	if err := store.Save(m.journal(), i); err != nil {
		return err
	}
	if err := m.invoke(ctx, "", nil, "clone", base.Name, "--name", i.Name); err != nil {
		return fmt.Errorf("克隆基础镜像失败: %w", err)
	}
	if err := m.invoke(ctx, "", nil, "start", i.Name, "--timeout", "120"); err != nil {
		return fmt.Errorf("启动预热虚拟机失败: %w", err)
	}
	inherited := *i
	inherited.Marker, inherited.ParentMarker = base.Marker, ""
	if err := m.verify(ctx, &inherited); err != nil {
		return err
	}
	if err := m.guest(ctx, i.Name, prepareClone, nil, "sudo", "-n", "bash", "-s", "--", i.Marker); err != nil {
		var failure *exec.ExitError
		if errors.As(err, &failure) {
			// Keep all guest output private, including cloud-init logs.
			stages := map[int]string{
				41: "cloud-init 启动检查", 42: "克隆身份及空白环境核验",
				43: "所有权标记轮换", 44: "自动关机设置", 45: "网络隔离",
				46: "Node.js 检查", 47: "pnpm 检查", 48: "写入就绪标记",
			}
			if stage := stages[failure.ExitCode()]; stage != "" {
				return fmt.Errorf("预热虚拟机初始化失败（%s）: %w", stage, err)
			}
		}
		return fmt.Errorf("预热虚拟机初始化失败: %w", err)
	}
	i.ParentMarker, i.Launching = "", false
	if err := m.verify(ctx, i); err != nil {
		return err
	}
	return store.Save(m.journal(), i)
}
