package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/appsecret"
	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

// Two owners use the same repository name. Both must complete the actual
// browser/manifest callback and installation discovery without an initial PAT.
func TestIndependentGitHubAppsFromEmptyProfile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	api := mockAppFlow(t)
	old := http.DefaultTransport
	http.DefaultTransport = monitorTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api.github.com" {
			return nil, fmt.Errorf("unexpected host")
		}
		w := httptest.NewRecorder()
		for i, owner := range []string{"north", "south"} {
			a, b := 70+i, 90+i
			switch r.URL.Path {
			case "/users/" + owner:
				fmt.Fprintf(w, `{"login":%q,"type":"Organization"}`, owner)
			case "/app-manifests/example-code-" + owner + "/conversions":
				w.WriteHeader(201)
				fmt.Fprintf(w, `{"id":%d,"slug":"example-%s","owner":{"login":%q},"pem":%q}`, a, owner, owner, api.key)
			case "/repos/" + owner + "/build/installation":
				if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer eyJ") {
					return nil, fmt.Errorf("missing signed JWT")
				}
				fmt.Fprintf(w, `{"id":%d,"app_id":%d,"app_slug":"example-%s","account":{"login":%q}}`, b, a, owner, owner)
			case fmt.Sprintf("/app/installations/%d/access_tokens", b):
				body, _ := io.ReadAll(r.Body)
				scope := "jobs"
				if bytes.Contains(body, []byte(`"metadata"`)) {
					scope = "list"
				} else if !bytes.Contains(body, []byte(`"repositories":["build"]`)) {
					return nil, fmt.Errorf("unscoped token")
				}
				w.WriteHeader(201)
				fmt.Fprintf(w, `{"token":"%s-%s","permissions":{"metadata":"read"},"expires_at":%q}`, owner, scope, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
			case "/installation/repositories":
				if r.Header.Get("Authorization") != "Bearer "+owner+"-list" {
					continue
				}
				fmt.Fprintf(w, `{"total_count":1,"repositories":[{"private":true,"visibility":"private","full_name":"%s/build"}]}`, owner)
			case "/repos/" + owner + "/build", "/repos/" + owner + "/build/actions/runs", "/repos/" + owner + "/build/actions/runners":
				if r.Header.Get("Authorization") != "Bearer "+owner+"-jobs" {
					return nil, fmt.Errorf("cross-owner token")
				}
				fmt.Fprintf(w, `{"private":true,"visibility":"private","full_name":"%s/build","default_branch":"main","workflow_runs":[],"runners":[]}`, owner)
			default:
				continue
			}
			return w.Result(), nil
		}
		return nil, fmt.Errorf("unexpected request")
	})
	t.Cleanup(func() { http.DefaultTransport = old })
	h := openMulti(t, dir)
	for i, owner := range []string{"north", "south"} {
		repo := owner + "/build"
		var start string
		if i == 0 {
			result, err := h.DesktopAction(ctx, "github-connect", map[string]string{"repository": repo}, "en")
			requireOK(t, err)
			start = result.(map[string]string)["url"]
		} else {
			w := runnerRequest(h, "POST", "/github-connect", url.Values{"repository": {repo}})
			if w.Code != 303 {
				t.Fatalf("start HTTP %d", w.Code)
			}
			start = w.Header().Get("Location")
		}
		w := runnerRequest(h, "GET", start, nil)
		form := regexp.MustCompile(`action="([^"]+)"`).FindStringSubmatch(w.Body.String())
		if w.Code != 200 || len(form) != 2 || !strings.Contains(form[1], "/organizations/"+owner+"/") {
			t.Fatal("missing scoped manifest")
		}
		endpoint, err := url.Parse(html.UnescapeString(form[1]))
		requireOK(t, err)
		state := endpoint.Query().Get("state")
		callback := "/github-app/return?code=example-code-" + owner + "&state=" + url.QueryEscape(state)
		w = runnerRequest(h, "GET", callback, nil)
		if state == "" || w.Code != 303 || w.Header().Get("Location") != "https://github.com/apps/example-"+owner+"/installations/new" {
			t.Fatalf("callback failed: %d", w.Code)
		}
		if runnerRequest(h, "GET", callback, nil).Code != 403 {
			t.Fatal("accepted duplicate callback")
		}
		deadline := time.Now().Add(3 * time.Second)
		for len(h.snapshot().Accounts) != i+1 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond * 5)
		}
		accounts, _, setup := h.current().managementViews()
		if len(accounts) != i+1 || accounts[i].Owner != owner || accounts[i].RepositoryCount != 0 || setup.Stage != "" || h.current().engine != nil {
			t.Fatalf("registration changed selected repository: %v", setup)
		}
	}
	h.close()
	h = openMulti(t, dir)
	accounts, _, _ := h.current().managementViews()
	if len(accounts) != 2 {
		t.Fatal("lost unbound installations")
	}
	page := runnerRequest(h, "GET", "/", nil)
	if page.Code != 200 || strings.Count(page.Body.String(), "data-app-repos") != 2 || !strings.Contains(page.Body.String(), "example-north") || !strings.Contains(page.Body.String(), "example-south") {
		t.Fatal("unbound App selectors missing from panel")
	}
	for i, a := range accounts {
		requireOK(t, h.verifyAccount(ctx, a.ID))
		other := accounts[1-i].Owner + "/build"
		if _, err := h.DesktopAction(ctx, "connection-add", map[string]string{"auth_mode": "app", "id": a.ID, "repositories": other}, "en"); err == nil {
			t.Fatal("cross-installation binding")
		}
		repo := a.Owner + "/build"
		w := runnerRequest(h, "POST", "/app-repositories", url.Values{"id": {a.ID}})
		if w.Code != 200 || !strings.Contains(w.Body.String(), repo) || strings.Contains(w.Body.String(), other) {
			t.Fatal("incorrect repository picker")
		}
		_, err := h.DesktopAction(ctx, "connection-add", map[string]string{"auth_mode": "app", "id": a.ID, "repositories": repo}, "en")
		requireOK(t, err)
		r := h.snapshot().find(repo)
		if r == nil || r.PoolID != noDevices || r.Settings.GitHubToken != "" || r.GitHubID != a.ID {
			t.Fatal("incorrect new repository defaults")
		}
	}
	requireOK(t, h.changeAccount(accounts[0].ID, "pause"))
	if !h.snapshot().find("north/build").panel.githubPaused || h.snapshot().find("south/build").panel.githubPaused {
		t.Fatal("pause crossed installation boundary")
	}
	requireOK(t, h.changeAccount(accounts[0].ID, "disconnect"))
	h.close()
	h = openMulti(t, dir)
	views, _, _ := h.current().managementViews()
	if len(views) != 1 || views[0].Owner != "south" || views[0].RepositoryCount != 1 || h.snapshot().find("north/build") != nil {
		t.Fatal("incorrect disconnect")
	}
	requireOK(t, h.current().engine.Check(ctx))
	if b, _ := json.Marshal(h.current().statusReport()); bytes.Contains(b, []byte("PRIVATE KEY")) || bytes.Contains(b, []byte("KeyRef")) || bytes.Contains(b, []byte("ticket=")) {
		t.Fatal("credential in status")
	}
}

func TestGitHubPauseDrainAndMigration(t *testing.T) {
	ctx := context.Background()
	dir, api := multiFixture(t, true)
	path := filepath.Join(dir, "settings.json")
	var old savedConfiguration
	requireOK(t, store.Load(path, &old))
	second := old.Settings
	second.Repository = "org/second"
	second.GitHubToken = ""
	requireOK(t, store.Save(path, repositorySet{SchemaVersion: 2, Selected: "legacy", Repositories: []repositorySlot{{Slot: "legacy", Settings: old.Settings}, {Slot: store.Secret(18), Settings: second, Paused: true}}}))
	before, _ := os.ReadFile(path)
	h := openMulti(t, dir)
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Fatal("startup modified schema 2")
	}
	views, _, _ := h.current().managementViews()
	if len(views) != 1 || views[0].RepositoryCount != 2 {
		t.Fatal("shared App was duplicated")
	}
	id := views[0].ID
	requireOK(t, h.changeAccount(id, "pause"))
	if _, err := h.appRepositories(ctx, id); err == nil {
		t.Fatal("paused connection listed new repositories")
	}
	if _, err := h.current().startSmokeRun(ctx, "auto"); err == nil {
		t.Fatal("smoke on paused account")
	}
	h.close()
	h = openMulti(t, dir)
	if !h.current().githubPaused || h.current().settings.GitHubToken != "fixture-first" || !h.current().settings.AutoRetryRunnerLoss {
		t.Fatal("migration lost PAT, pause or retry settings")
	}
	raw, _ := os.ReadFile(path)
	if bytes.Count(raw, []byte("KeyRef")) != 1 {
		t.Fatal("multiple copies of installation")
	}
	server := httptest.NewServer(h.current().deviceHandler())
	defer server.Close()
	c, _ := pairPoolDevice(t, h, server.URL)
	if l, err := c.Claim(ctx, 2, 3072, "arm64"); l != nil || err != nil || api.registered.Load() != 0 {
		t.Fatal("paused account admitted work")
	}
	requireOK(t, h.changeAccount(id, "resume"))
	if !h.snapshot().find("org/second").Paused {
		t.Fatal("resume undid repository pause")
	}
	l, err := c.Claim(ctx, 2, 3072, "arm64")
	requireOK(t, err)
	if l == nil || l.JITConfig != "jit-first" {
		t.Fatal("wrong lease")
	}
	requireOK(t, h.changeAccount(id, "disconnect"))
	if !h.snapshot().account(id).Draining {
		t.Fatal("prematurely removed live installation")
	}
	requireOK(t, c.Renew(ctx, l.ID))
	requireOK(t, c.ReportProgress(ctx, l.ID, protocol.VMDeleted))
	requireOK(t, c.Finish(ctx, l.ID))
	server.Close()
	h.close()
	h = openMulti(t, dir)
	deadline := time.Now().Add(2 * time.Second)
	for h.snapshot().account(id) != nil && time.Now().Before(deadline) {
		requireOK(t, h.changeAccount(id, "finalize"))
		time.Sleep(time.Millisecond * 10)
	}
	if h.snapshot().account(id) != nil || h.current().engine != nil || len(h.reg.List()) != 1 || api.deleted.Load() != 1 {
		t.Fatal("drain lost pairing or left registrations")
	}
	if _, err := appsecret.Load(dir, old.GitHubApp.KeyRef); err == nil {
		t.Fatal("orphan private key")
	}
}

func TestEmptyProfilePATAndUnknownPool(t *testing.T) {
	multiFixture(t, false)
	dir := t.TempDir()
	h := openMulti(t, dir)
	requireOK(t, h.addWithPool(context.Background(), "", "pat", "org/second", "", "fixture-second", ""))
	s := h.snapshot()
	if s.find("").PoolID != noDevices || len(s.Accounts) != 1 {
		t.Fatal("PAT first setup must not assign devices")
	}
	requireOK(t, h.changeAccount(s.Accounts[0].ID, "disconnect"))
	if len(h.snapshot().Accounts) != 0 {
		t.Fatal("PAT should not outlive repository")
	}
	h.close()
	bad := repositorySet{SchemaVersion: 3, Selected: "legacy", Repositories: []repositorySlot{{Slot: "legacy", Settings: coordinator.Settings{Repository: "org/first", AuthMode: "pat", GitHubToken: "fixture-first"}, GitHubID: "pat-legacy"}}, Accounts: []githubConnection{{ID: "pat-legacy", Anchor: "org/first"}}}
	requireOK(t, store.Save(filepath.Join(dir, "settings.json"), bad))
	if broken, err := loadRepositories(context.Background(), dir); err == nil {
		broken.close()
		t.Fatal("implicit all devices on missing schema 3 pool")
	}
}

// Keep the old request in flight while another window changes the account.
// Its late failure must not override the current connection's successful check.
func TestStaleAccountCheck(t *testing.T) {
	for _, change := range []string{"replace token", "remove repository", "verify again"} {
		t.Run(change, func(t *testing.T) {
			app := change != "replace token"
			dir, _ := multiFixture(t, app)
			transport := http.DefaultTransport
			var hold atomic.Bool
			entered, release := make(chan struct{}), make(chan struct{})
			http.DefaultTransport = monitorTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/repos/org/first/actions/runs" && r.URL.Query().Get("per_page") == "1" && hold.CompareAndSwap(true, false) {
					close(entered)
					select {
					case <-r.Context().Done():
						return nil, r.Context().Err()
					case <-release:
						return nil, errors.New("old verification failed")
					}
				}
				if r.Header.Get("Authorization") == "Bearer fixture-replacement" {
					r = r.Clone(r.Context())
					r.Header.Set("Authorization", "Bearer fixture-first")
				}
				return transport.RoundTrip(r)
			})
			ctx := context.Background()
			h := openMulti(t, dir)
			id := h.snapshot().find("").GitHubID
			if change == "remove repository" {
				requireOK(t, h.addWithPool(ctx, id, "app", "", "org/second", "", "none"))
			}
			requireOK(t, h.verifyAccount(ctx, id))
			hold.Store(true)
			done := make(chan error, 1)
			go func() { done <- h.verifyAccount(ctx, id) }()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				close(release)
				t.Fatal("verification never started")
			}
			var err error
			switch change {
			case "replace token":
				settings := h.snapshot().find("").Settings
				settings.GitHubToken = "fixture-replacement"
				err = h.current().apply(settings, true, nil)
			case "remove repository":
				err = h.change("org/second", "disconnect")
			case "verify again":
				err = h.verifyAccount(ctx, id)
			}
			close(release)
			late := <-done
			requireOK(t, err)
			a := h.snapshot().account(id)
			if !a.verified || a.problem != "" || !errors.Is(late, errChanged) {
				t.Fatalf("accepted stale result after %s: verified=%v, error=%v", change, a.verified, late)
			}
		})
	}
}
