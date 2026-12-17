package apps

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

func pairPoolDevice(t *testing.T, h *repositoryHub, endpoint string) (*deviceapi.Client, string) {
	t.Helper()
	client, err := deviceapi.NewClient(endpoint, "")
	requireOK(t, err)
	// Identical names are deliberate. Only the pairing ID grants access.
	token, err := client.Pair(context.Background(), "Test Mac", testPairingCode(t, h.reg))
	requireOK(t, err)
	client, err = deviceapi.NewClient(endpoint, token)
	requireOK(t, err)
	devices := h.reg.List()
	return client, devices[len(devices)-1].ID
}

func createTestPool(t *testing.T, h *repositoryHub, name string, ids ...string) string {
	t.Helper()
	requireOK(t, h.poolAction("pool-save", map[string]string{"name": name, "devices": strings.Join(ids, ",")}))
	pools := h.poolViews()
	return pools[len(pools)-1].ID
}

func assignTestPool(t *testing.T, h *repositoryHub, repo, id string) {
	t.Helper()
	requireOK(t, h.poolAction("pool-assign", map[string]string{"id": repo, "pool_id": id}))
}

func TestRunnerPoolEnforcesClaimsAndDrainsExistingLease(t *testing.T) {
	ctx := context.Background()
	dir, api := multiFixture(t, false)
	h := openMulti(t, dir)
	first := h.current()
	if first.assignedPool().ID != allDevices {
		t.Fatal("changed a legacy repository's access")
	}
	requireOK(t, h.addWithPool(ctx, "org/first", "pat", "org/second", "", "fixture-second", ""))
	if h.current().assignedPool().ID != noDevices {
		t.Fatal("new repository allowed devices without an explicit assignment")
	}
	q := adminRequest(t, h.current(), "GET", "/cli/queue", "", 200)
	if job := q["jobs"].([]any)[0].(map[string]any); job["reason"] != errPoolEmpty.Error() {
		t.Fatal("an unassigned repository should prompt for a pool before learning an architecture", job)
	}
	server := httptest.NewServer(first.deviceHandler())
	defer server.Close()
	a, idA := pairPoolDevice(t, h, server.URL)
	b, idB := pairPoolDevice(t, h, server.URL)
	outsider, idC := pairPoolDevice(t, h, server.URL)
	poolA := createTestPool(t, h, "Team A", idA)
	poolB := createTestPool(t, h, "Team B", idB)
	assignTestPool(t, h, "org/first", poolA)
	assignTestPool(t, h, "org/second", poolB)
	if lease, err := outsider.Claim(ctx, 2, 3072, "arm64"); err != nil || lease != nil {
		t.Fatal("unlisted paired device received a job", err)
	}
	if lease, err := first.Claim(ctx, idC, 2, 2048, "arm64"); err != nil || lease != nil || api.registered.Load() != 0 {
		t.Fatal("policy was checked after minting a JIT credential", err)
	}
	leaseA, err := a.Claim(ctx, 2, 3072, "arm64")
	requireOK(t, err)
	leaseB, err := b.Claim(ctx, 2, 3072, "arm64")
	requireOK(t, err)
	if leaseA == nil || leaseA.JITConfig != "jit-first" || leaseB == nil || leaseB.JITConfig != "jit-second" {
		t.Fatal("repository assignment crossed a pool boundary")
	}
	counts := first.deviceAssignments(first.engine)
	if counts[idA] != 1 || counts[idB] != 1 || counts[idC] != 0 {
		t.Fatal("revocation preview did not count leases on separate repositories by device ID", counts)
	}
	if menu := h.MenuState(); menu.ActiveWork != 2 || !strings.Contains(menu.Detail, "当前仓库 1 项 · 所有仓库 2 项") {
		t.Fatal("menu did not distinguish selected and total assignments", menu)
	}
	requireOK(t, h.poolAction("pool-save", map[string]string{"id": poolA, "name": "Team A", "devices": ""}))
	assignTestPool(t, h, "org/second", noDevices)
	for client, lease := range map[*deviceapi.Client]*protocol.Lease{a: leaseA, b: leaseB} {
		requireOK(t, client.Renew(ctx, lease.ID))
		requireOK(t, client.ReportProgress(ctx, lease.ID, protocol.VMDeleted))
		requireOK(t, client.Finish(ctx, lease.ID))
		if next, err := client.Claim(ctx, 2, 3072, "arm64"); next != nil || err != nil {
			t.Fatal("withdrawn member received new work", err)
		}
	}
	if counts := first.deviceAssignments(first.engine); len(counts) != 0 {
		t.Fatal("finished jobs appear in revocation preview", counts)
	}
	server.Close()
	h.close()
	h = openMulti(t, dir)
	// Finished leases are reaped asynchronously on the next maintenance tick
	// or immediately after reopening a profile.
	deadline := time.Now().Add(2 * time.Second)
	for api.deleted.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if api.registered.Load() != 2 || api.deleted.Load() != 2 {
		t.Fatalf("registrations = %d, cleanups = %d", api.registered.Load(), api.deleted.Load())
	}
	if len(h.reg.List()) != 3 || h.snapshot().find("org/first").PoolID != poolA || h.snapshot().find("org/second").PoolID != noDevices {
		t.Fatal("restart lost pairings or repository scope")
	}
	if eligible := h.snapshot().find("org/first").panel.eligibleDevices(time.Now()); len(eligible) != 0 {
		t.Fatal("empty pool became unrestricted after restart")
	}
	for _, id := range []string{idA, idB, idC} {
		if lease, err := h.Claim(ctx, id, 2, 3072, "arm64"); lease != nil || err != nil || api.registered.Load() != 2 {
			t.Fatal("restart lost admission policy", err)
		}
	}
}

func TestRunnerPoolRejectsStaleChangesAndRevokedIdentities(t *testing.T) {
	dir, _ := multiFixture(t, false)
	h := openMulti(t, dir)
	server := httptest.NewServer(h.current().deviceHandler())
	defer server.Close()
	_, id := pairPoolDevice(t, h, server.URL)
	pool := createTestPool(t, h, "Build", id)
	assignTestPool(t, h, "org/first", pool)
	for _, bad := range []map[string]string{
		{"name": " Build ", "devices": id}, {"name": "all", "devices": id}, {"name": "No Devices", "devices": id},
		{"name": "build", "devices": ""}, {"name": "Other", "devices": "unpaired"}, {"name": "Other", "devices": id + "," + id},
		{"name": "Other", "id": pool}, {"name": "Updated", "devices": "", "id": pool, "previous_devices": ""},
		{"name": "Updated", "devices": "", "id": pool, "previous_name": "stale"},
	} {
		if h.poolAction("pool-save", bad) == nil {
			t.Fatal("accepted invalid pool change", bad)
		}
	}
	for _, bad := range []map[string]string{
		{"id": "org/first", "pool_id": ""}, {"id": "org/first", "pool_id": "missing"}, {"pool_id": allDevices},
		{"id": "org/first", "pool_id": allDevices, "previous_pool_id": noDevices},
	} {
		if h.poolAction("pool-assign", bad) == nil {
			t.Fatal("accepted invalid or stale assignment", bad)
		}
	}
	if h.poolAction("pool-delete", map[string]string{"id": pool}) == nil || !h.current().assignedPool().Contains(id) {
		t.Fatal("deletion should require reassignment first")
	}
	_, err := h.reg.Revoke(id)
	requireOK(t, err)
	_, replacement := pairPoolDevice(t, h, server.URL)
	if len(h.poolViews()[0].Devices) != 0 || h.current().assignedPool().Contains(replacement) {
		t.Fatal("new pairing inherited revoked membership")
	}
	requireOK(t, h.poolAction("pool-save", map[string]string{"name": "Renamed", "id": pool, "devices": replacement, "previous_name": "Build", "previous_devices": ""}))
	other := createTestPool(t, h, "Shared", replacement)
	if !h.poolViews()[0].Contains(replacement) || !h.poolViews()[1].Contains(replacement) {
		t.Fatal("a device must be allowed to join multiple pools")
	}
	assignTestPool(t, h, "org/first", other)
	requireOK(t, h.poolAction("pool-delete", map[string]string{"id": pool}))
	if got := h.poolViews(); len(got) != 1 || got[0].ID != other {
		t.Fatal("removed the wrong pool")
	}
}

func TestRunnerPoolRecommendationsQueueAndSmoke(t *testing.T) {
	dir, _ := multiFixture(t, false)
	path := filepath.Join(dir, "settings.json")
	var old savedConfiguration
	requireOK(t, store.Load(path, &old))
	old.DefaultArch = ""
	requireOK(t, store.Save(path, old))
	h := openMulti(t, dir)
	c := h.current()
	server := httptest.NewServer(c.deviceHandler())
	defer server.Close()
	a, id := pairPoolDevice(t, h, server.URL)
	b, _ := pairPoolDevice(t, h, server.URL)
	p := createTestPool(t, h, "Restricted", id)
	assignTestPool(t, h, "org/first", p)
	report := func(d *deviceapi.Client, arch string) {
		requireOK(t, d.Heartbeat(context.Background(), protocol.Heartbeat{
			Offer: protocol.Offer{Arch: arch, CPUs: 4, MemoryMiB: 8192}, State: "available", CapacityKnown: true,
		}))
	}
	report(b, "x64")
	if c.statusReport()["default_arch"] != "" {
		t.Fatal("unlisted device set the default architecture")
	}
	report(a, "arm64")
	if c.statusReport()["default_arch"] != "arm64" || len(c.eligibleDevices(time.Now())) != 1 {
		t.Fatal("eligible device did not set the default architecture")
	}
	if err := c.startSmoke(context.Background(), "x64"); err == nil || !strings.Contains(err.Error(), "Runner 池") {
		t.Fatal("smoke test counted a device outside the pool", err)
	}
	assignTestPool(t, h, "org/first", noDevices)
	q := adminRequest(t, c, "GET", "/cli/queue", "", 200)
	job := q["jobs"].([]any)[0].(map[string]any)
	if job["reason"] != errPoolEmpty.Error() || job["action_url"] != "/#runner-pools" {
		t.Fatal("queue reported ineligible capacity", job)
	}
	for _, arch := range []string{"auto", "arm64"} {
		if err := c.startSmoke(context.Background(), arch); !errors.Is(err, errPoolEmpty) {
			t.Fatal("submitted an unrunnable smoke test", err)
		}
	}
	if len(h.poolViews()) != 1 || len(c.reg.List()) != 2 || c.statusReport()["default_arch"] != "arm64" {
		t.Fatal("assignment changed pool inventory, pairing or existing settings")
	}
}

func TestRunnerPoolWriteFailureDoesNotChangePolicy(t *testing.T) {
	dir, _ := multiFixture(t, false)
	h := openMulti(t, dir)
	id := createTestPool(t, h, "Before")
	assignTestPool(t, h, "org/first", id)
	path := filepath.Join(dir, "settings.json")
	requireOK(t, os.Rename(path, path+".old"))
	requireOK(t, os.Mkdir(path, 0700))
	if h.poolAction("pool-save", map[string]string{"name": "After", "id": id, "devices": ""}) == nil ||
		h.poolAction("pool-assign", map[string]string{"id": "org/first", "pool_id": allDevices}) == nil {
		t.Fatal("reported a successful save after rename failure")
	}
	if p := h.current().assignedPool(); p.ID != id || p.Name != "Before" || p.Contains("any") {
		t.Fatal("save failure changed live policy")
	}
}
