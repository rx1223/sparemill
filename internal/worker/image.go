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
	"strconv"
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
		"shared-base-v2", fmt.Sprint(baseCPUs), fmt.Sprint(baseMemoryMiB),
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

const (
	baseCPUs      = 1
	baseMemoryMiB = 1024
)

var errImageUnavailable = errors.New("当前无法使用基础镜像")

func imageCompatible(l *protocol.Lease, arch string) bool {
	return l != nil && !l.Docker && l.CPUs >= baseCPUs && l.MemoryMiB >= baseMemoryMiB && l.RunnerVersion == protocol.RunnerVersion && l.RunnerSHA256 != "" && l.RunnerSHA256 == protocol.RunnerSHA256(arch)
}

// Only the pinned platform and runner build determine the template. Keep
// the builder small enough to fit in every eligible job's reservation, even
// if the first request is much larger than a subsequent request.
func (b multipass) baseImage(ctx context.Context, root, arch string, canBuild func() bool) (*intent, error) {
	spec := &protocol.Lease{CPUs: baseCPUs, MemoryMiB: baseMemoryMiB, RunnerVersion: protocol.RunnerVersion, RunnerSHA256: protocol.RunnerSHA256(arch)}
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
	if !canBuild() {
		return nil, errImageUnavailable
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

// A cache miss may fall back to a fresh install only if no JIT was
// submitted and any partially configured clone was verifiably removed.
func (p *slotSet) onDemand(ctx context.Context, n int, lease *protocol.Lease, progress func(string)) (*intent, error) {
	if !imageCompatible(lease, p.arch) {
		return nil, nil
	}
	m := p.instance(n)
	i, err := m.prepare(ctx, "")
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	p.slots[n].prepared = i
	p.mu.Unlock()
	spec := warmSpec(p.arch)
	spec.CPUs, spec.MemoryMiB = lease.CPUs, lease.MemoryMiB
	err = p.fromImage(ctx, n, i, &spec, progress)
	if err == nil {
		return i, nil
	}
	if ctx.Err() != nil || !errors.Is(err, errImageUnavailable) {
		return nil, err
	}
	if hasJournal(m.dir) {
		if _, cleanupErr := m.cleanup(ctx); cleanupErr != nil {
			return nil, errors.Join(err, cleanupErr)
		}
	}
	return nil, nil
}

// The cache gate protects template replacement, recovery and copying. It is
// released before starting the clone so multiple jobs can boot concurrently.
// A cancelled request can leave the queue without waiting for another build.
func (p *slotSet) acquireImage(ctx context.Context) error {
	p.imageOnce.Do(func() { p.imageGate = make(chan struct{}, 1) })
	select {
	case p.imageGate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *slotSet) releaseImage() { <-p.imageGate }

func (p *slotSet) recoverBase(ctx context.Context) error {
	if err := p.acquireImage(ctx); err != nil {
		return err
	}
	defer p.releaseImage()
	return recoverImage(ctx, p.cfg.StateDir, p.bin)
}

// No job identity, token or checkout may ever reach the base, including
// during the first on-demand build. The guest journal is bound only after
// replacing the inherited marker and validating the new boot.
func (p *slotSet) fromImage(ctx context.Context, n int, i *intent, spec *protocol.Lease, progress func(string)) error {
	m := p.instance(n)
	if p.cfg.StateDir == "" || i == nil || i.Lease != "" || !vmName.MatchString(i.Name) || !vmMarker.MatchString(i.Marker) || !i.Launching || i.Purging || i.RunnerExecuting || hasJournal(m.dir) || !imageCompatible(spec, p.arch) || spec.ID != "" || spec.JITConfig != "" || spec.Repository != "" || spec.RunnerID != 0 {
		return errors.New("基础镜像参数无效")
	}
	if err := m.invoke(ctx, "", nil, "help", "clone"); err != nil {
		return errImageUnavailable
	}
	if err := p.copyImage(ctx, n, i, spec, progress); err != nil {
		return err
	}
	// Each clone is stopped at this point. Resize only the private copy.
	prefix := "local." + i.Name + "."
	for _, kv := range []string{"cpus=" + strconv.Itoa(spec.CPUs), "memory=" + strconv.Itoa(spec.MemoryMiB) + "M"} {
		if err := m.invoke(ctx, "", nil, "set", prefix+kv); err != nil {
			return fmt.Errorf("%w: 调整虚拟机规格失败", errImageUnavailable)
		}
	}
	return m.startClone(ctx, i, spec)
}

func (p *slotSet) copyImage(ctx context.Context, n int, i *intent, spec *protocol.Lease, progress func(string)) error {
	if err := p.acquireImage(ctx); err != nil {
		return err
	}
	defer p.releaseImage()
	if err := ctx.Err(); err != nil {
		return err
	}
	if block := p.launchBlock(ctx, n, spec); block.State != "" {
		return errImageUnavailable
	}
	m := p.instance(n)
	root := p.cfg.StateDir
	b := multipass{bin: p.bin, dir: imageDir(root)}
	p.mu.Lock()
	p.imageOwner = n + 1
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.imageOwner = 0
		p.buildingImage = false
		p.mu.Unlock()
	}()
	base, err := b.baseImage(ctx, root, p.arch, func() bool {
		p.mu.Lock()
		p.buildingImage = true
		p.mu.Unlock()
		if p.check(ctx, p.cfg.Resources(), p.occupancy(n).ActiveVMs+1).State != "" {
			return false
		}
		if progress != nil {
			progress("正在准备本机基础镜像")
		}
		return true
	})
	if err != nil {
		clean, stop := context.WithTimeout(context.Background(), 110*time.Second)
		defer stop()
		if cleanupErr := recoverImage(clean, root, p.bin); cleanupErr != nil {
			p.mu.Lock()
			p.slots[n].baseRecovery = true
			p.mu.Unlock()
			// An unconfirmed build must retain its reservation. Never
			// start a fallback VM until recovery is verified.
			return fmt.Errorf("基础镜像回收失败: %w", cleanupErr)
		}
		return fmt.Errorf("%w: %v", errImageUnavailable, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	p.mu.Lock()
	building := p.buildingImage
	p.buildingImage = false
	p.mu.Unlock()
	if building {
		if block := p.launchBlock(ctx, n, spec); block.State != "" {
			return errImageUnavailable
		}
	}
	if progress != nil {
		progress("正在从本机镜像创建一次性 VM")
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
	return nil
}

func (m multipass) startClone(ctx context.Context, i *intent, spec *protocol.Lease) error {
	if err := m.invoke(ctx, "", nil, "start", i.Name, "--timeout", "120"); err != nil {
		return fmt.Errorf("启动临时虚拟机失败: %w", err)
	}
	inherited := *i
	inherited.Marker, inherited.ParentMarker = i.ParentMarker, ""
	if err := m.verify(ctx, &inherited); err != nil {
		return err
	}
	if err := m.guest(ctx, i.Name, prepareClone, nil, "sudo", "-n", "bash", "-s", "--", strconv.Itoa(spec.CPUs), strconv.Itoa(spec.MemoryMiB), i.Marker); err != nil {
		var failure *exec.ExitError
		if errors.As(err, &failure) {
			// Keep all guest output private, including cloud-init logs.
			stages := map[int]string{
				41: "cloud-init 启动检查", 42: "克隆身份及空白环境核验",
				43: "所有权标记轮换", 44: "自动关机设置", 45: "网络隔离",
				46: "Node.js 检查", 47: "pnpm 检查", 48: "写入就绪标记",
			}
			if stage := stages[failure.ExitCode()]; stage != "" {
				return fmt.Errorf("临时虚拟机初始化失败（%s）: %w", stage, err)
			}
		}
		return fmt.Errorf("临时虚拟机初始化失败: %w", err)
	}
	i.ParentMarker, i.Launching = "", false
	if err := m.verify(ctx, i); err != nil {
		return err
	}
	return store.Save(m.journal(), i)
}
