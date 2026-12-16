package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

// The first slot keeps the original journal path. Always recover all possible
// slots, even when a user lowered the limit before a host restart.
func slotDir(root string, n int) string {
	if n == 0 {
		return root
	}
	return filepath.Join(root, fmt.Sprintf("vm-slot-%d", n+1))
}

func hasJournal(dir string) bool {
	_, err := os.Lstat((multipass{dir: dir}).journal())
	return !errors.Is(err, os.ErrNotExist)
}

// HasVMJournal includes interrupted prewarming, which has no team or token.
func HasVMJournal(stateDir string) bool {
	if hasImage(stateDir) {
		return true
	}
	for n := range protocol.MaxSlots {
		if hasJournal(slotDir(stateDir, n)) {
			return true
		}
	}
	return false
}

// Recover needs no runtime on a fresh installation or to resend a receipt.
func Recover(ctx context.Context, stateDir string, c Client) error {
	if stateDir == "" {
		return errors.New("Runner 状态目录不能为空")
	}
	hasVM := HasVMJournal(stateDir)
	if !hasVM && !HasPendingReceipt(stateDir) {
		return nil
	}
	lock, err := hostLock()
	if err != nil {
		return err
	}
	defer lock.Close()
	path := ""
	if hasVM {
		path, err = binary()
		if err != nil {
			return err
		}
	}
	return recoverSlots(ctx, stateDir, c, path)
}

// Caller holds the process-wide host lock.
func recoverSlots(ctx context.Context, stateDir string, c Client, path string) error {
	var failures error
	if hasImage(stateDir) {
		failures = recoverImage(ctx, stateDir, path)
	}
	for n := range protocol.MaxSlots {
		m := multipass{path, slotDir(stateDir, n)}
		// A paused device keeps unacknowledged receipts for the next connection.
		cleanupErr, _ := reconcile(ctx, c, m, "")
		failures = errors.Join(failures, cleanupErr)
	}
	return failures
}

// Never overwrite a previous intent or a pending purge receipt. Distinguish
// an unreachable coordinator from a VM which could still be running.
func reconcile(ctx context.Context, c Client, m multipass, reserved string) (cleanupErr, reportErr error) {
	ctx, cancel := context.WithTimeout(ctx, 110*time.Second)
	defer cancel()
	id, err := m.cleanup(ctx)
	if err != nil {
		return err, nil
	}
	// A failed handoff can leave an unbound warm journal. Only finish
	// the pending reservation after its guest is confirmed absent.
	if id == "" {
		id = reserved
	}
	return nil, errors.Join(sendReceipt(ctx, c, m.dir), finish(ctx, c, id))
}

type slotCheck func(context.Context, Resources, int) Status

type vmSlot struct {
	warm         *warmSlot
	prepared     *intent
	pendingPurge bool
	baseRecovery bool
	lease        string
	status       Status
}

// Only the dispatch loop offers capacity and reserves slots. VM execution,
// renewals and cleanup are independent. A reservation includes pending launches
// and cleanup, so two teams never receive the same slice of host capacity.
type slotSet struct {
	cfg       Config
	client    Client
	bin, arch string
	check     slotCheck
	capacity  func() (int, int, int, error)
	report    func(Status)

	mu            sync.Mutex
	slots         [protocol.MaxSlots]vmSlot
	offer         Status
	wake          chan struct{}
	tasks         sync.WaitGroup
	builders      sync.WaitGroup
	warmError     string
	retryWarm     time.Time
	imageOnce     sync.Once
	imageGate     chan struct{}
	imageOwner    int // slot index + 1 while accessing the template, protected by mu
	buildingImage bool
}

func (p *slotSet) readCapacity() (int, int, int, error) {
	if p.capacity != nil {
		return p.capacity()
	}
	return Capacity()
}

func (p *slotSet) usageLocked(exclude int) Status {
	var total Status
	for n, s := range p.slots {
		if n == exclude || s.lease == "" {
			continue
		}
		a := s.status
		total.ActiveVMs++
		total.AllocatedCPUs += a.AllocatedCPUs
		total.AllocatedMemoryMiB += a.AllocatedMemoryMiB
		if s.warm != nil {
			total.WarmVMs++
			if s.warm.ready {
				total.WarmReady++
			}
			continue
		}
		if !a.RunnerStartedAt.IsZero() {
			total.RunningCount++
			if total.RunnerStartedAt.IsZero() || a.RunnerStartedAt.Before(total.RunnerStartedAt) {
				total.RunnerStartedAt = a.RunnerStartedAt
				total.State, total.Message = a.State, a.Message
			}
		} else if total.State == "" || total.State == "cleanup" {
			total.State, total.Message = a.State, a.Message
		}
	}
	return total
}

func (p *slotSet) publishLocked() {
	s := p.usageLocked(-1)
	if s.ActiveVMs == s.WarmVMs {
		s.State, s.Message = p.offer.State, p.offer.Message
	}
	s.WarmError = p.warmError
	s.OfferState = p.offer.State
	p.report(s)
}

func (p *slotSet) availability(status Status) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.offer = status
	p.publishLocked()
}

func (p *slotSet) occupancy(exclude int) Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.usageLocked(exclude)
}

func (p *slotSet) instance(n int) multipass {
	return multipass{p.bin, slotDir(p.cfg.StateDir, n)}
}

func (p *slotSet) owns(name string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for n, s := range p.slots {
		if s.lease == "" {
			continue
		}
		if p.imageOwner == n+1 && imageName.MatchString(name) {
			image, err := (multipass{bin: p.bin, dir: imageDir(p.cfg.StateDir)}).imageRecord()
			if err == nil && image.Name == name {
				return true
			}
		}
		var i intent
		if store.Load(p.instance(n).journal(), &i) == nil && i.Name == name && (i.Lease == s.lease || ((s.warm != nil || s.prepared != nil) && i.Lease == "")) && vmMarker.MatchString(i.Marker) {
			return true
		}
	}
	return false
}

func (p *slotSet) stopping(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return true
	case <-p.cfg.Drain:
		return true
	default:
		return false
	}
}

// Include the extra disk while a new template is growing. A stopped
// template's actual disk usage is already reflected by the filesystem.
func (p *slotSet) diskSlots(active int) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.buildingImage {
		return active + 1
	}
	return active
}

func loadWait() Status {
	return Status{State: protocol.WaitingForLoad, Message: "智能共享已暂停接单，负载恢复后会自动继续。"}
}

func (p *slotSet) claim(ctx context.Context, m multipass) (*protocol.Lease, error) {
	resources := p.cfg.Resources()
	used := p.occupancy(-1).ForClaim()
	logical, total, available, err := p.readCapacity()
	if err != nil {
		return nil, err
	}
	plan := p.cfg.Load.Plan(logical, total, available, resources, used)
	if plan.LoadBlocked() {
		p.availability(loadWait())
		return nil, nil
	}
	cpu, memory := plan.CPUs, plan.MemoryMiB
	if cpu < 1 || memory < 512 {
		p.availability(Status{State: "waiting_for_capacity", Message: "可共享资源不足，正在等待空闲容量"})
		return nil, nil
	}
	if err := m.checkInventory(ctx, p.owns); err != nil {
		return nil, err
	}
	if block := p.check(ctx, resources, p.diskSlots(used.ActiveVMs)); block.State != "" {
		p.availability(block)
		return nil, nil
	}
	if p.cfg.Resources() != resources || p.stopping(ctx) {
		return nil, nil
	}
	p.availability(Status{State: "waiting", Message: fmt.Sprintf("等待任务，可提供 %d 个逻辑 CPU 和 %d MiB 内存", cpu, memory)})
	claimCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	lease, err := p.client.Claim(claimCtx, cpu, memory, p.arch)
	cancel()
	if err != nil || lease == nil {
		return nil, err
	}
	reportProgress(ctx, p.client, lease.ID, protocol.Accepted)
	if err = validateLease(lease, cpu, memory); err != nil || p.stopping(ctx) {
		return nil, errors.Join(err, finish(context.Background(), p.client, lease.ID))
	}
	return lease, nil
}

func (p *slotSet) reserve(n int, lease *protocol.Lease) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.offer = Status{State: "connecting", Message: "正在按新设置检查接单条件"}
	var guest *intent
	if w := p.slots[n].warm; w != nil && w.ready {
		guest = w.guest
	}
	p.slots[n] = vmSlot{prepared: guest, lease: lease.ID, status: Status{State: "working", Message: "正在创建全新的 Ubuntu 24.04 VM", AllocatedCPUs: lease.CPUs, AllocatedMemoryMiB: lease.MemoryMiB}}
	p.publishLocked()
}

// Recheck policy after a slow renewal or waiting on another connection's
// template build. The job already owns slot n, so charge only its siblings.
func (p *slotSet) launchBlock(ctx context.Context, n int, lease *protocol.Lease) Status {
	resources := p.cfg.Resources()
	used := p.occupancy(n)
	block := p.check(ctx, resources, p.diskSlots(used.ActiveVMs))
	if block.State == "" {
		logical, total, available, err := p.readCapacity()
		plan := p.cfg.Load.Plan(logical, total, available, resources, used)
		if plan.LoadBlocked() {
			return loadWait()
		}
		if err != nil || lease.CPUs > plan.CPUs || lease.MemoryMiB > plan.MemoryMiB {
			block = Status{State: "waiting_for_capacity", Message: "当前可共享资源不足以启动这项任务，正在等待下一次接单。"}
		}
	}
	if resources != p.cfg.Resources() {
		block = Status{State: "connecting", Message: "正在按新设置检查接单条件"}
	}
	return block
}

func (p *slotSet) execute(ctx context.Context, n int, lease *protocol.Lease) error {
	update := func(s Status) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.slots[n].status = s
		p.publishLocked()
	}
	// The claim and first renewal can take seconds. Recheck the current
	// employee policy immediately before journaling and launching a guest.
	var block Status
	m := p.instance(n)
	p.mu.Lock()
	guest := p.slots[n].prepared
	p.mu.Unlock()
	err := runGuest(ctx, p.client, m, p.arch, lease, update, func(ctx context.Context) bool {
		block = p.launchBlock(ctx, n, lease)
		return block.State == "" && !p.stopping(ctx)
	}, func(ctx context.Context, progress func(string)) (*intent, error) {
		if guest != nil {
			if !warmMatch(lease, p.arch) {
				return nil, errors.New("预热虚拟机规格不匹配")
			}
			return guest, nil
		}
		return p.onDemand(ctx, n, lease, progress)
	})
	update(Status{State: "cleanup", Message: "正在回收临时 VM", AllocatedCPUs: lease.CPUs, AllocatedMemoryMiB: lease.MemoryMiB})
	cleanCtx, cancel := context.WithTimeout(context.Background(), 110*time.Second)
	defer cancel()
	_, cleanupErr := m.cleanup(cleanCtx)
	p.mu.Lock()
	pendingBase := p.slots[n].baseRecovery
	p.mu.Unlock()
	if cleanupErr != nil || pendingBase {
		err = errors.Join(err, cleanupErr)
	} else {
		err = errors.Join(err, sendReceipt(cleanCtx, p.client, m.dir), finish(cleanCtx, p.client, lease.ID))
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if cleanupErr != nil || pendingBase {
		p.slots[n].pendingPurge = true
	} else {
		p.slots[n] = vmSlot{}
	}
	p.offer = Status{State: "connecting", Message: "正在按新设置检查接单条件"}
	if err != nil {
		p.offer = Status{State: "error", Message: err.Error()}
	} else if block.State != "" {
		p.offer = block
	}
	p.publishLocked()
	return err
}

// The dispatcher is the only writer that can make a free slot busy. A slot
// finishing during this sweep wakes the loop for another pass.
func (p *slotSet) next(ctx context.Context) (int, error) {
	first := -1
	var failures error
	for n := range p.slots {
		p.mu.Lock()
		slot := p.slots[n]
		p.mu.Unlock()
		if slot.lease != "" && !slot.pendingPurge {
			continue
		}
		if slot.baseRecovery {
			if err := p.recoverBase(ctx); err != nil {
				failures = errors.Join(failures, err)
				continue
			}
		}
		m := p.instance(n)
		if slot.pendingPurge || hasJournal(m.dir) || pendingReceipt(m.dir) {
			cleanupErr, reportErr := reconcile(ctx, p.client, m, slot.lease)
			failures = errors.Join(failures, cleanupErr, reportErr)
			if cleanupErr != nil {
				continue
			}
			if slot.pendingPurge {
				p.mu.Lock()
				p.slots[n] = vmSlot{}
				p.publishLocked()
				p.mu.Unlock()
			}
		}
		if first < 0 {
			first = n
		}
	}
	return first, failures
}

// Stop speculative work before waiting for long jobs. Keep the host lock
// through both phases, including failed or interrupted VM cleanup.
func (p *slotSet) drainSlots() error {
	for n := range p.slots {
		if w := p.warmAt(n); w != nil && w.result != nil {
			w.cancel()
		}
	}
	p.builders.Wait()
	err := p.manageWarm(context.Background(), true)
	p.tasks.Wait()
	// Even an interrupted first build may still have a running template.
	for _, slot := range p.slots {
		if slot.baseRecovery {
			clean, cancel := context.WithTimeout(context.Background(), 110*time.Second)
			defer cancel()
			return errors.Join(err, p.recoverBase(clean))
		}
	}
	return err
}

func runSlots(ctx context.Context, cfg Config, c Client, path, arch string, report func(Status), check slotCheck) (runErr error) {
	p := slotSet{cfg: cfg, client: c, bin: path, arch: arch, report: report, check: check, wake: make(chan struct{}, 1)}
	defer func() {
		runErr = errors.Join(runErr, p.drainSlots())
		for n := range protocol.MaxSlots {
			if hasJournal(slotDir(cfg.StateDir, n)) {
				runErr = errors.New("上一台 VM 的回收记录仍存在")
				return
			}
		}
	}()
	for {
		if p.stopping(ctx) {
			return nil
		}
		err := p.manageWarm(ctx, false)
		free := -1
		if err == nil {
			free, err = p.next(ctx)
		}
		if err == nil && (free >= 0 || p.readySlot() >= 0) && p.occupancy(-1).ForClaim().ActiveVMs < cfg.Resources().Limit() {
			var lease *protocol.Lease
			lease, err = p.claim(ctx, p.instance(0))
			if lease != nil {
				var n int
				n, err = p.assign(ctx, free, lease)
				if err == nil {
					p.reserve(n, lease)
					p.tasks.Add(1)
					go func() {
						defer p.tasks.Done()
						if p.execute(ctx, n, lease) == nil {
							p.signal()
						}
					}()
					continue
				}
				err = errors.Join(err, finish(context.Background(), p.client, lease.ID))
			}
		}
		if err != nil {
			p.availability(Status{State: "error", Message: err.Error()})
		} else {
			p.startWarm(ctx, free)
		}
		delay := 12 * time.Second
		if err == nil && p.readySlot() >= 0 {
			delay = 2 * time.Second
		}
		select {
		case <-ctx.Done():
			return nil
		case <-cfg.Drain:
			return nil
		case <-cfg.ResourcesChanged:
		case <-p.wake:
		case <-time.After(delay):
		}
	}
}
