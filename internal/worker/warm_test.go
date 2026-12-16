package worker

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
)

type warmClient struct {
	slotClient
	cpu, memory int
}

func (c *warmClient) Claim(_ context.Context, cpu, memory int, arch string) (*protocol.Lease, error) {
	c.cpu, c.memory = cpu, memory
	lease := warmSpec(arch)
	lease.ID, lease.JITConfig = "assigned", "one-use"
	return &lease, nil
}

// This simulated host has room for precisely two warm guests, including
// hypervisor overhead. Do not depend on the CI machine's real free memory.
func warmSlots(t *testing.T, r *Resources) (*slotSet, *warmClient) {
	t.Helper()
	m := imageDaemon(t)
	c := &warmClient{}
	p := &slotSet{
		cfg:    Config{StateDir: m.dir, Resources: func() Resources { return *r }},
		client: c, bin: m.bin, arch: "arm64", report: func(Status) {},
		check: func(context.Context, Resources, int) Status { return Status{} },
		capacity: func() (int, int, int, error) {
			memory := 2 * (WarmMemoryMiB + 512)
			return 2 * WarmCPUs, memory, memory, nil
		},
	}
	t.Cleanup(p.builders.Wait)
	return p, c
}

func awaitWarmSlot(t *testing.T, p *slotSet, n int) *intent {
	t.Helper()
	p.builders.Wait()
	if err := p.manageWarm(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	w := p.warmAt(n)
	if w == nil || !w.ready || w.guest == nil || w.guest.Lease != "" {
		t.Fatalf("slot %d failed to warm: %+v, %q", n, p.occupancy(-1), p.warmError)
	}
	return w.guest
}

func TestWarmPoolSharesBudgetWithJobs(t *testing.T) {
	ctx := context.Background()
	r := Resources{MaxRunners: 3}
	p, _ := warmSlots(t, &r)
	p.startWarm(ctx, 0)
	if p.occupancy(-1).ActiveVMs != 0 || hasImage(p.cfg.StateDir) {
		t.Fatal("pool must default to disabled")
	}

	r.WarmPool = 2
	busy := warmSpec(p.arch)
	busy.ID = "busy"
	p.reserve(0, &busy)
	p.startWarm(ctx, 1)
	building := p.occupancy(-1)
	if building.ActiveVMs != 2 || building.WarmVMs != 1 || building.WarmReady != 0 || building.AllocatedCPUs != 2*WarmCPUs || building.AllocatedMemoryMiB != 2*WarmMemoryMiB || building.ForClaim() != building {
		t.Fatalf("builder not fully reserved: %+v", building)
	}
	awaitWarmSlot(t, p, 1)
	ready := p.occupancy(-1)
	if ready.WarmReady != 1 || ready.ActiveVMs != 2 || ready.RunningCount != 0 || ready.ForClaim() != p.occupancy(1) {
		t.Fatalf("only the ready guest may be reclaimed: %+v", ready)
	}
	p.startWarm(ctx, 2)
	if p.warmAt(2) != nil || p.warmError != "capacity" {
		t.Fatal("started a third guest without enough shared capacity")
	}
	r.ReserveMemoryMiB++ // Even one MiB of overhead must fit.
	if err := p.manageWarm(ctx, false); err != nil {
		t.Fatal(err)
	}
	if left := p.occupancy(-1); left.ActiveVMs != 1 || left.WarmVMs != 0 || left.AllocatedCPUs != busy.CPUs || hasJournal(p.instance(1).dir) {
		t.Fatalf("reduced memory should evict only idle guests: %+v", left)
	}
	r.ReserveMemoryMiB = 0
	r.ReserveCPUs++
	p.startWarm(ctx, 1)
	if p.warmAt(1) != nil {
		t.Fatal("CPU reserve bypassed")
	}
}

func TestWarmPoolHandoff(t *testing.T) {
	for _, mismatch := range []bool{false, true} {
		title := "reuse"
		if mismatch {
			title = "different size"
		}
		t.Run(title, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			r := Resources{MaxRunners: 1, WarmPool: 1, ReserveCPUs: WarmCPUs, ReserveMemoryMiB: WarmMemoryMiB + 512}
			p, c := warmSlots(t, &r)
			p.startWarm(ctx, 0)
			i := awaitWarmSlot(t, p, 0)
			root := p.cfg.StateDir
			lease, err := p.claim(ctx, p.instance(0))
			if err != nil || lease == nil || c.cpu != WarmCPUs || c.memory != WarmMemoryMiB {
				t.Fatalf("full pool should offer exactly its reserved budget: %v, %d CPU / %d MiB", err, c.cpu, c.memory)
			}
			if mismatch {
				lease.CPUs--
			}
			n, err := p.assign(ctx, 1, lease)
			if err != nil || n != 0 {
				t.Fatalf("slot selection: %d %v", n, err)
			}
			if mismatch && hasJournal(root) {
				t.Fatal("incompatible VM retained despite full capacity")
			}
			p.reserve(n, lease)
			if used := p.occupancy(-1); used.ActiveVMs != 1 || used.WarmVMs != 0 || used.AllocatedCPUs != lease.CPUs || used.AllocatedMemoryMiB != lease.MemoryMiB || used.ForClaim() != used {
				t.Fatalf("reservation was double-counted or reclaimable after claim: %+v", used)
			}
			if err := p.execute(ctx, n, lease); err != nil {
				t.Fatal(err)
			}
			if p.occupancy(-1).ActiveVMs != 0 || hasJournal(root) || HasPendingReceipt(root) || !slices.Equal(c.finished, []string{lease.ID}) || !slices.Equal(c.deleted, c.finished) {
				t.Fatalf("incorrect completion or cleanup: %v %v", c.finished, c.deleted)
			}
			data, err := os.ReadFile(filepath.Join(root, "history"))
			if err != nil {
				t.Fatal(err)
			}
			clones := 1 // one warm guest, plus a new clone if a different size was requested
			if mismatch {
				clones++
			}
			handed, err := filepath.Glob(filepath.Join(root, "deleted-localci-*", "submitted"))
			if err != nil || len(handed) != 1 || (handed[0] == filepath.Join(root, "deleted-"+i.Name, "submitted")) == mismatch || strings.Count(string(data), "launch\n") != 1 || strings.Count(string(data), "clone\n") != clones {
				t.Fatalf("expected exactly one JIT on the correct guest: %v %v\n%s", handed, err, data)
			}
		})
	}
}

func TestWarmPoolRetirement(t *testing.T) {
	for _, mode := range []string{"disabled", "power", "expired", "pause", "recovery"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			r := Resources{WarmPool: 1}
			p, c := warmSlots(t, &r)
			p.startWarm(ctx, 0)
			i := awaitWarmSlot(t, p, 0)
			switch mode {
			case "disabled":
				r.WarmPool = 0
			case "power":
				p.check = func(context.Context, Resources, int) Status { return Status{State: "on_battery"} }
			case "expired":
				i.Created = time.Now().Add(-warmLifetime)
			case "pause":
				drain := make(chan struct{})
				p.cfg.Drain = drain
				close(drain)
			}
			if mode == "recovery" {
				if err := recoverSlots(ctx, p.cfg.StateDir, c, p.bin); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := p.manageWarm(ctx, p.stopping(ctx)); err != nil {
					t.Fatal(err)
				}
				if mode == "pause" {
					p.startWarm(ctx, 0)
				}
				if p.occupancy(-1).ActiveVMs != 0 {
					t.Fatal("guest remained allocated after retirement")
				}
			}
			if hasJournal(p.cfg.StateDir) || HasPendingReceipt(p.cfg.StateDir) || len(c.deleted)+len(c.finished) != 0 || !hasImage(p.cfg.StateDir) {
				t.Fatal("unassigned guest left state, emitted receipts or removed the stopped template")
			}
			if _, err := os.Stat(filepath.Join(p.cfg.StateDir, "deleted-"+i.Name)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWarmPoolRetriesFailedPurgeBeforeReuse(t *testing.T) {
	ctx := context.Background()
	p, _ := warmSlots(t, &Resources{WarmPool: 1})
	p.startWarm(ctx, 0)
	awaitWarmSlot(t, p, 0)
	fail := filepath.Join(p.cfg.StateDir, "fail-delete")
	if err := os.WriteFile(fail, nil, 0600); err != nil {
		t.Fatal(err)
	}
	lease := warmSpec(p.arch)
	lease.Docker = true
	if _, err := p.assign(ctx, 1, &lease); err == nil {
		t.Fatal("incompatible lease bypassed failed purge")
	}
	if s := p.occupancy(-1); s.ActiveVMs != 1 || s.WarmReady != 0 || s.ForClaim() != s || !hasJournal(p.cfg.StateDir) {
		t.Fatalf("unverified deletion released the reservation: %+v", s)
	}
	if err := os.Remove(fail); err != nil {
		t.Fatal(err)
	}
	if err := p.manageWarm(ctx, false); err != nil || p.occupancy(-1).ActiveVMs != 0 || hasJournal(p.cfg.StateDir) {
		t.Fatalf("slot remained blocked after successful retry: %v", err)
	}
}

func TestWarmPoolDisableDuringBuild(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	r := Resources{WarmPool: 2, MaxRunners: 2}
	p, c := warmSlots(t, &r)
	root := p.cfg.StateDir
	if err := os.WriteFile(filepath.Join(root, "hold-build"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	p.startWarm(ctx, 0)
	waitForSlots(t, func() bool {
		_, err := os.Stat(filepath.Join(root, "building"))
		return err == nil
	})
	m := p.instance(0)
	if m.checkIdle(ctx) == nil || m.checkInventory(ctx, p.owns) != nil {
		t.Fatal("a running template must consume a slot and block unrelated profiles")
	}
	p.startWarm(ctx, 1)
	if p.warmAt(1) != nil {
		t.Fatal("started a second template build")
	}
	r.WarmPool = 0
	if err := p.manageWarm(ctx, false); err != nil {
		t.Fatal(err)
	}
	if s := p.occupancy(-1); s.ActiveVMs != 1 || s.WarmReady != 0 || s.ForClaim() != s {
		t.Fatalf("incomplete teardown released resources: %+v", s)
	}
	p.builders.Wait()
	if err := p.manageWarm(ctx, false); err != nil {
		t.Fatal(err)
	}
	if p.occupancy(-1).ActiveVMs != 0 || m.checkIdle(ctx) != nil || hasImage(root) || hasJournal(root) || len(c.finished)+len(c.deleted) != 0 || HasPendingReceipt(root) {
		t.Fatal("interrupted image build left an active VM, journal or receipt")
	}
}

func TestWarmPoolRejectsRebootedGuest(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	p, c := warmSlots(t, &Resources{WarmPool: 1})
	p.startWarm(ctx, 0)
	i := awaitWarmSlot(t, p, 0)
	root := p.cfg.StateDir
	// A reboot preserves the disk marker, but removes the volatile boot proof.
	if err := os.Remove(filepath.Join(root, i.Name, "warm")); err != nil {
		t.Fatal(err)
	}
	lease := warmSpec(p.arch)
	lease.ID, lease.JITConfig = "lease", "one-use"
	p.reserve(0, &lease)
	if p.execute(ctx, 0, &lease) == nil {
		t.Fatal("rebooted guest accepted a JIT")
	}
	if _, err := os.Stat(filepath.Join(root, "deleted-"+i.Name, "submitted")); !os.IsNotExist(err) {
		t.Fatal("unverified guest received credentials")
	}
	if hasJournal(root) || HasPendingReceipt(root) || p.instance(0).checkIdle(ctx) != nil || !slices.Equal(c.finished, []string{lease.ID}) {
		t.Fatal("invalid guest not retired and lease released")
	}
}

func TestWarmPoolDrainFreesIdleBeforeLongJobFinishes(t *testing.T) {
	p, _ := warmSlots(t, &Resources{WarmPool: 1, MaxRunners: 2})
	p.startWarm(context.Background(), 0)
	awaitWarmSlot(t, p, 0)
	lease := warmSpec(p.arch)
	lease.ID = "long-job"
	p.reserve(1, &lease)
	p.tasks.Add(1)
	released := false
	defer func() {
		if !released {
			p.tasks.Done()
		}
	}()
	result := make(chan error, 1)
	go func() { result <- p.drainSlots() }()
	waitForSlots(t, func() bool { return p.occupancy(-1).WarmVMs == 0 })
	if hasJournal(p.cfg.StateDir) || p.occupancy(-1).ActiveVMs != 1 {
		t.Fatal("idle guest was not retired independently")
	}
	select {
	case <-result:
		t.Fatal("drain returned while job was active")
	default:
	}
	released = true
	p.tasks.Done()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

func TestWarmPoolHandoffFailureKeepsReservationUntilPurge(t *testing.T) {
	p, c := warmSlots(t, &Resources{WarmPool: 1})
	ctx := context.Background()
	p.startWarm(ctx, 0)
	i := awaitWarmSlot(t, p, 0)
	root := p.cfg.StateDir
	if err := os.Remove(filepath.Join(root, i.Name, "warm")); err != nil {
		t.Fatal(err)
	}
	fail := filepath.Join(root, "fail-delete")
	if err := os.WriteFile(fail, nil, 0600); err != nil {
		t.Fatal(err)
	}
	lease := warmSpec(p.arch)
	lease.ID, lease.JITConfig = "reserved", "one-use"
	p.reserve(0, &lease)
	if p.execute(ctx, 0, &lease) == nil {
		t.Fatal("expected handoff failure")
	}
	if _, err := p.next(ctx); err == nil || p.occupancy(-1).ActiveVMs != 1 || len(c.finished) != 0 {
		t.Fatal("unconfirmed cleanup released slot or lease")
	}
	if err := os.Remove(fail); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := p.next(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if p.occupancy(-1).ActiveVMs != 0 || !slices.Equal(c.finished, []string{lease.ID}) {
		t.Fatal("unbound reservation not released exactly once")
	}
}

func TestWarmPoolBackoffUnderMemoryPressure(t *testing.T) {
	p, _ := warmSlots(t, &Resources{WarmPool: 1})
	ctx := context.Background()
	p.startWarm(ctx, 0)
	awaitWarmSlot(t, p, 0)
	capacity := p.capacity
	p.capacity = func() (int, int, int, error) { return 4, 16384, 3072, nil }
	if err := p.manageWarm(ctx, false); err != nil {
		t.Fatal(err)
	}
	p.capacity = capacity
	p.startWarm(ctx, 0)
	if p.warmAt(0) != nil || p.warmError != "capacity" {
		t.Fatal("reclaimed guest immediately rebuilt")
	}
	p.retryWarm = time.Now().Add(-time.Second)
	p.startWarm(ctx, 0)
	awaitWarmSlot(t, p, 0)
	if err := p.manageWarm(ctx, true); err != nil {
		t.Fatal(err)
	}
}
