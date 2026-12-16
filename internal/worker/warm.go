package worker

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

const (
	WarmCPUs      = protocol.DefaultCPUs
	WarmMemoryMiB = protocol.DefaultMemoryMiB
	warmLifetime  = 4 * time.Hour
)

// A template build, a clone in progress and a ready guest all own a real
// slot. The dispatcher is the only writer of warmSlot and of its lifecycle.
// A builder returns ownership to the dispatcher via its buffered channel.
type warmSlot struct {
	result chan warmResult
	guest  *intent
	ready  bool
	failed bool
	cancel context.CancelFunc
}
type warmResult struct {
	guest *intent
	err   error
}

func warmSpec(arch string) protocol.Lease {
	return protocol.Lease{CPUs: WarmCPUs, MemoryMiB: WarmMemoryMiB, RunnerVersion: protocol.RunnerVersion, RunnerSHA256: protocol.RunnerSHA256(arch)}
}

func warmMatch(l *protocol.Lease, arch string) bool {
	spec := warmSpec(arch)
	return imageCompatible(l, arch) && l.CPUs == spec.CPUs && l.MemoryMiB == spec.MemoryMiB
}

// For a single offer only, idle guests can be handed over or retired. No
// builder or working VM may be reclaimed. Remaining() for new VMs and the
// resource panel always uses the full occupancy.
func (s Status) ForClaim() Status {
	s.ActiveVMs -= s.WarmReady
	s.AllocatedCPUs -= s.WarmReady * WarmCPUs
	s.AllocatedMemoryMiB -= s.WarmReady * WarmMemoryMiB
	s.WarmVMs -= s.WarmReady
	s.WarmReady = 0
	return s
}

func (p *slotSet) setWarmError(code string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.warmError != code {
		p.warmError = code
		p.publishLocked()
	}
}

func (p *slotSet) signal() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *slotSet) warmAt(n int) *warmSlot {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.slots[n].warm
}

func (p *slotSet) startWarm(ctx context.Context, n int) {
	r := p.cfg.Resources()
	used := p.occupancy(-1)
	if r.WarmPool == 0 || used.WarmVMs >= r.WarmPool || used.WarmVMs != used.WarmReady || time.Now().Before(p.retryWarm) || p.stopping(ctx) {
		return
	}
	if n < 0 || !p.fitsWarm(ctx, r, used) {
		p.setWarmError("capacity")
		return
	}
	m := p.instance(n)
	if err := m.checkInventory(ctx, p.owns); err != nil || os.MkdirAll(m.dir, 0700) != nil || hasJournal(m.dir) || pendingReceipt(m.dir) || p.cfg.Resources() != r || p.stopping(ctx) {
		return
	}
	build, cancel := context.WithTimeout(ctx, 12*time.Minute)
	w := &warmSlot{result: make(chan warmResult, 1), cancel: cancel}
	p.mu.Lock()
	p.warmError = ""
	p.slots[n] = vmSlot{lease: "warm", warm: w, status: Status{AllocatedCPUs: WarmCPUs, AllocatedMemoryMiB: WarmMemoryMiB}}
	p.publishLocked()
	p.mu.Unlock()
	p.builders.Add(1)
	go func() {
		defer p.builders.Done()
		defer cancel()
		i, err := m.prepare(build, "")
		if err == nil {
			spec := warmSpec(p.arch)
			err = p.fromImage(build, n, i, &spec, nil)
		}
		w.result <- warmResult{i, err}
		p.signal()
	}()
}

func (p *slotSet) fitsWarm(ctx context.Context, r Resources, used Status) bool {
	logical, total, available, err := p.readCapacity()
	plan := p.cfg.Load.Plan(logical, total, available, r, used)
	// A completed template is already included in the volume's usage.
	disks := p.diskSlots(used.ActiveVMs)
	if !hasImage(p.cfg.StateDir) {
		disks = used.ActiveVMs + 1
	}
	return err == nil && plan.CPUs >= WarmCPUs && plan.MemoryMiB >= WarmMemoryMiB && p.check(ctx, r, disks).State == ""
}

// A purge must be confirmed before the reservation can be reused.
func (p *slotSet) retireWarm(n int) error {
	w := p.warmAt(n)
	if w == nil {
		return nil
	}
	if w.result != nil {
		w.cancel()
		return nil
	}
	p.mu.Lock()
	w.ready = false
	p.publishLocked()
	p.mu.Unlock()
	ctx, stop := context.WithTimeout(context.Background(), 120*time.Second)
	defer stop()
	if _, err := p.instance(n).cleanup(ctx); err != nil {
		return err
	}
	p.mu.Lock()
	needsRecovery := p.slots[n].baseRecovery
	p.mu.Unlock()
	if needsRecovery {
		if err := p.recoverBase(ctx); err != nil {
			return err
		}
	}
	p.mu.Lock()
	p.slots[n] = vmSlot{}
	p.publishLocked()
	p.mu.Unlock()
	return nil
}

func (p *slotSet) manageWarm(ctx context.Context, stop bool) error {
	r := p.cfg.Resources()
	var failures error
	if stop || r.WarmPool == 0 {
		p.setWarmError("")
	}
	for n := range p.slots {
		w := p.warmAt(n)
		if w == nil {
			continue
		}
		if w.result != nil {
			select {
			case result := <-w.result:
				p.mu.Lock()
				w.result = nil
				w.guest = result.guest
				w.failed = result.err != nil
				w.ready = !w.failed
				if w.failed && !stop && r.WarmPool > 0 {
					p.warmError = "image"
					p.retryWarm = time.Now().Add(2 * time.Minute)
				}
				p.publishLocked()
				p.mu.Unlock()
			default:
			}
		}
		used := p.occupancy(n)
		retire := stop || w.failed || (w.result == nil && !w.ready) || used.WarmVMs >= r.WarmPool || (w.ready && time.Since(w.guest.Created) >= warmLifetime)
		if !retire && !p.fitsWarm(ctx, r, used) {
			// Avoid immediately rebuilding after memory or disk pressure
			// subsides solely because we released the guest.
			p.retryWarm = time.Now().Add(time.Minute)
			p.setWarmError("capacity")
			retire = true
		}
		if retire {
			failures = errors.Join(failures, p.retireWarm(n))
			if w.result != nil {
				break
			}
		}
	}
	return failures
}

func (p *slotSet) readySlot() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	for n, s := range p.slots {
		if s.warm != nil && s.warm.ready {
			return n
		}
	}
	return -1
}

// The claim was made against reclaimable capacity. Preserve a compatible
// guest in place. Retire others only when required for this specific job.
func (p *slotSet) assign(ctx context.Context, free int, l *protocol.Lease) (int, error) {
	n := p.readySlot()
	if n >= 0 && warmMatch(l, p.arch) {
		return n, nil
	}
	for n >= 0 {
		if free >= 0 {
			logical, total, available, err := p.readCapacity()
			plan := p.cfg.Load.Plan(logical, total, available, p.cfg.Resources(), p.occupancy(-1))
			if err == nil && plan.CPUs >= l.CPUs && plan.MemoryMiB >= l.MemoryMiB {
				break
			}
		}
		if err := p.retireWarm(n); err != nil {
			return -1, err
		}
		free = n
		n = p.readySlot()
	}
	if free < 0 {
		return -1, errors.New("当前没有可用的虚拟机位置")
	}
	return free, os.MkdirAll(p.instance(free).dir, 0700)
}

// Verify the original boot and isolation rules before attaching a JIT. A
// stopped / rebooted guest may have lost its firewall and must be rejected.
func (m multipass) bindWarm(ctx context.Context, i *intent, id string) error {
	var journal intent
	if store.Load(m.journal(), &journal) != nil || !vmName.MatchString(i.Name) || !vmMarker.MatchString(i.Marker) || i.Name != journal.Name || i.Marker != journal.Marker || journal.Lease != "" || journal.Launching || journal.Purging || journal.RunnerExecuting || journal.ParentMarker != "" || time.Since(i.Created) >= warmLifetime {
		return errors.New("临时虚拟机记录不匹配")
	}
	if err := m.verify(ctx, i); err != nil {
		return err
	}
	if err := m.guest(ctx, i.Name, checkReadyGuest, nil, "sudo", "-n", "bash", "-s", "--", i.Marker); err != nil {
		return errors.New("临时虚拟机已失效，请等待自动重建")
	}
	i.Lease = id
	return store.Save(m.journal(), i)
}

const checkReadyGuest = `set -eu
test "$(cat /run/sparemill-warm)" = "$1"
test ! -e /opt/actions-runner/.runner
test ! -e /opt/actions-runner/.credentials
test ! -e /opt/actions-runner/_work
uid=$(id -u ci)
iptables -C OUTPUT -m owner --uid-owner "$uid" -j LOCALCI_OUT
ip6tables -C OUTPUT -m owner --uid-owner "$uid" -j LOCALCI_OUT
rm /run/sparemill-warm
shutdown -c
shutdown -P +370
`
