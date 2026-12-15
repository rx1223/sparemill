package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

type recordingClient struct {
	fakeClient
	stages  []string
	failure error
}

func (c *recordingClient) ReportProgress(_ context.Context, _ string, stage string) error {
	c.stages = append(c.stages, stage)
	return c.failure
}
func TestVerifiedPurgeReceiptSurvivesLostAcknowledgement(t *testing.T) {
	ctx := context.Background()
	m, dir := fakeMultipass(t)
	c := new(recordingClient)
	l := testLease()
	if err := runLease(ctx, c, m, "arm64", l, func(Status) {}, allowLaunch); err != nil {
		t.Fatal(err)
	}
	if len(c.stages) != 2 || c.stages[0] != protocol.VMCreated || c.stages[1] != protocol.RunnerStarting {
		t.Fatal(c.stages)
	}
	if _, err := m.cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	c.failure = errors.New("temporarily offline")
	if err := sendReceipt(ctx, c, dir); err == nil {
		t.Fatal("lost acknowledgement")
	}
	var pending string
	if err := store.Load(receiptPath(dir), &pending); err != nil || pending != l.ID {
		t.Fatalf("durable pending id = %q, err %v", pending, err)
	}
	c.failure = nil
	if err := sendReceipt(ctx, c, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(receiptPath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("receipt survived acknowledgement")
	}
	if len(c.stages) != 4 || c.stages[2] != protocol.VMDeleted || c.stages[3] != protocol.VMDeleted {
		t.Fatal(c.stages)
	}
}
func TestAbsentUnlaunchedVMDoesNotProveDeletion(t *testing.T) {
	ctx := context.Background()
	m, dir := fakeMultipass(t)
	i, err := m.prepare(ctx, "unused-lease")
	if err != nil {
		t.Fatal(err)
	}
	i.Created = time.Now().Add(-time.Hour)
	if err = store.Save(m.journal(), i); err != nil {
		t.Fatal(err)
	}
	if id, err := m.cleanup(ctx); err != nil || id != i.Lease {
		t.Fatalf("failed to settle missing launch: %s %v", id, err)
	}
	if _, err = os.Stat(receiptPath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unlaunched VM marked deleted")
	}
}

func TestRunningListenerDistinguishesInterruptedHostFromCommandFailure(t *testing.T) {
	for _, mode := range []string{"host-stopped", "vm-stopped", "command-failed", "reconnected"} {
		t.Run(mode, func(t *testing.T) {
			m, dir := fakeMultipass(t)
			m.bin = filepath.Join(dir, "listener-test")
			const script = `#!/bin/sh
cd "$FAKE_MULTIPASS_DIR" || exit 2
case "$*" in
*"/usr/local/lib/local-ci-control submit")
    echo start >> started
    if [ "$LISTENER_CASE" = host-stopped ]; then exec sleep 30; fi
    if [ "$LISTENER_CASE" = vm-stopped ]; then touch suspended; fi
    exit 255 ;;
*"/usr/local/lib/local-ci-control status")
    if [ "$LISTENER_CASE" = vm-stopped ]; then exit 255; fi
    cat marker
    if [ "$LISTENER_CASE" = command-failed ]; then echo failed; exit 0; fi
    if [ ! -f complete ]; then touch observed; echo activating; else echo active; fi
    exit 0 ;;
"list --format json")
    if [ -f suspended ]; then
        printf '{"list":[{"name":"%s","state":"Suspended"}]}' "$(cat name)"
        exit 0
    fi ;;
"start "*) rm -f suspended; exit 0 ;;
esac
exec "$FAKE_MULTIPASS_DIR/multipass" "$@"
`
			if err := os.WriteFile(m.bin, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("LISTENER_CASE", mode)
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			c := new(recordingClient)
			lease := testLease()
			done := make(chan error, 1)
			go func() { done <- runLease(ctx, c, m, "arm64", lease, func(Status) {}, allowLaunch) }()
			for {
				if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
					break
				}
				select {
				case <-ctx.Done():
					t.Fatal("listener failed to start")
				case <-time.After(10 * time.Millisecond):
				}
			}
			if mode == "host-stopped" {
				cancel()
			}
			if mode == "reconnected" {
				for {
					if _, err := os.Stat(filepath.Join(dir, "observed")); err == nil {
						break
					}
					select {
					case <-ctx.Done():
						t.Fatal("never observed service after transport loss")
					case <-time.After(10 * time.Millisecond):
					}
				}
				var current intent
				if err := store.Load(m.journal(), &current); err != nil || !current.RunnerExecuting {
					t.Fatalf("lost the running VM journal: %+v %v", current, err)
				}
				if err := os.WriteFile(filepath.Join(dir, "complete"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := <-done; (err == nil) != (mode == "reconnected") {
				t.Fatalf("unexpected listener result: %v", err)
			}
			starts, err := os.ReadFile(filepath.Join(dir, "started"))
			if err != nil || string(starts) != "start\n" {
				t.Fatalf("expected exactly one submission, got %q, %v", starts, err)
			}
			want := []string{protocol.VMCreated, protocol.RunnerStarting}
			interrupted := mode == "host-stopped" || mode == "vm-stopped"
			if interrupted {
				want = append(want, protocol.RunnerInterrupted)
			}
			if !slices.Equal(c.stages, want) {
				t.Fatalf("listener stages %v, want %v", c.stages, want)
			}
			if _, err := m.cleanup(context.Background()); err != nil {
				t.Fatal(err)
			}
			// A process reopening this state can resend the interruption even
			// if the host was offline during the original report.
			if err := RetryReceipt(context.Background(), c, dir); err != nil {
				t.Fatal(err)
			}
			if interrupted {
				want = append(want, protocol.RunnerInterrupted)
			}
			want = append(want, protocol.VMDeleted)
			if !slices.Equal(c.stages, want) {
				t.Fatalf("recovery stages %v, want %v", c.stages, want)
			}
		})
	}
}

func TestUnreachableRunnerServiceExhaustsGrace(t *testing.T) {
	m, dir := fakeMultipass(t)
	i, err := m.prepare(context.Background(), "lost-control")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.launch(context.Background(), i, testLease()); err != nil {
		t.Fatal(err)
	}
	// A different ownership marker cannot vouch for the original listener.
	m.bin = filepath.Join(dir, "wrong-guest")
	const script = `#!/bin/sh
case "$*" in
*"/usr/local/lib/local-ci-control status")
  printf 'other-owner\nactive\n'; exit 0 ;;
esac
exec "$FAKE_MULTIPASS_DIR/multipass" "$@"
`
	if err := os.WriteFile(m.bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := m.waitForListener(ctx, i, 5*time.Millisecond, 100*time.Millisecond); !errors.Is(err, errListenerUnreachable) {
		t.Fatalf("unverified completion: %v", err)
	}
}

type legacyProgressClient struct{ recordingClient }

func (c *legacyProgressClient) ReportProgress(ctx context.Context, lease, stage string) error {
	if stage == protocol.RunnerInterrupted {
		return rejected(400)
	}
	return c.recordingClient.ReportProgress(ctx, lease, stage)
}

func TestInterruptionReceiptOnOlderCoordinator(t *testing.T) {
	dir := t.TempDir()
	for _, path := range []string{receiptPath(dir), interruptionPath(dir)} {
		if err := store.Save(path, "aborted"); err != nil {
			t.Fatal(err)
		}
	}
	c := new(legacyProgressClient)
	for range 2 {
		if err := RetryReceipt(context.Background(), c, dir); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(c.stages, []string{protocol.VMDeleted}) {
		t.Fatalf("legacy coordinator received %v", c.stages)
	}
	if _, err := os.Stat(interruptionPath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unsupported stage prevented recovery")
	}
}
func TestPurgeCommandMustBeFollowedByVerifiedAbsence(t *testing.T) {
	ctx := context.Background()
	m, dir := fakeMultipass(t)
	i, err := m.prepare(ctx, "must-disappear")
	if err != nil {
		t.Fatal(err)
	}
	if err = m.launch(ctx, i, testLease()); err != nil {
		t.Fatal(err)
	}
	// The CLI acknowledges the purge while its inventory still lists the guest.
	wrapper := filepath.Join(dir, "deferred-purge")
	body := "#!/bin/sh\nif [ \"$1\" = delete ]; then exit 0; fi\nexec \"$FAKE_MULTIPASS_DIR/multipass\" \"$@\"\n"
	if err = os.WriteFile(wrapper, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	m.bin = wrapper
	if _, err = m.cleanup(ctx); err == nil {
		t.Fatal("active VM acknowledged as purged")
	}
	if _, err = os.Stat(receiptPath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("premature purge receipt")
	}
	if _, err = os.Stat(m.journal()); err != nil {
		t.Fatal("lost recovery journal")
	}
	// After a restart, an ownership-verified purge intent plus confirmed absence
	// recovers the receipt even if the daemon completed asynchronously.
	if err = os.Remove(filepath.Join(dir, "name")); err != nil {
		t.Fatal(err)
	}
	if _, err = m.cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	var receipt string
	if err = store.Load(receiptPath(dir), &receipt); err != nil || receipt != i.Lease {
		t.Fatalf("missing recovered receipt: %q %v", receipt, err)
	}
}
