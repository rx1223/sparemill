package apps

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"html"
	"maps"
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
	"github.com/rx1223/sparemill/internal/store"
)

const (
	appTestCode  = "fixture_conversion_code"
	appTestPAT   = "fixture-personal-token"
	appTestToken = "fixture-installation-token"
	appTestURL   = "https://github.com/apps/sparemill-fixture/installations/new"
)

// Capture every outgoing request, including those from the install watcher.
type appFlowAPI struct {
	converted, discoveries, minted, personal, registered atomic.Int32
	waiting, revoked                                     atomic.Bool
	key                                                  string
}

func mockAppFlow(t *testing.T) *appFlowAPI {
	t.Helper()
	appsecret.UseTestStore(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	api := &appFlowAPI{key: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))}
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	http.DefaultTransport = monitorTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		if r.URL.Scheme != "https" || r.URL.Host != "api.github.com" {
			return nil, fmt.Errorf("unexpected GitHub host")
		}
		auth := r.Header.Get("Authorization")
		jwt := strings.HasPrefix(auth, "Bearer eyJ") && strings.Count(auth, ".") == 2
		switch r.Method + " " + r.URL.Path {
		case "GET /users/team":
			if auth != "" {
				t.Error("owner lookup carried a credential")
			}
			fmt.Fprint(w, `{"login":"team","type":"Organization"}`)
		case "POST /app-manifests/" + appTestCode + "/conversions":
			if auth != "" {
				t.Error("manifest conversion carried a credential")
			}
			api.converted.Add(1)
			w.WriteHeader(201)
			fmt.Fprintf(w, `{"id":47,"slug":"sparemill-fixture","owner":{"login":"team"},"pem":%q,"client_secret":"fixture-client-secret"}`, api.key)
		case "GET /repos/team/build/installation":
			if !jwt {
				t.Error("installation discovery needs an App JWT")
			}
			api.discoveries.Add(1)
			if api.waiting.Load() {
				w.WriteHeader(404)
				break
			}
			fmt.Fprint(w, `{"id":61,"app_id":47,"app_slug":"sparemill-fixture","account":{"login":"team"}}`)
		case "POST /app/installations/61/access_tokens":
			var body struct{ Repositories []string }
			if !jwt || json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Repositories) != 1 || body.Repositories[0] != "build" {
				t.Error("expected a signed request scoped to the selected repository")
			}
			api.minted.Add(1)
			if api.revoked.Load() {
				w.WriteHeader(403)
				break
			}
			w.WriteHeader(201)
			fmt.Fprintf(w, `{"token":%q,"expires_at":%q}`, appTestToken, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		default:
			if auth == "Bearer "+appTestPAT {
				api.personal.Add(1)
			} else if auth != "Bearer "+appTestToken {
				t.Error("unexpected GitHub credential")
				w.WriteHeader(403)
				break
			} else if api.revoked.Load() {
				w.WriteHeader(401)
				break
			}
			switch r.Method + " " + r.URL.Path {
			case "GET /repos/team/build":
				fmt.Fprint(w, `{"private":true,"visibility":"private","full_name":"team/build","default_branch":"main"}`)
			case "GET /repos/team/build/actions/runs":
				if r.URL.Query().Get("status") == "queued" {
					fmt.Fprint(w, `{"workflow_runs":[{"id":31,"event":"push","head_branch":"main","head_repository":{"full_name":"team/build"}}]}`)
				} else {
					fmt.Fprint(w, `{"workflow_runs":[]}`)
				}
			case "GET /repos/team/build/actions/runs/31/jobs":
				fmt.Fprint(w, `{"jobs":[{"id":32,"name":"Build","status":"queued","labels":["sparemill"]}]}`)
			case "GET /repos/team/build/actions/runners":
				fmt.Fprint(w, `{"runners":[]}`)
			case "POST /repos/team/build/actions/runners/generate-jitconfig":
				if auth != "Bearer "+appTestToken {
					t.Error("JIT registration did not use the installation")
				}
				api.registered.Add(1)
				fmt.Fprint(w, `{"runner":{"id":33},"encoded_jit_config":"fixture-jit"}`)
			case "DELETE /repos/team/build/actions/runners/33":
				w.WriteHeader(204)
			default:
				t.Error("unexpected GitHub API endpoint")
				w.WriteHeader(404)
			}
		}
		return w.Result(), nil
	})
	return api
}

func appFlowPanel(t *testing.T, dir string) *control {
	t.Helper()
	c := adminTestPanel(t, dir)
	ctx, cancel := context.WithCancel(context.Background())
	c.ctx = ctx
	t.Cleanup(func() {
		cancel()
		c.mu.Lock()
		defer c.mu.Unlock()
		c.stopSetupLocked()
		c.stopMaintain()
	})
	return c
}

// Use the URL returned to the actual desktop, then extract GitHub's state
// from the rendered POST form, without reading the private in-memory state.
func openAppManifest(t *testing.T, c *control) string {
	t.Helper()
	v, err := c.DesktopAction(c.ctx, "app-connect", map[string]string{"repository": "https://github.com/team/build"}, "en")
	if err != nil {
		t.Fatal(err)
	}
	start := v.(map[string]string)["url"]
	if !strings.HasPrefix(start, panelBase+"/github-app/start?ticket=") {
		t.Fatal("missing local launch link")
	}
	w := runnerRequest(c, "GET", start, nil)
	match := regexp.MustCompile(`action="([^"]+)"`).FindStringSubmatch(w.Body.String())
	if w.Code != 200 || len(match) != 2 || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" || !strings.Contains(w.Body.String(), `name="manifest"`) {
		t.Fatal("expected a private one-time registration form")
	}
	endpoint, err := url.Parse(html.UnescapeString(match[1]))
	if err != nil || endpoint.Scheme != "https" || endpoint.Host != "github.com" || endpoint.Path != "/organizations/team/settings/apps/new" || endpoint.Query().Get("state") == "" {
		t.Fatal("missing organization registration endpoint or challenge")
	}
	state := endpoint.Query().Get("state")
	for _, path := range []string{"/", "/cli/status"} {
		if body := runnerRequest(c, "GET", path, nil).Body.String(); strings.Contains(body, state) || strings.Contains(body, appTestPAT) {
			t.Fatal("registration state or PAT escaped into a status page")
		}
	}
	if second := runnerRequest(c, "GET", start, nil); second.Code != 403 {
		t.Fatal("launch ticket was reusable")
	}
	return "/github-app/return?code=" + appTestCode + "&state=" + url.QueryEscape(state)
}

func appFlowEventually(t *testing.T, condition func() bool) {
	t.Helper()
	end := time.Now().Add(3 * time.Second)
	for !condition() {
		if time.Now().After(end) {
			t.Fatal("GitHub App setup did not reach expected state")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func requireAppConnected(t *testing.T, c *control) savedConfiguration {
	t.Helper()
	appFlowEventually(t, func() bool { return c.statusReport()["auth_mode"] == "app" })
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.setup != nil {
		t.Error("successful installation did not clear the pending setup")
	}
	if _, err := os.Stat(c.pendingPath()); !os.IsNotExist(err) {
		t.Error("successful installation left a pending registration on disk")
	}
	var cfg savedConfiguration
	if err := store.Load(filepath.Join(c.dir, "settings.json"), &cfg); err != nil {
		t.Fatal(err)
	}
	a := cfg.GitHubApp
	if cfg.AuthMode != "app" || a == nil || a.AppID != 47 || a.InstallationID != 61 || a.Slug != "sparemill-fixture" || a.KeyRef == "" {
		t.Fatal("wrong installation saved")
	}
	return cfg
}

func TestPATSwitchRequestsOnlySavedFallbackPermissions(t *testing.T) {
	mockAppFlow(t)
	for _, tc := range []struct {
		name                      string
		smart, variables, preview bool
	}{
		{"base", false, false, false},
		{"workflow preview only", false, false, true},
		{"smart", true, false, false},
		{"variables", false, true, false},
		{"both saved", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := appFlowPanel(t, t.TempDir())
			c.settings.Repository, c.settings.AuthMode, c.settings.GitHubToken = "team/build", "pat", appTestPAT
			c.settings.SmartFallback, c.settings.HostedFallback = tc.smart, tc.variables
			fields := map[string]string{"repository": "team/build", "workflow_read": fmt.Sprint(tc.preview),
				"smart_fallback_permissions": "true", "variables_write": "true"}
			result, err := c.DesktopAction(c.ctx, "app-connect", fields, "en")
			requireOK(t, err)
			w := runnerRequest(c, "GET", result.(map[string]string)["url"], nil)
			match := regexp.MustCompile(`name="manifest" value="([^"]+)"`).FindStringSubmatch(w.Body.String())
			if len(match) != 2 {
				t.Fatal("missing GitHub manifest")
			}
			var manifest struct {
				Permissions map[string]string `json:"default_permissions"`
			}
			requireOK(t, json.Unmarshal([]byte(html.UnescapeString(match[1])), &manifest))
			want := map[string]string{"administration": "write", "actions": "write"}
			if tc.smart {
				want["statuses"] = "write"
			}
			if tc.smart || tc.preview {
				want["contents"] = "read"
			}
			if tc.variables {
				want["actions_variables"] = "write"
			}
			if !maps.Equal(manifest.Permissions, want) {
				t.Fatalf("permissions = %v, want %v", manifest.Permissions, want)
			}
			fields["repository"] = "team/other"
			if _, err := c.DesktopAction(c.ctx, "app-connect", fields, "en"); err == nil {
				t.Fatal("another repository could inherit this PAT repository’s settings")
			}
		})
	}
}

func TestGitHubAppManifestJITAndExplicitPATSwitch(t *testing.T) {
	api := mockAppFlow(t)
	c := appFlowPanel(t, t.TempDir())
	cfg := `{"repository":"team/build","cpus":4,"memory_mib":8192,"default_arch":"arm64","auto_retry_runner_loss":true,"token":"` + appTestPAT + `"}`
	adminRequest(t, c, "POST", "/cli/configure", cfg, 200)
	before := api.personal.Load()
	callback := openAppManifest(t, c)
	for _, bad := range []string{callback + "&state=other", callback + "&code=another-code", strings.Split(callback, "&state=")[0] + "&state=wrong"} {
		if w := runnerRequest(c, "GET", bad, nil); w.Code != 403 || api.converted.Load() != 0 {
			t.Fatal("invalid callback reached conversion")
		}
	}
	if w := runnerRequest(c, "GET", callback+"&installation_id=999", nil); w.Code != 303 || w.Header().Get("Location") != appTestURL {
		t.Fatal("missing install redirect")
	}
	if w := runnerRequest(c, "GET", callback, nil); w.Code != 403 {
		t.Fatal("callback replayed")
	}
	saved := requireAppConnected(t, c)
	if saved.GitHubToken != appTestPAT || saved.CPUs != 4 || saved.MemoryMiB != 8192 || saved.DefaultArch != "arm64" || !saved.AutoRetryRunnerLoss {
		t.Fatal("switch discarded existing preferences")
	}
	key, err := appsecret.Load(c.dir, saved.GitHubApp.KeyRef)
	if err != nil || key != api.key {
		t.Fatal("private key was not retained in the separate key store")
	}
	lease, err := c.Claim(c.ctx, "paired-test-device", 4, 8192, "arm64")
	if err != nil || lease == nil || lease.JITConfig != "fixture-jit" || api.registered.Load() != 1 || api.minted.Load() != 1 || api.converted.Load() != 1 || api.personal.Load() != before {
		t.Fatal("expected one JIT registration using a cached installation token")
	}

	view, data := c.DesktopSnapshot("en")
	// Wait for the native viewer's asynchronous queue refresh before changing credentials.
	c.native.mu.Lock()
	pending := c.native.pending
	c.native.mu.Unlock()
	if pending != nil {
		<-pending
	}
	buf, err := json.Marshal([]any{view, data, lease})
	if err != nil {
		t.Fatal(err)
	}
	public := string(buf) + runnerRequest(c, "GET", "/", nil).Body.String() + runnerRequest(c, "GET", "/cli/status", nil).Body.String()
	for _, s := range []string{appTestPAT, appTestToken, appTestCode, "PRIVATE KEY", "fixture-client-secret", saved.GitHubApp.KeyRef} {
		if strings.Contains(public, s) {
			t.Fatal("credential leaked into a desktop, web, CLI or Runner response")
		}
	}
	raw, err := os.ReadFile(filepath.Join(c.dir, "settings.json"))
	if err != nil || strings.Contains(string(raw), appTestToken) || strings.Contains(string(raw), "PRIVATE KEY") {
		t.Fatal("App secret found in settings")
	}
	if err = c.Finish(c.ctx, "paired-test-device", lease.ID); err != nil {
		t.Fatal(err)
	}

	api.revoked.Store(true)
	if err := c.engine.Check(c.ctx); err == nil || api.personal.Load() != before || api.minted.Load() != 2 {
		t.Fatal("revoked App authorization should fail closed after one refresh")
	}
	switchPAT := `{"repository":"team/build","cpus":4,"memory_mib":8192,"auth_mode":"pat"}`
	status := adminRequest(t, c, "POST", "/cli/configure", switchPAT, 200)
	if status["auth_mode"] != "pat" || api.personal.Load() <= before || status["app_slug"] != "sparemill-fixture" {
		t.Fatal("explicit PAT switch did not reuse the saved credential and retain the App")
	}
}

func TestGitHubAppSettingsIgnoreAutofilledPAT(t *testing.T) {
	mockAppFlow(t)
	c := appFlowPanel(t, t.TempDir())
	adminRequest(t, c, "POST", "/cli/configure", `{"repository":"team/build","cpus":2,"memory_mib":3072,"token":"`+appTestPAT+`"}`, 200)
	callback := openAppManifest(t, c)
	if w := runnerRequest(c, "GET", callback, nil); w.Code != 303 {
		t.Fatal("conversion failed")
	}
	requireAppConnected(t, c)
	form := url.Values{"repository": {"team/build"}, "auth_mode": {"app"}, "token": {"autofilled"}, "cpus": {"4"}, "memory": {"8192"}}
	if w := runnerRequest(c, "POST", "/settings", form); w.Code != 303 {
		t.Fatal("could not edit App settings")
	}
	saved := requireAppConnected(t, c)
	if saved.GitHubToken != appTestPAT || saved.CPUs != 4 || saved.MemoryMiB != 8192 {
		t.Fatal("App settings must preserve the verified PAT when editing resource defaults")
	}
}

func TestGitHubAppResumeAfterRestartWithoutNewManifest(t *testing.T) {
	api := mockAppFlow(t)
	api.waiting.Store(true)
	dir := t.TempDir()
	first := appFlowPanel(t, dir)
	callback := openAppManifest(t, first)
	if w := runnerRequest(first, "GET", callback, nil); w.Code != 303 {
		t.Fatal("conversion failed")
	}
	appFlowEventually(t, func() bool { return api.discoveries.Load() > 0 })
	if err := first.cancelSetup(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(first.pendingPath())
	if err != nil || strings.Contains(string(raw), "PRIVATE KEY") || strings.Contains(string(raw), appTestCode) || strings.Contains(string(raw), "fixture-client-secret") {
		t.Fatal("resume record leaked a secret or is missing")
	}
	resumed := appFlowPanel(t, dir)
	resumed.restoreSetup()
	if resumed.setup == nil || resumed.setup.stage != "paused" || resumed.statusReport()["configured"] != false {
		t.Fatal("incomplete setup should wait for the administrator after restart")
	}
	api.waiting.Store(false)
	w := runnerRequest(resumed, "POST", "/github-app/new", url.Values{"repository": {"team/build"}})
	if w.Code != 303 || w.Header().Get("Location") != appTestURL {
		t.Fatal("resume should use the existing App installation link")
	}
	cfg := requireAppConnected(t, resumed)
	if cfg.GitHubToken != "" || cfg.CPUs != 2 || cfg.MemoryMiB != 3072 || api.converted.Load() != 1 || api.personal.Load() != 0 {
		t.Fatal("first-time setup needs neither a manual token nor a second conversion")
	}
}

func TestGitHubAppExpiredAndCancelledCallbacks(t *testing.T) {
	api := mockAppFlow(t)
	c := appFlowPanel(t, t.TempDir())
	expired := openAppManifest(t, c)
	c.mu.Lock()
	c.setup.until = time.Now().Add(-time.Second)
	c.mu.Unlock()
	if w := runnerRequest(c, "GET", expired, nil); w.Code != 403 {
		t.Fatal("expired setup was accepted")
	}
	cancelled := openAppManifest(t, c)
	if _, err := c.DesktopAction(c.ctx, "app-cancel", nil, "en"); err != nil {
		t.Fatal(err)
	}
	if w := runnerRequest(c, "GET", cancelled, nil); w.Code != 403 || api.converted.Load() != 0 {
		t.Fatal("cancelled or expired setup reached manifest conversion")
	}
}
