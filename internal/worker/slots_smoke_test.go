package worker

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
)

// SPAREMILL_SLOTS_SMOKE=1 go test -count=1 -timeout=25m -run '^TestMultipassParallelSlotsSmoke$' -v ./internal/worker
// Exercise real concurrent guests without giving either one GitHub access.
// Delete the earlier VM first and confirm its sibling remains operational.
func TestMultipassParallelSlotsSmoke(t *testing.T) {
	if os.Getenv("SPAREMILL_SLOTS_SMOKE") != "1" {
		t.Skip("requires explicit opt-in, Multipass and two free VM slots")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 19*time.Minute)
	defer cancel()
	lock, err := hostLock()
	if err != nil {
		t.Fatal("pause Runner on an idle host before testing")
	}
	defer lock.Close()
	bin, err := binary()
	if err != nil {
		t.Fatal(err)
	}
	m := multipass{bin: bin}
	if err := m.checkIdle(ctx); err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp("", "sparemill-slots-smoke-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(root)
	p := slotSet{cfg: Config{StateDir: root}, bin: bin, report: func(Status) {}}
	policy := Resources{MaxRunners: 2}
	var intents [2]*intent
	clean := func(n int) {
		if intents[n] == nil {
			return
		}
		cleanup, stop := context.WithTimeout(context.Background(), 2*time.Minute)
		defer stop()
		vm := p.instance(n)
		id, err := vm.cleanup(cleanup)
		if err != nil || id != intents[n].Lease || sendReceipt(cleanup, nil, vm.dir) != nil {
			t.Errorf("slot %d cleanup failed, check journal at %s", n+1, vm.dir)
			return
		}
		intents[n] = nil
		p.slots[n] = vmSlot{}
		t.Logf("confirmed removal and separate receipt for slot %d", n+1)
		if n > 0 {
			_ = os.Remove(vm.dir)
		}
	}
	for n, name := range []string{"smoke-a", "smoke-b"} {
		vm := p.instance(n)
		if err := vm.checkInventory(ctx, p.owns); err != nil {
			t.Fatal(err)
		}
		if blocked := slotAdmission(ctx, policy, n); blocked.State != "" {
			t.Fatal("host admission blocked", blocked.State)
		}
		logical, total, available, err := Capacity()
		cpu, mem := Remaining(logical, total, available, policy, p.occupancy(-1))
		if err != nil || cpu < 1 || mem < 1536 {
			t.Fatal("not enough capacity")
		}
		if err := os.MkdirAll(vm.dir, 0700); err != nil {
			t.Fatal(err)
		}
		lease := protocol.Lease{ID: name, CPUs: 1, MemoryMiB: 1536}
		p.reserve(n, &lease)
		i, err := vm.prepare(ctx, lease.ID)
		if err != nil {
			t.Fatal(err)
		}
		intents[n] = i
		defer clean(n)
		if err := vm.launch(ctx, i, &lease); err != nil {
			t.Fatal(err)
		}
		t.Logf("booted slot %d", n+1)
	}
	if err := m.checkInventory(ctx, p.owns); err != nil {
		t.Fatal(err)
	}
	for n, i := range intents {
		if !p.owns(i.Name) || p.instance(n).verify(ctx, i) != nil {
			t.Fatal("guest identity mismatch")
		}
	}
	if status := p.occupancy(-1); status.ActiveVMs != 2 || status.AllocatedCPUs != 2 || status.AllocatedMemoryMiB != 3072 {
		t.Fatal("wrong aggregate capacity")
	}
	t.Log("two guests running, ownership and capacity verified")
	clean(0)
	if intents[0] != nil || p.instance(1).verify(ctx, intents[1]) != nil {
		t.Fatal("independent cleanup failed")
	}
	t.Log("second guest still responds after first purge")
	clean(1)
	if err := m.checkIdle(ctx); err != nil {
		t.Fatal(err)
	}
}
