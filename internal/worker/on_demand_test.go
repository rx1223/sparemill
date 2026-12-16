package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
)

func onDemandLease(arch, id string, cpu, mem int) *protocol.Lease {
	spec := warmSpec(arch)
	spec.ID, spec.JITConfig = id, "once-"+id
	spec.CPUs, spec.MemoryMiB = cpu, mem
	return &spec
}

func submitOnDemand(t *testing.T, ctx context.Context, p *slotSet, slot int, lease *protocol.Lease) <-chan error {
	t.Helper()
	n, err := p.assign(ctx, slot, lease)
	if err != nil {
		t.Fatal(err)
	}
	p.reserve(n, lease)
	done := make(chan error, 1)
	p.tasks.Add(1)
	go func() {
		defer p.tasks.Done()
		done <- p.execute(ctx, n, lease)
	}()
	return done
}

// The same template serves differently sized jobs from different connections.
// Only the stopped base disk may remain between jobs, even with Warm Pool off.
func TestOnDemandImageSharedAcrossTeams(t *testing.T) {
	for _, mode := range []string{"sequential", "concurrent"} {
		t.Run(mode, func(t *testing.T) {
			p, c := warmSlots(t, &Resources{MaxRunners: 2})
			root := p.cfg.StateDir
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)

			defer func() { cancel(); p.tasks.Wait() }()
			p.startWarm(ctx, 0)
			if hasImage(root) || p.occupancy(-1).ActiveVMs != 0 {
				t.Fatal("idle Runner started a build")
			}
			a := onDemandLease(p.arch, "team/alpha/job", 2, 3072)
			b := onDemandLease(p.arch, "team/beta/job", 1, 2048)
			if mode == "concurrent" {
				hold := filepath.Join(root, "hold-build")
				if err := os.WriteFile(hold, nil, 0600); err != nil {
					t.Fatal(err)
				}
				first := submitOnDemand(t, ctx, p, 0, a)
				waitForSlots(t, func() bool {
					_, err := os.Stat(filepath.Join(root, "building"))
					return err == nil
				})
				if err := p.instance(1).checkInventory(ctx, p.owns); err != nil {
					t.Fatal("Runner rejected its own in-progress template", err)
				}
				second := submitOnDemand(t, ctx, p, 1, b)
				if s := p.occupancy(-1); s.ActiveVMs != 2 || s.WarmVMs != 0 || s.AllocatedCPUs != 3 || s.AllocatedMemoryMiB != 5120 {
					t.Fatalf("jobs must share one capacity budget: %+v", s)
				}
				if err := os.Remove(hold); err != nil {
					t.Fatal(err)
				}
				if err := <-first; err != nil {
					t.Fatal(err)
				}
				if err := <-second; err != nil {
					t.Fatal(err)
				}
			} else {
				if err := <-submitOnDemand(t, ctx, p, 0, a); err != nil {
					t.Fatal(err)
				}
				assertTemplateOnly(t, ctx, p)
				// Free space already excludes the stopped disk. With one guest's
				// worth of headroom a cache hit must still be usable.
				p.check = singleGuestDisk
				if err := <-submitOnDemand(t, ctx, p, 0, b); err != nil {
					t.Fatal(err)
				}
			}
			assertTemplateOnly(t, ctx, p)
			slices.Sort(c.finished)
			slices.Sort(c.deleted)
			if !slices.Equal(c.finished, []string{a.ID, b.ID}) || !slices.Equal(c.deleted, c.finished) {
				t.Fatalf("wrong team receipts: deleted=%v finished=%v", c.deleted, c.finished)
			}
			boots, err := os.ReadFile(filepath.Join(root, "boots"))
			if err != nil {
				t.Fatal(err)
			}
			var sizes []string
			for _, line := range strings.Split(strings.TrimSpace(string(boots)), "\n") {
				name, size, ok := strings.Cut(line, " ")
				if !ok {
					t.Fatal(line)
				}
				if imageName.MatchString(name) {
					continue
				}
				dir := filepath.Join(root, "deleted-"+name)
				for _, file := range []string{"bound", "submitted"} {
					if _, err := os.Stat(filepath.Join(dir, file)); err != nil {
						t.Fatal(err)
					}
				}
				sizes = append(sizes, size)
			}
			slices.Sort(sizes)
			if !slices.Equal(sizes, []string{"1 2048M", "2 3072M"}) {
				t.Fatalf("wrong guest sizes at startup: %s", boots)
			}
			history, err := os.ReadFile(filepath.Join(root, "history"))
			if err != nil || strings.Count(string(history), "launch\n") != 1 || strings.Count(string(history), "clone\n") != 2 {
				t.Fatalf("expected one build and two clones: %v\n%s", err, history)
			}
		})
	}
}

func assertTemplateOnly(t *testing.T, ctx context.Context, p *slotSet) {
	t.Helper()
	list, err := p.instance(0).instances(ctx)
	if err != nil || len(list) != 1 || !imageName.MatchString(list[0].Name) || list[0].State != "Stopped" {
		t.Fatalf("expected exactly one stopped template: %+v %v", list, err)
	}
	if s := p.occupancy(-1); s.ActiveVMs != 0 || s.AllocatedCPUs != 0 || s.AllocatedMemoryMiB != 0 || HasPendingReceipt(p.cfg.StateDir) {
		t.Fatalf("host capacity not restored: %+v", s)
	}
	for n := range protocol.MaxSlots {
		if hasJournal(p.instance(n).dir) {
			t.Fatalf("slot %d retained a guest journal", n)
		}
	}
}

func singleGuestDisk(_ context.Context, _ Resources, active int) Status {
	return diskAdmissionFor(uint64(requiredDiskGiB(0))*gib, active)
}

func TestOnDemandImageColdFallback(t *testing.T) {
	for _, reason := range []string{"disk", "no-clone", "old-runner", "small-guest"} {
		t.Run(reason, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			p, c := warmSlots(t, &Resources{MaxRunners: 2})
			l := onDemandLease(p.arch, "team/alpha/job", 2, 3072)
			switch reason {
			case "disk":
				p.check = singleGuestDisk
			case "no-clone":
				if err := os.WriteFile(filepath.Join(p.cfg.StateDir, "no-clone"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "old-runner":
				l.RunnerVersion = "2.123.4"
			case "small-guest":
				l.MemoryMiB = 512
			}
			p.reserve(0, l)
			if err := p.execute(ctx, 0, l); err != nil {
				t.Fatal(err)
			}
			if hasImage(p.cfg.StateDir) || hasJournal(p.cfg.StateDir) || p.occupancy(-1).ActiveVMs != 0 || !slices.Equal(c.deleted, []string{l.ID}) || !slices.Equal(c.finished, c.deleted) {
				t.Fatalf("cold fallback left guest state or missed receipts: %v %v", c.deleted, c.finished)
			}
			sent, err := filepath.Glob(filepath.Join(p.cfg.StateDir, "deleted-localci-*", "submitted"))
			if err != nil || len(sent) != 1 {
				t.Fatalf("cold fallback did not submit exactly once: %v %v", sent, err)
			}
		})
	}
}

// Losing resize support must not charge an additional slot or expose a
// credential to a guest which failed to reach its requested shape.
func TestOnDemandImageResizeFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	p, c := warmSlots(t, &Resources{MaxRunners: 1})
	root := p.cfg.StateDir
	if err := os.WriteFile(filepath.Join(root, "fail-set"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	l := onDemandLease(p.arch, "team/alpha/job", 2, 3072)
	p.reserve(0, l)
	if err := p.execute(ctx, 0, l); err != nil {
		t.Fatal(err)
	}
	assertTemplateOnly(t, ctx, p)
	if !slices.Equal(c.deleted, []string{l.ID}) || !slices.Equal(c.finished, c.deleted) {
		t.Fatalf("expected only one bound VM: %v %v", c.deleted, c.finished)
	}
	log, err := os.ReadFile(filepath.Join(root, "history"))
	if err != nil {
		t.Fatal(err)
	}
	events := string(log)
	if strings.Count(events, "clone\n") != 1 || strings.Count(events, "launch\n") != 2 || strings.Count(events, "delete\n") != 2 || strings.Index(events, "delete\n") > strings.LastIndex(events, "launch\n") {
		t.Fatalf("failed copy must be reclaimed before cold fallback:\n%s", log)
	}
	data, err := os.ReadFile(filepath.Join(root, "boots"))
	if err != nil {
		t.Fatal(err)
	}
	boots := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(boots) != 3 || !strings.HasSuffix(boots[0], " 1 1024M") || !strings.HasSuffix(boots[1], " 1 1024M") || !strings.HasSuffix(boots[2], " 2 3072M") {
		t.Fatalf("unexpected boot sizes for template, cleanup and cold guest:\n%s", data)
	}
	for idx := 1; idx <= 2; idx++ {
		name, _, _ := strings.Cut(boots[idx], " ")
		_, err := os.Stat(filepath.Join(root, "deleted-"+name, "submitted"))
		if idx == 1 && !os.IsNotExist(err) || idx == 2 && err != nil {
			t.Fatal("only the successfully provisioned guest may receive a JIT")
		}
	}
}

func TestOnDemandImageWaiterCanCancel(t *testing.T) {
	p, c := warmSlots(t, &Resources{MaxRunners: 2})
	root := p.cfg.StateDir
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer func() { cancel(); p.tasks.Wait() }()
	hold := filepath.Join(root, "hold-build")
	if err := os.WriteFile(hold, nil, 0600); err != nil {
		t.Fatal(err)
	}
	a := onDemandLease(p.arch, "team/alpha/job", 2, 3072)
	b := onDemandLease(p.arch, "team/beta/job", 1, 2048)
	first := submitOnDemand(t, ctx, p, 0, a)
	waitForSlots(t, func() bool {
		_, err := os.Stat(filepath.Join(root, "building"))
		return err == nil
	})
	waiting, stop := context.WithCancel(ctx)
	defer stop()
	second := submitOnDemand(t, waiting, p, 1, b)
	waitForSlots(t, func() bool {
		data, _ := os.ReadFile(filepath.Join(root, "history"))
		return strings.Count(string(data), "help\n") == 2
	})
	stop()
	select {
	case err := <-second:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected a cancelled wait: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled lease is blocked by the other team's image build")
	}
	if p.occupancy(-1).ActiveVMs != 1 || hasJournal(p.instance(1).dir) {
		t.Fatal("cancelled waiter kept a slot or created a guest")
	}
	if err := os.Remove(hold); err != nil {
		t.Fatal(err)
	}
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	assertTemplateOnly(t, ctx, p)
	if !slices.Equal(c.finished, []string{b.ID, a.ID}) || !slices.Equal(c.deleted, []string{a.ID}) {
		t.Fatal("incorrect completion or purge receipts", c.finished, c.deleted)
	}
}

func TestOnDemandImageCannotFallBackBeforeCleanup(t *testing.T) {
	p, c := warmSlots(t, &Resources{MaxRunners: 1})
	root := p.cfg.StateDir
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, file := range []string{"fail-set", "fail-delete"} {
		if err := os.WriteFile(filepath.Join(root, file), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	lease := onDemandLease(p.arch, "team/alpha/job", 2, 3072)
	p.reserve(0, lease)
	if p.execute(ctx, 0, lease) == nil || p.occupancy(-1).ActiveVMs != 1 || len(c.finished) != 0 {
		t.Fatal("failed purge must retain its reservation")
	}
	log, err := os.ReadFile(filepath.Join(root, "history"))
	if err != nil || strings.Count(string(log), "launch\n") != 1 {
		t.Fatalf("launched cold guest before confirming purge: %v\n%s", err, log)
	}
	if err := os.Remove(filepath.Join(root, "fail-delete")); err != nil {
		t.Fatal(err)
	}
	if _, err := p.next(ctx); err != nil {
		t.Fatal(err)
	}
	assertTemplateOnly(t, ctx, p)
	if !slices.Equal(c.finished, []string{lease.ID}) || len(c.deleted) != 0 {
		t.Fatalf("unbound guest should only release its reservation: %v %v", c.finished, c.deleted)
	}
}

func TestOnDemandImageRechecksLimitsAfterWait(t *testing.T) {
	p, c := warmSlots(t, &Resources{MaxRunners: 1})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer func() { cancel(); p.tasks.Wait() }()
	var reserve atomic.Int32
	p.cfg.Resources = func() Resources { return Resources{MaxRunners: 1, ReserveCPUs: int(reserve.Load())} }
	if err := p.acquireImage(ctx); err != nil {
		t.Fatal(err)
	}
	lease := onDemandLease(p.arch, "team/wait/job", 2, 3072)
	done := submitOnDemand(t, ctx, p, 0, lease)
	history := filepath.Join(p.cfg.StateDir, "history")
	waitForSlots(t, func() bool {
		log, _ := os.ReadFile(history)
		return strings.Contains(string(log), "help\n")
	})
	reserve.Store(3)
	p.releaseImage()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(history)
	if err != nil || strings.Contains(string(log), "launch\n") || strings.Contains(string(log), "clone\n") || p.occupancy(-1).ActiveVMs != 0 || !slices.Equal(c.finished, []string{lease.ID}) || len(c.deleted) != 0 {
		t.Fatalf("waiter ignored updated limits: %v, %s", err, log)
	}
}

func TestOnDemandImageKeepsFailedBuildReserved(t *testing.T) {
	p, c := warmSlots(t, &Resources{MaxRunners: 1})
	root := p.cfg.StateDir
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, file := range []string{"fail-install", "fail-delete"} {
		if err := os.WriteFile(filepath.Join(root, file), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	lease := onDemandLease(p.arch, "team/first/job", 2, 3072)
	p.reserve(0, lease)
	if p.execute(ctx, 0, lease) == nil || p.occupancy(-1).ActiveVMs != 1 || !hasImage(root) || len(c.finished) != 0 {
		t.Fatal("unconfirmed template deletion released a reservation")
	}
	if _, err := p.next(ctx); err == nil {
		t.Fatal("cannot dispatch with a failed cleanup")
	}
	if err := os.Remove(filepath.Join(root, "fail-delete")); err != nil {
		t.Fatal(err)
	}
	if n, err := p.next(ctx); err != nil || n != 0 || hasImage(root) || p.occupancy(-1).ActiveVMs != 0 || len(c.deleted) != 0 || !slices.Equal(c.finished, []string{lease.ID}) {
		t.Fatalf("template recovery incomplete: %d, %v", n, err)
	}
}
