package apps

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/githubapp"
	"github.com/rx1223/sparemill/internal/protocol"
)

func checkCoordinatorDrain(t *testing.T, h *repositoryHub, count int, ready bool) {
	t.Helper()
	if active, ok := h.UpdateDrain(true); active != count || ok != ready {
		t.Fatalf("update has %d active, ready=%v; want %d, ready=%v", active, ok, count, ready)
	}
}

func TestCoordinatorUpdateIdleAndRestore(t *testing.T) {
	ctx := context.Background()
	dir, api := multiFixture(t, false)
	h := openMulti(t, dir)
	requireOK(t, h.addWithPool(ctx, "org/first", "pat", "org/second", "", "fixture-second", allDevices))
	requireOK(t, h.change("org/first", "pause"))
	srv := httptest.NewServer(h.current().deviceHandler())
	defer srv.Close()
	client, id := pairPoolDevice(t, h, srv.URL)
	requireOK(t, client.Heartbeat(ctx, protocol.Heartbeat{State: "available", CapacityKnown: true, Offer: protocol.Offer{CPUs: 4, MemoryMiB: 4096, Arch: "arm64"}}))
	path := filepath.Join(dir, "settings.json")
	before, err := os.ReadFile(path)
	requireOK(t, err)
	checkCoordinatorDrain(t, h, 0, true)
	if lease, err := client.Claim(ctx, 2, 3072, "arm64"); err != nil || lease != nil || api.registered.Load() != 0 {
		t.Fatal("accepted new work during update", err)
	}
	if _, err := h.current().startSmokeRun(ctx, "auto"); !errors.Is(err, errUpdatePending) {
		t.Fatal("accepted smoke dispatch", err)
	}
	if _, err := h.onboard.startRegistration(ctx, pendingRegistration{AccountType: "personal"}, githubapp.RegistrationOptions{}); !errors.Is(err, errUpdatePending) {
		t.Fatal("accepted new GitHub setup", err)
	}
	checkCoordinatorDrain(t, h, 0, true)
	srv.Close()
	h.close()
	h = openMulti(t, dir)
	after, err := os.ReadFile(path)
	requireOK(t, err)
	if !bytes.Equal(before, after) || !h.snapshot().find("org/first").Paused || h.current().settings.Repository != "org/second" || !h.reg.HasDevice(id) {
		t.Fatal("restart changed repository settings, pause state, selection or pairing")
	}
	lease, err := h.Claim(ctx, id, 2, 3072, "arm64")
	requireOK(t, err)
	if lease == nil || lease.JITConfig != "jit-second" {
		t.Fatal("did not resume the original active repository after restart")
	}
}

// Block GitHub while the first device is requesting a job but has no lease.
// Use the real device handlers and journals; only GitHub is simulated.
func TestCoordinatorUpdateWaitsForClaimsAndEveryRepository(t *testing.T) {
	ctx := context.Background()
	dir, api := multiFixture(t, false)
	prior := http.DefaultTransport
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	block := sync.OnceFunc(func() { close(entered); <-release })
	http.DefaultTransport = monitorTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/repos/org/first/actions/runs/44/jobs" {
			block()
		}
		return prior.RoundTrip(r)
	})
	h := openMulti(t, dir)
	requireOK(t, h.addWithPool(ctx, "org/first", "pat", "org/second", "", "fixture-second", allDevices))
	// Control when the 30-second registration cleanup tick occurs.
	maintain := func(start bool) {
		for _, row := range h.snapshot().Repositories {
			c := row.panel
			c.mu.Lock()
			if start {
				c.startMaintain()
			} else {
				c.stopMaintain()
			}
			c.mu.Unlock()
		}
	}
	maintain(false)
	srv := httptest.NewServer(h.current().deviceHandler())
	defer srv.Close()
	defer unblock()
	a, _ := pairPoolDevice(t, h, srv.URL)
	b, _ := pairPoolDevice(t, h, srv.URL)
	standby, _ := pairPoolDevice(t, h, srv.URL)
	type result struct {
		lease *protocol.Lease
		err   error
	}
	done := make(chan result, 1)
	go func() {
		l, err := a.Claim(ctx, 2, 3072, "arm64")
		done <- result{l, err}
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("first claim never reached GitHub")
	}
	checkCoordinatorDrain(t, h, 0, false)
	if next, err := b.Claim(ctx, 2, 3072, "arm64"); next != nil || err != nil {
		t.Fatal("admitted another claim", err)
	}
	unblock()
	first := <-done
	requireOK(t, first.err)
	if first.lease == nil || first.lease.JITConfig != "jit-first" {
		t.Fatal("interrupted in-flight claim")
	}
	checkCoordinatorDrain(t, h, 1, false)
	// Cancelling a pending update should restore admission immediately.
	h.UpdateDrain(false)
	second, err := b.Claim(ctx, 2, 3072, "arm64")
	requireOK(t, err)
	if second == nil || second.JITConfig != "jit-second" {
		t.Fatal("failed to restore admission after cancellation")
	}
	checkCoordinatorDrain(t, h, 2, false)
	if next, err := standby.Claim(ctx, 2, 3072, "arm64"); next != nil || err != nil || api.registered.Load() != 2 {
		t.Fatal("new claim during drain", err)
	}
	for i, job := range []struct {
		client *deviceapi.Client
		id     string
	}{{b, second.ID}, {a, first.lease.ID}} {
		requireOK(t, job.client.Renew(ctx, job.id))
		requireOK(t, job.client.ReportProgress(ctx, job.id, protocol.VMDeleted))
		requireOK(t, job.client.Finish(ctx, job.id))
		// After the visible repository finishes, the other one is still live.
		// After both finish, registration cleanup still needs to run.
		checkCoordinatorDrain(t, h, 1-i, false)
	}
	maintain(true)
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		if _, ready := h.UpdateDrain(true); ready {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	checkCoordinatorDrain(t, h, 0, true)
	if api.deleted.Load() != 2 {
		t.Fatal("restart allowed before unregistering both temporary runners")
	}
}

func TestCoordinatorUpdateWaitsForSetup(t *testing.T) {
	dir, _ := multiFixture(t, false)
	h := openMulti(t, dir)
	for _, c := range []*control{h.current(), h.onboard} {
		c.mu.Lock()
		c.setup = &appSetup{stage: "creating", until: time.Now().Add(time.Minute)}
		c.mu.Unlock()
		checkCoordinatorDrain(t, h, 0, false)
		requireOK(t, c.cancelSetup())
		checkCoordinatorDrain(t, h, 0, true)
		h.UpdateDrain(false)
	}
}
