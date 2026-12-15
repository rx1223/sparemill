package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

// Drive the production admission and execution path synchronously for tests
// that change power, settings or pause the machine partway through a claim.
func poll(ctx context.Context, cfg Config, c Client, m multipass, arch string, report func(Status), check func(context.Context, Resources) Status) error {
	p := slotSet{cfg: cfg, client: c, bin: m.bin, arch: arch, report: report, check: func(ctx context.Context, r Resources, _ int) Status { return check(ctx, r) }}
	lease, err := p.claim(ctx, m)
	if lease == nil {
		return err
	}
	p.reserve(0, lease)
	return p.execute(ctx, 0, lease)
}

func TestSharedCapacity(t *testing.T) {
	cfg := Resources{ReserveCPUs: 4, ReserveMemoryMiB: 4096, MaxRunners: 3}
	used := Status{ActiveVMs: 2, AllocatedCPUs: 5, AllocatedMemoryMiB: 6144}
	if cpu, mem := Remaining(12, 16384, 16384, cfg, used); cpu != 3 || mem != 4608 {
		t.Fatalf("capacity=%d,%d", cpu, mem)
	}
	if _, mem := Remaining(12, 16384, 7210, cfg, used); mem != 0 {
		t.Fatal("ignored pressure")
	}
	if diskAdmissionFor(65*gib-1, 2).State != protocol.WaitingForDisk || diskAdmissionFor(65*gib, 2).State != "" {
		t.Fatal("insufficient space for sparse disks")
	}
	for _, n := range []int{-1, 0, 1, 2, protocol.MaxSlots + 1} {
		cfg.MaxRunners = n
		if cpu, mem := Remaining(12, 16384, 16384, cfg, used); cpu != 0 || mem != 0 {
			t.Fatal("lowered slot limit ignored")
		}
	}
}

type slotClient struct {
	mu       sync.Mutex
	offers   []int
	finished []string
	deleted  []string
}

func (c *slotClient) Claim(_ context.Context, cpu, memory int, _ string) (*protocol.Lease, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.offers = append(c.offers, cpu)
	if len(c.offers) > 2 {
		return nil, nil
	}
	lease := testLease()
	lease.ID = fmt.Sprintf("lease-%d", len(c.offers))
	lease.CPUs, lease.MemoryMiB = 1, 512
	return lease, nil
}
func (*slotClient) Renew(context.Context, string) error { return nil }
func (c *slotClient) Finish(_ context.Context, id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.finished = append(c.finished, id)
	return nil
}
func (c *slotClient) ReportProgress(_ context.Context, id, stage string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if stage == protocol.VMDeleted {
		c.deleted = append(c.deleted, id)
	}
	return nil
}

// The fake daemon lists all active machines, keeps distinct cloud-init
// markers and holds each invocation until the test releases that guest.
func concurrentDaemon(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("FAKE_MULTIPASS_DIR", root)
	path := filepath.Join(root, "multipass")
	const daemon = `#!/bin/sh
set -eu
cd "$FAKE_MULTIPASS_DIR"
case "$1" in
list)
  printf '{"list":['
  sep=''
  for name in localci-*; do
    test -d "$name" || continue
    printf '%s{"name":"%s","state":"Running"}' "$sep" "$name"
    sep=','
  done
  printf ']}'
  ;;
launch)
  name="$4"
  mkdir "$name"
  sed -n "s/.*content: '\([^']*\)'.*/\1/p" >"$name/marker"
  ;;
exec)
  name=$2
  case "$*" in
  *"/etc/local-ci-owner") cat "$name/marker" ;;
  *"bash -s --"*) cat >/dev/null ;;
  *"control submit")
    cat >/dev/null
    touch "$name/submitted"
    while test ! -f "$name/release"; do sleep .02; done
    ;;
  *) exit 6 ;;
  esac ;;
delete)
  test "$2" = --purge
  test ! -f fail-delete
  mv "$3" "deleted-$3"
  ;;
*) exit 7 ;;
esac
`
	if err := os.WriteFile(path, []byte(daemon), 0700); err != nil {
		t.Fatal(err)
	}
	return root, path
}

func waitForSlots(t *testing.T, f func() bool) {
	t.Helper()
	end := time.Now().Add(10 * time.Second)
	for !f() {
		if time.Now().After(end) {
			t.Fatal("timed out waiting for slot state")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestTwoVMsRespectSharedBudgetAndDrain(t *testing.T) {
	cpu, _, free, err := Capacity()
	if err != nil || cpu < 2 || free < 2560 {
		t.Skip("host lacks resources for two offers")
	}
	root, path := concurrentDaemon(t)
	client := &slotClient{}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	drain := make(chan struct{})
	changes := make(chan struct{}, 1)
	var limit atomic.Int32
	limit.Store(1)
	cfg := Config{StateDir: root, Drain: drain, ResourcesChanged: changes, Resources: func() Resources {
		return Resources{ReserveCPUs: cpu - 2, MaxRunners: int(limit.Load())}
	}}
	var current atomic.Value
	current.Store(Status{})
	done := make(chan error, 1)
	go func() {
		done <- runSlots(ctx, cfg, client, path, "arm64", func(s Status) { current.Store(s) }, func(context.Context, Resources, int) Status { return Status{} })
	}()
	waitForSlots(t, func() bool { return current.Load().(Status).RunningCount == 1 })
	first := current.Load().(Status)
	var names [2]string
	readName := func(n int) string {
		var i intent
		if err := store.Load(filepath.Join(slotDir(root, n), "active-vm.json"), &i); err != nil || !i.RunnerExecuting {
			t.Fatal("missing active journal")
		}
		return i.Name
	}
	names[0] = readName(0)
	// Increasing the limit must recognize our first VM while still guarding
	// against an orphan from a different profile.
	limit.Store(2)
	changes <- struct{}{}
	waitForSlots(t, func() bool { return current.Load().(Status).RunningCount == 2 })
	names[1] = readName(1)
	both := current.Load().(Status)
	if names[0] == names[1] || both.ActiveVMs != 2 || both.AllocatedCPUs != 2 || both.AllocatedMemoryMiB != 1024 || !both.RunnerStartedAt.Equal(first.RunnerStartedAt) {
		t.Fatalf("incorrect aggregate %+v", both)
	}
	limit.Store(1)
	changes <- struct{}{}
	release := func(n int) {
		if err := os.WriteFile(filepath.Join(root, names[n], "release"), []byte{}, 0600); err != nil {
			t.Fatal(err)
		}
	}
	release(0)
	waitForSlots(t, func() bool { return current.Load().(Status).ActiveVMs == 1 })
	left := current.Load().(Status)
	if left.RunningCount != 1 || left.AllocatedCPUs != 1 || !left.RunnerStartedAt.After(first.RunnerStartedAt) {
		t.Fatalf("second slot interrupted %+v", left)
	}
	close(drain)
	release(1)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(client.offers, []int{2, 1}) || !slices.Equal(client.finished, []string{"lease-1", "lease-2"}) || !slices.Equal(client.deleted, client.finished) {
		t.Fatalf("incorrect claims, purges or finishes: %v %v %v", client.offers, client.deleted, client.finished)
	}
	if hasJournal(slotDir(root, 1)) || hasJournal(root) || HasPendingReceipt(root) {
		t.Fatal("unclean slot shutdown")
	}
}

func TestSlotRecoveryIncludesRemovedSlotsAndRetainsFailure(t *testing.T) {
	root, path := concurrentDaemon(t)
	m := multipass{path, slotDir(root, protocol.MaxSlots-1)}
	if err := os.MkdirAll(m.dir, 0700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	i, err := m.prepare(ctx, "old-lease")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.launch(ctx, i, testLease()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "fail-delete"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	client := &slotClient{}
	drain := make(chan struct{})
	cfg := Config{StateDir: root, Drain: drain, Resources: func() Resources { return Resources{} }}
	err = runSlots(ctx, cfg, client, path, "arm64", func(s Status) {
		if s.State == "error" {
			close(drain)
		}
	}, slotAdmission)
	if err == nil || !hasJournal(m.dir) || len(client.offers) > 0 || len(client.deleted) > 0 {
		t.Fatal("unconfirmed cleanup allowed pairing/claim")
	}
	if err := os.Remove(filepath.Join(root, "fail-delete")); err != nil {
		t.Fatal(err)
	}
	if err := recoverSlots(ctx, root, client, path); err != nil {
		t.Fatal(err)
	}
	if hasJournal(m.dir) || !slices.Equal(client.deleted, []string{"old-lease"}) || !slices.Equal(client.deleted, client.finished) {
		t.Fatal("old slot not recovered")
	}
}

type offlineOwner struct{ dir string }

func (c offlineOwner) PendingReceiptDir(string) string { return c.dir }
func (offlineOwner) Claim(context.Context, int, int, string) (*protocol.Lease, error) {
	return nil, nil
}
func (offlineOwner) Renew(context.Context, string) error  { return nil }
func (offlineOwner) Finish(context.Context, string) error { return nil }
func (offlineOwner) ReportProgress(context.Context, string, string) error {
	return errors.New("team offline")
}

func TestConcurrentDeferredReceipts(t *testing.T) {
	root := t.TempDir()
	owner := offlineOwner{filepath.Join(root, "team")}
	var wg sync.WaitGroup
	var want []string
	for n := range protocol.MaxSlots {
		dir := slotDir(root, n)
		id := fmt.Sprintf("lease-%d", n)
		want = append(want, id)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := store.Save(receiptPath(dir), id); err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := sendReceipt(context.Background(), owner, dir); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if HasPendingReceipt(root) || !HasPendingReceipt(owner.dir) {
		t.Fatal("wrong receipt partition")
	}
	if err := RetryReceipt(context.Background(), owner, owner.dir); err == nil {
		t.Fatal("offline retry did not retain receipts")
	}
	client := &slotClient{}
	if err := RetryReceipt(context.Background(), client, owner.dir); err != nil {
		t.Fatal(err)
	}
	slices.Sort(client.deleted)
	if !slices.Equal(client.deleted, want) || HasPendingReceipt(owner.dir) {
		t.Fatalf("expected one purge per lease, got %v", client.deleted)
	}
}
