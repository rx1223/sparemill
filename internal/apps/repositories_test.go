package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/appsecret"
	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

// Two repositories deliberately use identical numeric job and runner IDs.
type multiGitHub struct {
	registered, deleted atomic.Int32
	broken              atomic.Bool
}

func multiFixture(t *testing.T, app bool) (string, *multiGitHub) {
	t.Helper()
	dir := t.TempDir()
	old := http.DefaultTransport
	fixture := &multiGitHub{}
	settings := coordinator.Settings{Repository: "org/first", AuthMode: "pat", GitHubToken: "fixture-first", CPUs: 2, MemoryMiB: 2048, DefaultArch: "arm64", AutoRetryRunnerLoss: true}
	if app {
		api := mockAppFlow(t)
		settings.GitHubApp = &coordinator.AppInstallation{AppID: 47, InstallationID: 61, Slug: "sparemill-fixture", KeyRef: strings.Repeat("a", 32)}
		settings.AuthMode = "app"
		if err := appsecret.Save(dir, settings.GitHubApp.KeyRef, api.key); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Save(filepath.Join(dir, "settings.json"), savedConfiguration{Settings: settings, SchemaVersion: 1}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { http.DefaultTransport = old })
	http.DefaultTransport = monitorTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() == "127.0.0.1" {
			return old.RoundTrip(r)
		}
		if r.URL.Host != "api.github.com" {
			return nil, fmt.Errorf("unexpected host")
		}
		w := httptest.NewRecorder()
		auth := r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/app/installations/61/access_tokens":
			var body struct {
				Repositories []string
				Permissions  map[string]string
			}
			if !strings.HasPrefix(auth, "Bearer eyJ") || json.NewDecoder(r.Body).Decode(&body) != nil {
				return nil, fmt.Errorf("expected App JWT")
			}
			scope := "list"
			if len(body.Repositories) == 1 {
				scope = body.Repositories[0]
				if body.Permissions != nil && (len(body.Permissions) != 3 || body.Permissions["actions"] != "write" || body.Permissions["administration"] != "write" || body.Permissions["metadata"] != "read") {
					return nil, fmt.Errorf("unexpected permissions")
				}
			} else if body.Permissions["metadata"] != "read" {
				return nil, fmt.Errorf("unscoped token")
			}
			permissions, _ := json.Marshal(body.Permissions)
			w.WriteHeader(201)
			fmt.Fprintf(w, `{"token":"scoped-%s","permissions":%s,"expires_at":%q}`, scope, permissions, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case "/installation/repositories":
			if auth != "Bearer scoped-list" {
				return nil, fmt.Errorf("unexpected listing credential")
			}
			fmt.Fprint(w, `{"total_count":4,"repositories":[{"private":true,"visibility":"private","full_name":"org/first"},{"private":true,"visibility":"private","full_name":"org/second"},{"private":true,"visibility":"private","full_name":"org/third"},{"private":false,"visibility":"public","full_name":"org/public"}]}`)
		default:
			name, path, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/repos/org/"), "/")
			prefix := "fixture-"
			if app {
				prefix = "scoped-"
			}
			if auth != "Bearer "+prefix+name {
				t.Error("cross-repository credential")
				w.WriteHeader(403)
				break
			}
			if name == "third" && fixture.broken.Load() {
				w.WriteHeader(403)
				break
			}
			switch r.Method + " " + path {
			case "GET ":
				fmt.Fprintf(w, `{"private":true,"visibility":"private","default_branch":"main","full_name":"org/%s"}`, name)
			case "GET actions/runs":
				if r.URL.Query().Get("status") == "queued" {
					fmt.Fprintf(w, `{"workflow_runs":[{"id":44,"name":"check","head_branch":"main","head_repository":{"full_name":"org/%s"},"event":"push"}]}`, name)
				} else {
					fmt.Fprint(w, `{"workflow_runs":[]}`)
				}
			case "GET actions/runs/44/jobs":
				fmt.Fprint(w, `{"jobs":[{"id":99,"status":"queued","name":"test","labels":["sparemill"]}]}`)
			case "GET actions/runners":
				fmt.Fprint(w, `{"runners":[]}`)
			case "POST actions/runners/generate-jitconfig":
				fixture.registered.Add(1)
				fmt.Fprintf(w, `{"runner":{"id":81},"encoded_jit_config":"jit-%s"}`, name)
			case "DELETE actions/runners/81":
				fixture.deleted.Add(1)
				w.WriteHeader(204)
			default:
				w.WriteHeader(404)
			}
		}
		return w.Result(), nil
	})
	return dir, fixture
}

func openMulti(t *testing.T, dir string) *repositoryHub {
	t.Helper()
	h, err := loadRepositories(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.close)
	return h
}
func requireOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestRepositoryBatchAccessAndAtomicity(t *testing.T) {
	dir, api := multiFixture(t, true)
	before, _ := os.ReadFile(filepath.Join(dir, "settings.json"))
	h := openMulti(t, dir)
	ctx := context.Background()
	repos, err := h.appRepositories(ctx, "org/first")
	requireOK(t, err)
	if strings.Join(repos, ",") != "org/second,org/third" {
		t.Fatalf("unexpected choices: %v", repos)
	}
	for _, bad := range []string{"org/first", "org/SECOND org/second", "org/public", "another/third", "org/unknown"} {
		if h.addWithPool(ctx, "org/first", "app", "", bad, "", allDevices) == nil {
			t.Fatal("accepted an unauthorized or duplicate repository")
		}
	}
	api.broken.Store(true)
	if h.addWithPool(ctx, "org/first", "app", "", "org/second\norg/third", "", allDevices) == nil {
		t.Fatal("partial batch accepted")
	}
	after, _ := os.ReadFile(filepath.Join(dir, "settings.json"))
	if len(h.snapshot().Repositories) != 1 || !bytes.Equal(before, after) {
		t.Fatal("failed check changed disk or memory")
	}
	api.broken.Store(false)
	_, err = h.DesktopAction(ctx, "connection-add", map[string]string{"auth_mode": "app", "id": "org/first", "repositories": "org/second\norg/third"}, "en")
	requireOK(t, err)
	rows := h.snapshot()
	if len(rows.Repositories) != 3 || rows.find("").Settings.Repository != "org/second" {
		t.Fatal("selection")
	}
	for _, r := range rows.Repositories[1:] {
		if r.Settings.GitHubToken != "" || r.Settings.GitHubApp == nil || r.Settings.AutoRetryRunnerLoss || r.panel.dir == dir {
			t.Fatal("inherited a PAT, opt-in retry policy, or journal")
		}
	}
	if _, err = h.DesktopAction(ctx, "smoke-run", map[string]string{"connection_id": "org/first"}, "en"); err == nil {
		t.Fatal("stale window dispatched into wrong repository")
	}
	requireOK(t, h.change("org/first", "disconnect"))
	h.close()
	h = openMulti(t, dir)
	if h.snapshot().find("org/first") != nil || len(h.snapshot().Repositories) != 2 {
		t.Fatal("disconnect did not persist")
	}
	if err := h.current().engine.Check(ctx); err != nil {
		t.Fatal("disconnect broke another App repository:", err)
	}
	status := h.current().statusReport()
	raw, _ := json.Marshal(status)
	for _, s := range []string{"fixture-first", "scoped-", "KeyRef", strings.Repeat("a", 32), "PRIVATE KEY"} {
		if bytes.Contains(raw, []byte(s)) {
			t.Fatal("status leaked credentials")
		}
	}
}

func TestRepositorySchedulingAcrossSwitchPauseDrainAndRestart(t *testing.T) {
	dir, api := multiFixture(t, false)
	ctx := context.Background()
	h := openMulti(t, dir)
	post := func(path, body string) {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/cli/"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(w, req)
		if w.Code != 200 || strings.Contains(w.Body.String(), "fixture-") {
			t.Fatalf("%s returned %d", path, w.Code)
		}
	}
	post("connection-add", `{"auth_mode":"pat","repository":"org/second","token":"fixture-second","pool_id":"all"}`)
	requireOK(t, h.change("org/first", "pause"))
	first := h.snapshot().find("org/first")
	if _, err := first.panel.startSmokeRun(ctx, "auto"); err == nil {
		t.Fatal("paused smoke accepted")
	}
	server := httptest.NewServer(h.current().deviceHandler())
	defer server.Close()
	client, _ := deviceapi.NewClient(server.URL, "")
	token, err := client.Pair(ctx, "Fixture Mac", testPairingCode(t, h.reg))
	requireOK(t, err)
	client, _ = deviceapi.NewClient(server.URL, token)
	var group sync.WaitGroup
	leases := make(chan *protocol.Lease, 12)
	for range 12 {
		group.Add(1)
		go func() {
			defer group.Done()
			lease, err := client.Claim(ctx, 2, 3072, "arm64")
			if err != nil {
				t.Error(err)
			}
			if lease != nil {
				leases <- lease
			}
		}()
	}
	group.Wait()
	close(leases)
	if len(leases) != 1 || api.registered.Load() != 1 {
		t.Fatalf("%d leases for one host and one offer", len(leases))
	}
	lease := <-leases
	if lease.JITConfig != "jit-second" || lease.Repository != "" {
		t.Fatal("paused repository got a job or private metadata on wire")
	}
	ev, ok := h.reg.Evidence(lease.ID)
	if !ok || ev.Repository != "org/second" {
		t.Fatal("missing attribution")
	}
	if report := first.panel.engine.JobReport(h.reg.LeaseHistory()); report.Unmatched != 0 {
		t.Fatal("cross-repository history")
	}
	post("connection", `{"id":"org/first","action":"switch"}`)
	requireOK(t, h.change("org/first", "resume"))
	requireOK(t, h.change("org/second", "disconnect"))
	first.panel.mu.Lock() // another repository is saving its GitHub settings
	renewed := make(chan error, 1)
	go func() { renewed <- client.Renew(ctx, lease.ID) }()
	select {
	case err := <-renewed:
		first.panel.mu.Unlock()
		requireOK(t, err)
	case <-time.After(2 * time.Second):
		first.panel.mu.Unlock()
		t.Fatal("renewal blocked by unrelated repository")
	}
	requireOK(t, h.change("org/second", "pause"))
	if row := h.snapshot().find("org/second"); row.Draining || !row.Paused {
		t.Fatal("cannot repair credentials without accepting jobs")
	}
	requireOK(t, h.change("org/second", "disconnect"))
	if !h.snapshot().find("org/second").Draining {
		t.Fatal("deleted live lease")
	}
	if other, err := client.Claim(ctx, 2, 3072, "arm64"); other != nil || err != nil {
		t.Fatal("other repository double booked host")
	}
	server.Close()
	h.close()
	h = openMulti(t, dir)
	if !h.snapshot().find("org/second").Draining || h.current().settings.Repository != "org/first" {
		t.Fatal("lost drain intent or selection")
	}
	server = httptest.NewServer(h.current().deviceHandler())
	defer server.Close()
	client, _ = deviceapi.NewClient(server.URL, token)
	requireOK(t, client.Renew(ctx, lease.ID))
	requireOK(t, client.ReportProgress(ctx, lease.ID, protocol.VMDeleted))
	requireOK(t, client.Finish(ctx, lease.ID))
	h.close()
	h = openMulti(t, dir)
	deadline := time.Now().Add(2 * time.Second)
	for h.snapshot().find("org/second") != nil && time.Now().Before(deadline) {
		requireOK(t, h.change("org/second", "finalize"))
		time.Sleep(10 * time.Millisecond)
	}
	if api.deleted.Load() != 1 || h.snapshot().find("org/second") != nil {
		t.Fatal("drain failed to remove registration and repository")
	}
	if len(h.reg.List()) != 1 {
		t.Fatal("lost pairing")
	}
	next, err := h.Claim(ctx, ev.DeviceID, 2, 2048, "arm64")
	requireOK(t, err)
	if next == nil || next.JITConfig != "jit-first" {
		t.Fatal("remaining repository did not receive next claim")
	}
}

func TestTrustedBranchesPerRepository(t *testing.T) {
	ctx := context.Background()
	dir, _ := multiFixture(t, true)
	h := openMulti(t, dir)
	check := func(repo string, want bool) {
		t.Helper()
		status := adminRequest(t, h.current(), "GET", "/cli/status", "", http.StatusOK)
		page := runnerRequest(h, "GET", "/", nil).Body.String()
		if status["repository"] != repo || status["trusted_branches"] != want || strings.Contains(page, `name="trustedBranches" checked`) != want {
			t.Fatalf("expected %s to show trusted branches = %v on CLI and web", repo, want)
		}
	}
	check("org/first", false)
	const cfg = `{"repository":"org/first","cpus":2,"memory_mib":2048`
	adminRequest(t, h.current(), "POST", "/cli/configure", cfg+`,"trusted_branches":true}`, http.StatusOK)
	adminRequest(t, h.current(), "POST", "/cli/configure", cfg+"}", http.StatusOK)
	check("org/first", true)
	requireOK(t, h.addWithPool(ctx, "org/first", "app", "", "org/second", "", allDevices))
	check("org/second", false)
	requireOK(t, h.change("org/first", "switch"))
	h.close()
	h = openMulti(t, dir)
	check("org/first", true)
	s := h.snapshot().find("org/first").Settings
	if !s.TrustedBranches || !s.AutoRetryRunnerLoss || s.DefaultArch != "arm64" || s.AuthMode != "app" || s.GitHubApp == nil || s.GitHubToken != "fixture-first" {
		t.Fatal("policy update failed to preserve repository or credential settings")
	}

	fields := map[string]string{"repository": "org/first", "connection_id": "org/first", "cpus": "2", "memory_mib": "2048", "trusted_branches": "invalid"}
	if _, err := h.DesktopAction(ctx, "configure", fields, "en"); err == nil {
		t.Fatal("malformed policy accepted")
	}
	check("org/first", true)
	fields["trusted_branches"] = "false"
	_, err := h.DesktopAction(ctx, "configure", fields, "en")
	requireOK(t, err)
	check("org/first", false)
	form := url.Values{"repository": {"org/first"}, "connection_id": {"org/first"}, "cpus": {"2"}, "memory": {"2048"}, "trustedBranches": {"on", "off"}}
	for _, enabled := range []bool{true, false} {
		if w := runnerRequest(h, "POST", "/settings", form); w.Code != http.StatusSeeOther {
			t.Fatalf("save trusted branches = %v returned %d", enabled, w.Code)
		}
		check("org/first", enabled)
		form.Set("trustedBranches", "off")
	}
}

func TestRepositoryLastDisconnectAndRebind(t *testing.T) {
	dir, _ := multiFixture(t, false)
	h := openMulti(t, dir)
	w := runnerRequest(h, "POST", "/connection", url.Values{"id": {"org/first"}, "action": {"disconnect"}})
	if w.Code != 303 || h.current().engine != nil {
		t.Fatal("failed to unbind")
	}
	h.close()
	h = openMulti(t, dir)
	if h.current().engine != nil {
		t.Fatal("old binding reappeared")
	}
	requireOK(t, h.current().apply(coordinator.Settings{Repository: "org/second", AuthMode: "pat", GitHubToken: "fixture-second", CPUs: 4, MemoryMiB: 4096}, true, nil))
	if h.current().settings.Repository != "org/second" || h.current().dir == dir {
		t.Fatal("did not isolate new repository")
	}
}

// Use the real Runner router, two independent Coordinator services, three
// repository engines and the actual device HTTP protocol. Only GitHub and
// the VM runtime are outside this test.
func TestRepositoryTwoHubsShareOneRunner(t *testing.T) {
	ctx := context.Background()
	dir, api := multiFixture(t, false)
	first := openMulti(t, dir)
	requireOK(t, first.addWithPool(ctx, "org/first", "pat", "org/second", "", "fixture-second", allDevices))
	alt := t.TempDir()
	requireOK(t, store.Save(filepath.Join(alt, "settings.json"), savedConfiguration{Settings: coordinator.Settings{Repository: "org/third", GitHubToken: "fixture-third", CPUs: 2, MemoryMiB: 2048, DefaultArch: "arm64"}, SchemaVersion: 1}))
	second := openMulti(t, alt)
	runner := &runnerApp{ctx: ctx, dir: t.TempDir(), phase: "share"}
	for _, h := range []*repositoryHub{first, second} {
		server := httptest.NewServer(h.current().deviceHandler())
		t.Cleanup(server.Close)
		requireOK(t, runner.pairTeam(ctx, server.URL, "Test Mac", testPairingCode(t, h.reg), true, ""))
	}
	router := &runnerRouter{app: runner}
	teams := runner.prefs.teams()
	for i, job := range []struct {
		owner, other *repositoryHub
		repo         string
	}{{first, second, "first"}, {second, first, "third"}, {first, second, "second"}} {
		l, err := router.Claim(ctx, 2, 3072, "arm64")
		requireOK(t, err)
		if l == nil || l.JITConfig != "jit-"+job.repo {
			t.Fatalf("job %d did not use expected repository %q", i, job.repo)
		}
		if i == 0 {
			requireOK(t, first.change("org/second", "switch"))
			requireOK(t, runner.connectionAction(teams[1].ID, "switch"))
		}
		if extra, err := router.Claim(ctx, 2, 3072, "arm64"); extra != nil || err != nil {
			t.Fatalf("second lease on busy host %d", i)
		}
		requireOK(t, router.Renew(ctx, l.ID))
		requireOK(t, router.ReportProgress(ctx, l.ID, protocol.VMCreated))
		requireOK(t, router.ReportProgress(ctx, l.ID, protocol.VMDeleted))
		requireOK(t, router.Finish(ctx, l.ID))
		_, id := leaseOwner(l.ID)
		ev, ok := job.owner.reg.Evidence(id)
		if !ok || ev.Repository != "org/"+job.repo || ev.VMDeletedAt.IsZero() {
			t.Fatalf("missing receipt in %s", job.repo)
		}
		if _, ok := job.other.reg.Evidence(id); ok {
			t.Fatal("receipt crossed team boundary")
		}
	}
	if api.registered.Load() != 3 {
		t.Fatal("expected exactly one JIT per job")
	}
}
