package worker

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
)

func TestOfferHonorsCurrentMemoryAndReserve(t *testing.T) {
	cfg := Resources{ReserveCPUs: 2, ReserveMemoryMiB: 4096}
	cpus, memory := Shareable(8, 16384, 10240, cfg)
	if cpus != 6 || memory != 9728 {
		t.Fatalf("offer = %d CPUs %d MiB", cpus, memory)
	}
	cpus, memory = Shareable(1, 4096, 2048, cfg)
	if cpus != 0 || memory != 0 {
		t.Fatalf("under pressure = %d %d", cpus, memory)
	}
	mem, err := darwinAvailable("Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free: 256.\nPages inactive: 384.\nPages wired down: 3000.\n")
	if err != nil || mem != 10 {
		t.Fatalf("Apple Silicon available = %d, %v", mem, err)
	}
	if err := validateLease(testLease(), 2, 1000); err == nil {
		t.Fatal("oversize lease accepted")
	}
}

func allowLaunch(context.Context) bool { return true }

func testLease() *protocol.Lease {
	return &protocol.Lease{ID: "lease1", CPUs: 2, MemoryMiB: 4096, RunnerVersion: "2.338.2", RunnerSHA256: strings.Repeat("ab", 32), JITConfig: "one-use-test-credential"}
}

type fakeClient struct{ renewErr error }

func (c fakeClient) Claim(context.Context, int, int, string) (*protocol.Lease, error) {
	return testLease(), nil
}
func (c fakeClient) Renew(context.Context, string) error  { return c.renewErr }
func (c fakeClient) Finish(context.Context, string) error { return nil }

// Simulate the CLI boundary, including a directory standing in for a VM disk.
// Production command construction, context propagation and the journal are unchanged.
func fakeMultipass(t *testing.T) (multipass, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("FAKE_MULTIPASS_DIR", dir)
	path := filepath.Join(dir, "multipass")
	const body = `#!/bin/sh
set -eu
cd "$FAKE_MULTIPASS_DIR"
printf '%s\n' "$*" >>argv
case "$1" in
list)
  if test -f name; then
    printf '{"list":[{"name":"%s","state":"Running"}]}' "$(cat name)"
  else
    echo '{"list":[]}'
  fi ;;
launch)
  shift
  while test "$1" != "--name"; do shift; done
  echo "$2" >name
  sed -n "s/.*content: '\([^']*\)'.*/\1/p" >marker ;;
exec)
  case "$*" in
  *"/etc/local-ci-owner")
    if test -f marker-read-error; then
      code=$(cat marker-read-error)
      rm marker-read-error
      printf 'partial response'
      exit "$code"
    fi
    cat marker ;;
  *"bash -s --"*) cat >bootstrap; /bin/bash -n bootstrap ;;
  *"/usr/local/lib/local-ci-control submit") cat >jit-stdin ;;
  *) exit 25 ;;
  esac ;;
delete)
  test "$2" = "--purge"
  test "$3" = "$(cat name)"
  rm name marker ;;
*) exit 26 ;;
esac
`
	if err := os.WriteFile(path, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	return multipass{bin: path, dir: dir}, dir
}

func TestLeaseCreatesFreshGuestAndPurgesOnlyItsDisk(t *testing.T) {
	m, dir := fakeMultipass(t)
	ctx := context.Background()
	l := testLease()
	failNextRead := func() {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "marker-read-error"), []byte("255"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	failNextRead()
	var updates []Status
	before := time.Now()
	if err := runLease(ctx, fakeClient{}, m, "arm64", l, func(s Status) { updates = append(updates, s) }, allowLaunch); err != nil {
		t.Fatal(err)
	}
	if len(updates) != 3 || !updates[0].RunnerStartedAt.IsZero() || !updates[1].RunnerStartedAt.IsZero() || updates[2].RunnerStartedAt.Before(before) {
		t.Fatalf("unexpected Runner start time across VM phases: %+v", updates)
	}
	for _, u := range updates {
		if u.AllocatedCPUs != l.CPUs || u.AllocatedMemoryMiB != l.MemoryMiB || strings.Contains(u.Message, l.JITConfig) {
			t.Fatal("invalid local allocation or leaked configuration")
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, "jit-stdin"))
	if err != nil || string(raw) != l.JITConfig+"\n" {
		t.Fatalf("guest did not receive credential via stdin: %v", err)
	}
	for _, file := range []string{"argv", "active-vm.json", "bootstrap"} {
		content, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil || strings.Contains(string(content), l.JITConfig) {
			t.Fatalf("credential leak or missing %s", file)
		}
	}
	failNextRead()
	id, err := m.cleanup(ctx)
	if err != nil || id != l.ID {
		t.Fatalf("cleanup = %q, %v", id, err)
	}
	for _, file := range []string{"name", "marker", "active-vm.json"} {
		if _, err := os.Stat(filepath.Join(dir, file)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s survived cleanup", file)
		}
	}
	id, err = m.cleanup(ctx)
	if id != "" || err != nil {
		t.Fatalf("second cleanup = %q, %v", id, err)
	}
	argv, err := os.ReadFile(filepath.Join(dir, "argv"))
	if err != nil {
		t.Fatal(err)
	}
	for cmd, want := range map[string]int{"/etc/local-ci-owner": 4, "launch 24.04": 1, "bash -s --": 1, "/usr/local/lib/local-ci-control submit": 1, "delete --purge": 1} {
		if count := strings.Count(string(argv), cmd); count != want {
			t.Fatalf("%s ran %d times, want %d", cmd, count, want)
		}
	}
}
func TestRecoveryPreservesReplacedVMAndJournal(t *testing.T) {
	m, dir := fakeMultipass(t)
	ctx := context.Background()
	i, err := m.prepare(ctx, "old-lease")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.launch(ctx, i, testLease()); err != nil {
		t.Fatal(err)
	}
	// A different VM now has the same name. Its disk must survive recovery.
	if err := os.WriteFile(filepath.Join(dir, "marker"), []byte("someone-else"), 0600); err != nil {
		t.Fatal(err)
	}
	if id, err := m.cleanup(ctx); err == nil || id != "" {
		t.Fatalf("unowned cleanup = %q %v", id, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "name")); err != nil {
		t.Fatal("foreign disk removed")
	}
	if _, err := os.Stat(m.journal()); err != nil {
		t.Fatal("recovery journal discarded")
	}
	argv, err := os.ReadFile(filepath.Join(dir, "argv"))
	if err != nil || strings.Count(string(argv), "/etc/local-ci-owner") != 1 {
		t.Fatal("ownership mismatch must stop on the first read")
	}
}
func TestOwnershipReadStopsOnGuestError(t *testing.T) {
	m, dir := fakeMultipass(t)
	if err := os.WriteFile(filepath.Join(dir, "marker-read-error"), []byte("1"), 0600); err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	err := m.verify(context.Background(), &intent{Name: "test-vm", Marker: "expected"})
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("expected guest exit 1, got %v", err)
	}
	argv, err := os.ReadFile(filepath.Join(dir, "argv"))
	if err != nil || strings.Count(string(argv), "/etc/local-ci-owner") != 1 {
		t.Fatal("guest error must stop on the first read")
	}
}
func TestRevokedLeaseDoesNotCreateVM(t *testing.T) {
	m, dir := fakeMultipass(t)
	err := runLease(context.Background(), fakeClient{errors.New("revoked")}, m, "x64", testLease(), func(Status) {}, allowLaunch)
	if err == nil {
		t.Fatal("revoked lease accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, "argv")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("Multipass invoked on revoked lease")
	}
}
func TestGuestScriptsParse(t *testing.T) {
	for _, script := range []string{bootstrap + guestScripts, startRunner, controlRunner} {
		cmd := exec.Command("bash", "-n")
		cmd.Stdin = strings.NewReader(script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("guest shell: %v %s", err, out)
		}
	}
}

type rejected int

func (r rejected) Error() string   { return "revoked" }
func (r rejected) StatusCode() int { return int(r) }

func TestShortOutageSurvivesUntilRevocation(t *testing.T) {
	calls := 0
	err := maintainLease(context.Background(), time.Millisecond, time.Second, func(context.Context) error {
		calls++
		switch calls {
		case 1:
			return errors.New("temporary network outage")
		case 2:
			return nil
		default:
			return rejected(409)
		}
	})
	if !errors.Is(err, rejected(409)) || calls != 3 {
		t.Fatalf("renew calls=%d error=%v", calls, err)
	}
}
func TestPersistentOutageExpiresLease(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := maintainLease(ctx, time.Millisecond, 20*time.Millisecond, func(context.Context) error {
		return errors.New("offline")
	})
	if err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("renew result = %v", err)
	}
}

func TestOtherProfileCannotClaimWhileOrphanExists(t *testing.T) {
	m, dir := fakeMultipass(t)
	if err := m.checkIdle(context.Background()); err != nil {
		t.Fatal(err)
	}
	name := "localci-" + strings.Repeat("a", 24)
	if err := os.WriteFile(filepath.Join(dir, "name"), []byte(name), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.checkIdle(context.Background()); err == nil {
		t.Fatal("old profile's VM was overlooked")
	}
	if _, err := os.Stat(filepath.Join(dir, "name")); err != nil {
		t.Fatal("orphan removed by another profile")
	}
}

type pausingClient struct {
	drain    chan struct{}
	finished string
}

func (c *pausingClient) Claim(context.Context, int, int, string) (*protocol.Lease, error) {
	close(c.drain)
	return testLease(), nil
}
func (*pausingClient) Renew(context.Context, string) error {
	return errors.New("unexpected renewal on a paused host")
}
func (c *pausingClient) Finish(_ context.Context, id string) error { c.finished = id; return nil }

func TestPollWaitsForCapacityBeforeClaiming(t *testing.T) {
	logical, _, _, err := Capacity()
	if err != nil {
		t.Skip("host lacks measurable capacity")
	}
	var status Status
	err = poll(context.Background(), Config{Resources: func() Resources { return Resources{ReserveCPUs: logical} }}, nil, multipass{}, "arm64", func(s Status) { status = s }, hostAdmission)
	if err != nil || status.State != "waiting_for_capacity" {
		t.Fatalf("insufficient capacity: status=%q err=%v", status.State, err)
	}
}

func TestPauseDuringClaimReleasesUnusedJIT(t *testing.T) {
	cpus, _, mem, err := Capacity()
	if err != nil || cpus < 1 || mem < 5120 {
		t.Skip("host lacks measurable free capacity for a claim")
	}
	m, dir := fakeMultipass(t)
	c := &pausingClient{drain: make(chan struct{})}
	err = poll(context.Background(), Config{StateDir: dir, Resources: func() Resources { return Resources{} }, Drain: c.drain}, c, m, "arm64", func(Status) {}, func(context.Context, Resources) Status { return Status{} })
	if err != nil || c.finished != testLease().ID {
		t.Fatalf("pause during claim: finish=%s, err=%v", c.finished, err)
	}
	args, err := os.ReadFile(filepath.Join(dir, "argv"))
	if err != nil || strings.Contains(string(args), "launch") {
		t.Fatal("subscription paused but a new VM was launched")
	}
}
