package worker

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

func smartResources() Resources {
	return Resources{ReserveCPUs: 4, ReserveMemoryMiB: 32768, MaxRunners: 4, SmartSharing: true}
}

func TestSmartSharingBudget(t *testing.T) {
	cfg := smartResources()
	fixed := cfg
	fixed.SmartSharing = false
	used := Status{ActiveVMs: 1, AllocatedCPUs: 2, AllocatedMemoryMiB: 3072}
	now := time.Now()
	var m LoadMonitor
	if p := m.Plan(10, 65536, 65536, cfg, used); !p.LoadBlocked() || p.Sharing.Reason != "sampling" {
		t.Fatal(p)
	}
	// Advance simulated time. Reading status or polling for work doesn't
	// count as another sampling interval.
	at := func(tick int) time.Time { return now.Add(time.Duration(tick) * sampleEvery) }
	check := func(tick int, load hostLoad, active bool, available, cpu, mem int, reason string) {
		t.Helper()
		m.record(at(tick), 10, load, nil, active)
		p := m.state.plan(at(tick), 10, 65536, available, cfg, used)
		if p.CPUs != cpu || p.MemoryMiB != mem || p.Sharing.Reason != reason || p.Sharing.MaxCPUs != 6 || p.Sharing.MaxMemoryMiB != 32768 {
			t.Fatalf("tick %d expected %d/%d %s, got %+v", tick, cpu, mem, reason, p.Sharing)
		}
		t.Logf("t=%2ds   next offer %d vCPU %d MiB   %s", 3*tick, p.CPUs, p.MemoryMiB, reason)
	}
	quiet := hostLoad{CPUReady: true, CPU: 2.5, VMCPU: 2, VMResidentMiB: 2048}
	busy := hostLoad{CPUReady: true, CPU: 7.5, VMCPU: 2}
	full := hostLoad{CPUReady: true, CPU: 9.5}
	// Of the 3 GiB promised to the active VM, 2 GiB is already in use.
	check(0, quiet, false, 49152, 4, 28672, "")
	check(1, quiet, true, 49152, 3, 28672, "activity")
	check(2, quiet, false, 12288, 4, 8192, "memory")
	check(3, full, false, 49152, 4, 28672, "")
	check(4, busy, false, 49152, 1, 28672, "cpu")
	check(5, full, false, 49152, 1, 28672, "cpu")
	check(6, full, false, 49152, 0, 0, "cpu")
	check(7, quiet, false, 49152, 0, 0, "recovery")
	for i := 8; i < 12; i++ {
		check(i, quiet, false, 49152, 0, 0, "recovery")
	}
	check(12, quiet, false, 49152, 4, 28672, "")
	if p := m.state.plan(at(16), 10, 65536, 49152, cfg, used); !p.LoadBlocked() || p.Sharing.Reason != "unavailable" {
		t.Fatal("stale monitor admitted work")
	}
	if p := m.Plan(10, 65536, 49152, fixed, used); p.Sharing != nil || p.CPUs != 4 || p.MemoryMiB != 28672 {
		t.Fatal("fixed policy changed", p)
	}
}

func TestSmartSharingGates(t *testing.T) {
	now := time.Now()
	cfg := smartResources()
	for _, tc := range []struct {
		reason string
		load   hostLoad
		err    error
	}{
		{"memory", hostLoad{Pressure: 2}, nil},
		{"swap", hostLoad{SwapGrowthMiB: 128}, nil},
		{"thermal", hostLoad{Hot: true}, nil},
		{"sampling", hostLoad{}, nil},
		{"unavailable", hostLoad{}, errors.New("missing counters")},
		{"unavailable", hostLoad{CPUReady: true, CPU: math.NaN()}, nil},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			var m LoadMonitor
			m.record(now, 10, tc.load, tc.err, false)
			p := m.Plan(10, 65536, 60000, cfg, Status{})
			if !p.LoadBlocked() || p.Sharing.Reason != tc.reason || p.CPUs != 0 || p.MemoryMiB != 0 {
				t.Fatal(p)
			}
			if v := p.estimate(cfg, Status{}, 200*gib, true); v.Limit != "load" || v.Additional != 0 {
				t.Fatal(v)
			}
			if m.Plan(10, 65536, 60000, cfg, Status{ActiveVMs: 4}).LoadBlocked() {
				t.Fatal("parallel limit incorrectly reported as host load")
			}
			slots := slotSet{cfg: Config{Load: &m, Resources: func() Resources { return cfg }}, check: func(context.Context, Resources, int) Status { return Status{} }, capacity: func() (int, int, int, error) { return 10, 65536, 60000, nil }}
			if slots.fitsWarm(context.Background(), cfg, Status{}) {
				t.Fatal("prewarming despite pressure")
			}
			if s := slots.launchBlock(context.Background(), 0, testLease()); s.State != protocol.WaitingForLoad {
				t.Fatal("launch despite pressure", s)
			}
		})
	}
	var m LoadMonitor
	m.record(now, 10, hostLoad{CPUReady: true, Pressure: 1}, nil, false)
	if p := m.Plan(10, 65536, 60000, cfg, Status{}); p.CPUs != 6 || p.MemoryMiB != 15872 || p.Sharing.Reason != "memory" {
		t.Fatal(p)
	}
	// A new pressure signal during recovery restarts the entire quiet window.
	for i := 0; i < 9; i++ {
		v := hostLoad{CPUReady: true, Hot: i == 0, Pressure: 0}
		if i == 4 {
			v.SwapGrowthMiB = 150
		}
		m.record(now.Add(time.Duration(i)*sampleEvery), 10, v, nil, false)
		if !m.Plan(10, 65536, 60000, cfg, Status{}).LoadBlocked() {
			t.Fatalf("resumed early at sample %d", i)
		}
	}
}

type arrivingJobs struct {
	slotClient
	claimed, secondQueued atomic.Bool
	renewals              atomic.Int32
}

func (c *arrivingJobs) Renew(_ context.Context, id string) error {
	if id == "lease-1" {
		c.renewals.Add(1)
	}
	return nil
}

func (c *arrivingJobs) Claim(ctx context.Context, cpu, mem int, arch string) (*protocol.Lease, error) {
	if c.claimed.Swap(true) && !c.secondQueued.Load() {
		return nil, nil
	}
	return c.slotClient.Claim(ctx, cpu, mem, arch)
}

// Hold the first fake guest inside its job while the real worker dispatch
// loop receives high load, a quiet window, and a second offer. The simulated
// daemon implements the same ownership journal and purge checks as Multipass.
func TestSmartSharingRunningJobSurvives(t *testing.T) {
	logical, _, free, err := Capacity()
	if err != nil || logical < 3 || free < 5120 {
		t.Skip("simulation requires three cores and 5 GiB of host headroom")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	root, path := concurrentDaemon(t)
	client := &arrivingJobs{}
	var m LoadMonitor
	var current atomic.Value
	current.Store(Status{})
	changes := make(chan struct{}, 1)
	drain := make(chan struct{})
	cfg := Config{StateDir: root, Load: &m, Drain: drain, ResourcesChanged: changes, Resources: func() Resources {
		return Resources{ReserveCPUs: logical - 2, MaxRunners: 2, SmartSharing: true}
	}}
	now := time.Now()
	// Run with SPAREMILL_SMART_SMOKE=1 for a wall-clock exercise spanning
	// multiple real lease renewal intervals, without CPU or memory stress.
	realtime := os.Getenv("SPAREMILL_SMART_SMOKE") == "1"
	tick := func(i int, busy float64) {
		at := now.Add(time.Duration(i) * sampleEvery)
		if realtime {
			time.Sleep(sampleEvery)
			at = time.Now()
		}
		if m.record(at, logical, hostLoad{CPU: busy, CPUReady: true}, nil, false) {
			select {
			case changes <- struct{}{}:
			default:
			}
		}
	}
	// Only one job is queued on the initial idle host.
	m.record(now, logical, hostLoad{CPUReady: true}, nil, false)
	first := make(chan struct{})
	var started atomic.Bool
	done := make(chan error, 1)
	go func() {
		done <- runSlots(ctx, cfg, client, path, "arm64", func(s Status) {
			current.Store(s)
			if s.RunningCount == 1 && started.CompareAndSwap(false, true) {
				close(first)
			}
		}, func(context.Context, Resources, int) Status { return Status{} })
	}()
	select {
	case <-first:
	case <-time.After(10 * time.Second):
		t.Fatal("no first job")
	}
	s := current.Load().(Status)
	var initial intent
	if err := store.Load(filepath.Join(root, "active-vm.json"), &initial); err != nil || !initial.RunnerExecuting {
		t.Fatal("first guest did not start")
	}
	tick(1, float64(logical))
	tick(2, float64(logical))
	waitForSlots(t, func() bool { return current.Load().(Status).OfferState == protocol.WaitingForLoad })
	client.secondQueued.Store(true)
	// Force a dispatch while pressure persists, with another job waiting.
	select {
	case changes <- struct{}{}:
	default:
	}
	check := func() {
		t.Helper()
		state := current.Load().(Status)
		client.mu.Lock()
		defer client.mu.Unlock()
		if state.RunningCount != 1 || state.AllocatedCPUs != 1 || state.AllocatedMemoryMiB != 512 ||
			!state.RunnerStartedAt.Equal(s.RunnerStartedAt) || len(client.offers) != 1 || len(client.finished) > 0 || len(client.deleted) > 0 {
			t.Fatalf("job changed during pressure: %+v, offers %v, finished %v", state, client.offers, client.finished)
		}
	}
	check()
	t.Log("high load blocked new claims, original guest still running with its original allocation")
	for i := 3; i < 8; i++ {
		tick(i, 0)
		check()
	}
	tick(8, 0)
	waitForSlots(t, func() bool { return current.Load().(Status).RunningCount == 2 })
	if !current.Load().(Status).RunnerStartedAt.Equal(s.RunnerStartedAt) {
		t.Fatal("first guest restarted")
	}
	t.Log("stable for 15 seconds, second guest admitted alongside first")
	if realtime {
		if client.renewals.Load() < 2 {
			t.Fatal("lost the original lease under pressure")
		}
		t.Logf("first lease acknowledged %d renewals, elapsed %s", client.renewals.Load(), time.Since(now).Round(time.Millisecond))
	}
	close(drain)
	for n := 0; n < 2; n++ {
		var guest intent
		if err := store.Load(filepath.Join(slotDir(root, n), "active-vm.json"), &guest); err != nil || !guest.RunnerExecuting || (n == 0 && guest.Name != initial.Name) {
			t.Fatal("missing or replaced guest")
		}
		if err := os.WriteFile(filepath.Join(root, guest.Name, "release"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		waitForSlots(t, func() bool { return current.Load().(Status).RunningCount == 1-n })
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(client.offers, []int{2, 1}) || !slices.Equal(client.deleted, client.finished) || !slices.Equal(client.finished, []string{"lease-1", "lease-2"}) || HasVMJournal(root) {
		t.Fatal("unexpected lifecycle", client.offers, client.deleted, client.finished)
	}
	t.Logf("two leases each completed and purged once on %s/%s", runtime.GOOS, runtime.GOARCH)
}
