package deviceapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rx1223/sparemill/internal/protocol"
)

type testScheduler struct {
	owner    string
	released bool
}

var invalid = errors.New("invalid lease")

func (*testScheduler) DeviceReported() error { return nil }

func (s *testScheduler) Claim(_ context.Context, device string, cpus, mem int, arch string) (*protocol.Lease, error) {
	if s.owner != "" || arch != "arm64" || cpus < 2 || mem < 2048 {
		return nil, nil
	}
	s.owner = device
	return &protocol.Lease{ID: "one", CPUs: 2, MemoryMiB: 2048, JITConfig: "test config"}, nil
}
func (s *testScheduler) Renew(_ context.Context, device, id string) error {
	if device != s.owner || id != "one" {
		return invalid
	}
	return nil
}
func (s *testScheduler) Finish(ctx context.Context, device, id string) error {
	if err := s.Renew(ctx, device, id); err != nil {
		return err
	}
	s.released = true
	return nil
}

func TestDeviceLifecycle(t *testing.T) {
	r, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	scheduler := new(testScheduler)
	srv := httptest.NewServer(Handler(r, scheduler, invalid))
	defer srv.Close()
	c, err := NewClient(srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	code := testPairingCode(t, r)
	token, err := c.Pair(ctx, "design Mac", code)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Pair(ctx, "another Mac", code); err == nil {
		t.Fatal("invitation reused")
	}
	c.token = token
	if l, err := c.Claim(ctx, 2, 1024, "arm64"); err != nil || l != nil {
		t.Fatalf("capacity admission: %v", err)
	}
	l, err := c.Claim(ctx, 2, 2048, "arm64")
	if err != nil || l == nil || l.ID != "one" {
		t.Fatalf("claim: %v", err)
	}
	second, err := c.Pair(ctx, "second Mac", testPairingCode(t, r))
	if err != nil {
		t.Fatal(err)
	}
	other, _ := NewClient(srv.URL, second)
	if other.Finish(ctx, l.ID) == nil {
		t.Fatal("another device could finish the lease")
	}
	if err = c.Renew(ctx, l.ID); err != nil {
		t.Fatal(err)
	}
	if err = c.Finish(ctx, l.ID); err != nil || !scheduler.released {
		t.Fatalf("finish: %v", err)
	}
	if _, err = r.Revoke(scheduler.owner); err != nil {
		t.Fatal(err)
	}
	if c.Renew(ctx, l.ID) == nil {
		t.Fatal("revoked client accepted")
	}
}
func TestRemoteEndpointRequiresTLS(t *testing.T) {
	for _, addr := range []string{"http://tailnet.internal", "https://a:b@example.com", "https://example.com/admin", "file:///tmp/config"} {
		if _, err := NewClient(addr, "secret"); err == nil {
			t.Errorf("accepted %s", addr)
		}
	}
}
func TestDeviceNeverForwardsCredentialOnRedirect(t *testing.T) {
	called := false
	destination := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer destination.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, destination.URL, 307) }))
	defer origin.Close()
	c, _ := NewClient(origin.URL, "device-token")
	if c.Renew(context.Background(), "lease") == nil || called {
		t.Fatal("followed redirect")
	}
}

func testPairingCode(t *testing.T, r *Registry) string {
	t.Helper()
	_, codes, err := r.IssueInvitations([]string{""}, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	return codes[0].Code
}
