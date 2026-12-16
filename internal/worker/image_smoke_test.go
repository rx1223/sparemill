package worker

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// SPAREMILL_IMAGE_SMOKE=1 go test -count=1 -timeout=25m -run '^TestMultipassImageSmoke$' -v ./internal/worker
// No Coordinator or credentials. The second clone must not see the first
// guest's writes, SSH host key or machine ID.
func TestMultipassImageSmoke(t *testing.T) {
	if os.Getenv("SPAREMILL_IMAGE_SMOKE") != "1" {
		t.Skip("requires explicit opt-in, Multipass and a free VM slot")
	}
	lock, err := hostLock()
	if err != nil {
		t.Fatal("pause sharing before testing")
	}
	defer lock.Close()
	ctx, stop := context.WithTimeout(context.Background(), 18*time.Minute)
	defer stop()
	bin, err := binary()
	if err != nil {
		t.Fatal(err)
	}
	arch, err := GuestArch()
	if err != nil {
		t.Fatal(err)
	}
	spec := warmSpec(arch)
	root, err := os.MkdirTemp("", "sparemill-image-smoke-")
	if err != nil {
		t.Fatal(err)
	}
	m := multipass{bin: bin, dir: root}
	defer func() {
		clean, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		defer cancel()
		if _, err := m.cleanup(clean); err != nil {
			t.Errorf("clone cleanup failed, journal retained in %s: %v", root, err)
			return
		}
		if err := purgeImage(clean, root, bin); err != nil {
			t.Errorf("base cleanup failed, journal retained in %s: %v", root, err)
			return
		}
		_ = os.Remove(imageDir(root))
		_ = os.Remove(root)
	}()
	var old []string
	var template string
	p := slotSet{cfg: Config{StateDir: root, Resources: func() Resources { return Resources{} }}, arch: arch, bin: bin, check: slotAdmission, report: func(Status) {}}

	for index := range 2 {
		if index == 1 {
			spec.CPUs, spec.MemoryMiB = 4, 8192
		}
		if err := m.checkIdle(ctx); err != nil {
			t.Fatal(err)
		}
		if block := slotAdmission(ctx, Resources{}, 1); block.State != "" {
			t.Fatal(block.State)
		}
		physical, total, available, err := Capacity()
		cpu, mem := Shareable(physical, total, available, Resources{})
		if err != nil || cpu < spec.CPUs || mem < spec.MemoryMiB {
			t.Fatal("insufficient capacity")
		}
		lease := spec
		lease.ID = "smoke"
		p.reserve(0, &lease)
		begin := time.Now()
		t.Logf("preparing guest %d", index+1)
		i, err := p.onDemand(ctx, 0, &lease, func(stage string) { t.Log(stage) })
		if err != nil || i == nil {
			t.Fatalf("on-demand clone unavailable: %v", err)
		}
		b := multipass{bin, imageDir(root)}
		record, err := b.imageRecord()
		if err != nil || template != "" && template != record.Name || !b.isStopped(ctx, record.Name) {
			t.Fatal("expected one shared, stopped template")
		}
		template = record.Name
		var output bytes.Buffer
		const check = `set -eu
  test ! -e /home/ci/previous
  sudo -n -H -u ci touch /home/ci/previous
  test -s /etc/machine-id
  test -s /etc/ssh/ssh_host_ed25519_key.pub
  iptables -C OUTPUT -m owner --uid-owner "$(id -u ci)" -j LOCALCI_OUT
  ip6tables -C OUTPUT -m owner --uid-owner "$(id -u ci)" -j LOCALCI_OUT
  sha256sum /etc/machine-id /etc/ssh/ssh_host_ed25519_key.pub
`
		if err := m.guest(ctx, i.Name, check, &output, "sudo", "-n", "bash", "-s"); err != nil {
			t.Fatal("cloned VM is not clean or isolated")
		}
		got := strings.Fields(output.String())
		if len(got) != 4 || old != nil && (old[0] == got[0] || old[2] == got[2]) {
			t.Fatal("unverified or duplicated host identity")
		}
		old = got
		t.Logf("guest %d prepared in %v (%d vCPU, %d MiB), Node and pnpm verified as ci", index+1, time.Since(begin).Round(time.Millisecond), spec.CPUs, spec.MemoryMiB)
		handoff := time.Now()
		if err := m.bindWarm(ctx, i, "smoke"); err != nil {
			t.Fatal("clone failed the pre-JIT readiness check")
		}
		t.Logf("guest %d local handoff checks took %v (no GitHub registration)", index+1, time.Since(handoff).Round(time.Millisecond))
		if m.bindWarm(ctx, i, "second") == nil {
			t.Fatal("warm VM accepted a second assignment")
		}
		if id, err := m.cleanup(ctx); err != nil || id != "smoke" {
			t.Fatalf("cleanup failed: %v", err)
		}
		p.slots[0] = vmSlot{}
		if err := m.checkIdle(ctx); err != nil {
			t.Fatal(err)
		}
		if err := sendReceipt(ctx, new(recordingClient), root); err != nil || pendingReceipt(root) {
			t.Fatal("test purge receipt failed")
		}
	}
}
