package apps

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/appsecret"
	"github.com/rx1223/sparemill/internal/protocol"
)

const manualID = "app-47-61"

func freshPEM(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	requireOK(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

type manualAPI struct {
	deny, blockCleanup, wrongOwner atomic.Bool
	tokens                         atomic.Int32
}

func manualFixture(t *testing.T) (string, *multiGitHub, *manualAPI) {
	t.Helper()
	dir, fixture := multiFixture(t, true)
	api := &manualAPI{}
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	http.DefaultTransport = monitorTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		owner := "org"
		if api.wrongOwner.Load() {
			owner = "unrelated"
		}
		active := fmt.Sprintf(`{"id":61,"app_id":47,"app_slug":"sparemill-fixture","account":{"login":%q},"permissions":{"actions":"write","administration":"write"}}`, owner)
		switch r.URL.Path {
		case "/app":
			if api.deny.Load() {
				w.WriteHeader(401)
				fmt.Fprint(w, `{"message":"SECRET-DO-NOT-ECHO"}`)
			} else {
				fmt.Fprint(w, `{"id":47,"slug":"sparemill-fixture","client_id":"Iv1.sample"}`)
			}
		case "/app/installations":
			fmt.Fprintf(w, `[%s,{"id":62,"app_id":47,"app_slug":"sparemill-fixture","account":{"login":"another"},"suspended_at":"2026-01-02T03:04:05Z"}]`, active)
		case "/app/installations/61":
			fmt.Fprint(w, active)
		default:
			if r.Method == "DELETE" && api.blockCleanup.Load() {
				w.WriteHeader(403)
				return w.Result(), nil
			}
			if r.URL.Path == "/app/installations/61/access_tokens" {
				api.tokens.Add(1)
			}
			return old.RoundTrip(r)
		}
		if r.URL.Host != "api.github.com" || r.URL.Scheme != "https" || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ey") {
			t.Error("missing signed request to GitHub")
		}
		return w.Result(), nil
	})
	return dir, fixture, api
}

func keyCommand(t *testing.T, h *repositoryHub, action string, fields map[string]string, want int) string {
	t.Helper()
	b, err := json.Marshal(fields)
	requireOK(t, err)
	r := httptest.NewRequest("POST", "/cli/github-"+action, bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected github-%s response status %d", action, w.Code)
	}
	for _, s := range []string{"PRIVATE KEY", "KeyRef", "kc-", "SECRET-DO-NOT-ECHO", "fixture-first", "scoped-"} {
		if strings.Contains(w.Body.String(), s) {
			t.Fatal("response disclosed a secret")
		}
	}
	return w.Body.String()
}

func TestExistingAppFromEmptyProfile(t *testing.T) {
	_, _, api := manualFixture(t)
	dir := t.TempDir()
	h := openMulti(t, dir)
	ctx := context.Background()
	key := freshPEM(t)
	key = strings.Repeat(" ", (32<<10)-len(key)) + key
	fields := map[string]string{"identifier": "Iv1.sample", "pem": key}
	v := url.Values{"identifier": {"Iv1.sample"}, "pem": {key}}
	if w := runnerRequest(h, "POST", "/github-inspect", v); w.Code != 200 || !strings.Contains(w.Body.String(), `"suspended":true`) || strings.Contains(w.Body.String(), "PRIVATE KEY") {
		t.Fatal("web inspection failed")
	}
	body := keyCommand(t, h, "inspect", fields, 200)
	if !strings.Contains(body, `"app_id":47`) || !strings.Contains(body, `"id":"61"`) {
		t.Fatal("missing choices")
	}
	keyCommand(t, h, "import", fields, 400)
	if len(h.snapshot().Accounts) != 0 || api.tokens.Load() != 0 {
		t.Fatal("inspection or ambiguous selection enabled access")
	}
	fields["installation_id"] = "61"
	api.wrongOwner.Store(true)
	keyCommand(t, h, "import", fields, 400)
	api.wrongOwner.Store(false)
	api.deny.Store(true)
	keyCommand(t, h, "import", fields, 400)
	api.deny.Store(false)
	if len(h.snapshot().Accounts) != 0 {
		t.Fatal("failed authorizations persisted")
	}
	v.Set("installation_id", "61")
	if w := runnerRequest(h, "POST", "/github-import", v); w.Code != 303 || w.Header().Get("Location") != "/#github-connections" {
		t.Fatalf("web import failed %d", w.Code)
	}
	a := h.snapshot().account(manualID)
	if a == nil || a.App == nil || appsecret.Storage(a.App.KeyRef) != "keychain" || h.current().engine != nil {
		t.Fatal("import enabled a repository or lost installation")
	}
	keyCommand(t, h, "import", fields, 400)
	if h.snapshot().account(manualID).App != a.App {
		t.Fatal("duplicate import changed a key")
	}
	choices, err := h.appRepositories(ctx, manualID)
	requireOK(t, err)
	if strings.Join(choices, ",") != "org/first,org/second,org/third" {
		t.Fatal("picker failed to restrict private repositories")
	}
	requireOK(t, h.addWithPool(ctx, manualID, "app", "", "org/second", "", ""))
	if h.snapshot().find("org/second").PoolID != noDevices || h.current().settings.GitHubToken != "" {
		t.Fatal("implicit device authorization or PAT")
	}
	if _, err := os.Stat(filepath.Join(dir, "github-app-keys")); !os.IsNotExist(err) {
		t.Fatal("Keychain import created files")
	}
	data, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	requireOK(t, err)
	if bytes.Contains(data, []byte("PRIVATE KEY")) || bytes.Count(data, []byte("KeyRef")) != 1 {
		t.Fatal("secret in settings")
	}
	h.close()
	h = openMulti(t, dir)
	requireOK(t, h.current().engine.Check(ctx))
	if w := runnerRequest(h, "POST", "/github-replace-key", url.Values{"id": {manualID}, "pem": {freshPEM(t)}}); w.Code != 303 {
		t.Fatal("web key rotation failed")
	}
	if _, err := appsecret.Load(dir, a.App.KeyRef); err == nil {
		t.Fatal("obsolete key retained")
	}
}

func TestRotateAndMigrateSharedInstallation(t *testing.T) {
	dir, _, api := manualFixture(t)
	h := openMulti(t, dir)
	ctx := context.Background()
	requireOK(t, h.addWithPool(ctx, manualID, "app", "", "org/second", "", allDevices))
	requireOK(t, h.change("org/second", "pause"))
	requireOK(t, h.changeAccount(manualID, "pause"))
	original := h.snapshot()
	old := original.account(manualID).App
	pem, err := appsecret.Load(dir, old.KeyRef)
	requireOK(t, err)
	fields := map[string]string{"id": manualID}
	api.deny.Store(true)
	status := keyCommand(t, h, "secure-key", fields, 200)
	if !strings.Contains(status, `"key_storage":"keychain"`) || !strings.Contains(status, `"keychain_available":true`) {
		t.Fatal("missing storage indicator")
	}
	secured := h.snapshot().account(manualID).App
	if copy, err := appsecret.Load(dir, secured.KeyRef); err != nil || copy != pem || secured == old {
		t.Fatal("legacy migration changed the private key")
	}
	if _, err := appsecret.Load(dir, old.KeyRef); err == nil {
		t.Fatal("migration left obsolete file")
	}
	keyCommand(t, h, "secure-key", fields, 400)
	replacement := freshPEM(t)
	fields["pem"] = replacement
	keyCommand(t, h, "replace-key", fields, 400)
	api.deny.Store(false)
	api.wrongOwner.Store(true)
	keyCommand(t, h, "replace-key", fields, 400)
	api.wrongOwner.Store(false)
	fields["pem"] = pem
	keyCommand(t, h, "replace-key", fields, 400)
	fields["pem"] = replacement
	path := filepath.Join(dir, "settings.json")
	backup := path + ".backup"
	requireOK(t, os.Rename(path, backup))
	requireOK(t, os.Mkdir(path, 0700))
	if _, err := h.DesktopAction(ctx, "github-replace-key", fields, "en"); err == nil {
		t.Fatal("settings write failure not detected")
	}
	requireOK(t, os.Remove(path))
	requireOK(t, os.Rename(backup, path))
	if h.snapshot().account(manualID).App != secured {
		t.Fatal("failed replacement modified the connection")
	}
	for _, r := range h.snapshot().Repositories {
		requireOK(t, r.panel.engine.Check(ctx))
	}
	count := api.tokens.Load()
	_, err = h.DesktopAction(ctx, "github-replace-key", fields, "en")
	requireOK(t, err)
	newApp := h.snapshot().account(manualID).App
	if got, err := appsecret.Load(dir, newApp.KeyRef); err != nil || got != replacement {
		t.Fatal("wrong key stored")
	}
	if _, err := appsecret.Load(dir, secured.KeyRef); err == nil {
		t.Fatal("replaced key retained")
	}
	for _, r := range h.snapshot().Repositories {
		if r.Settings.GitHubApp != newApp || r.panel.settings.GitHubApp != newApp || !r.panel.githubPaused {
			t.Fatal("shared key change lost panel state")
		}
		requireOK(t, r.panel.engine.Check(ctx))
	}
	if api.tokens.Load() < count+2 {
		t.Fatal("repository token cache retained the old key")
	}
	h.close()
	h = openMulti(t, dir)
	s := h.snapshot()
	if s.Selected != original.Selected || !s.account(manualID).Paused || !s.find("org/second").Paused || s.find("org/first").Settings.GitHubToken != "fixture-first" || !s.find("org/first").Settings.AutoRetryRunnerLoss {
		t.Fatal("lost settings on restart")
	}
	for _, r := range s.Repositories {
		if *r.Settings.GitHubApp != *newApp || original.find(r.Settings.Repository).PoolID != r.PoolID {
			t.Fatal("lost connection or pool")
		}
		requireOK(t, r.panel.engine.Check(ctx))
	}
}

func TestRecoverKeyAfterLastJob(t *testing.T) {
	dir, fixture, api := manualFixture(t)
	h := openMulti(t, dir)
	ctx := context.Background()
	server := httptest.NewServer(h.current().deviceHandler())
	defer server.Close()
	client, _ := pairPoolDevice(t, h, server.URL)
	lease, err := client.Claim(ctx, 2, 3072, "arm64")
	requireOK(t, err)
	if lease == nil {
		t.Fatal("no temporary runner")
	}
	fields := map[string]string{"id": manualID, "pem": freshPEM(t)}
	old := h.snapshot().account(manualID).App
	keyCommand(t, h, "replace-key", fields, 400)
	if h.snapshot().account(manualID).App != old {
		t.Fatal("changed key during a job")
	}
	api.blockCleanup.Store(true)
	requireOK(t, h.changeAccount(manualID, "disconnect"))
	requireOK(t, client.ReportProgress(ctx, lease.ID, protocol.VMDeleted))
	requireOK(t, client.Finish(ctx, lease.ID))
	server.Close()
	h.close()
	requireOK(t, appsecret.Delete(dir, old.KeyRef))
	h = openMulti(t, dir)
	if !h.current().owns("", "") || !h.snapshot().account(manualID).Draining {
		t.Fatal("missing pending cleanup")
	}
	keyCommand(t, h, "replace-key", fields, 200)
	api.blockCleanup.Store(false)
	h.close()
	h = openMulti(t, dir)
	deadline := time.Now().Add(3 * time.Second)
	for h.snapshot().account(manualID) != nil && time.Now().Before(deadline) {
		requireOK(t, h.changeAccount(manualID, "finalize"))
		time.Sleep(10 * time.Millisecond)
	}
	if fixture.deleted.Load() != 1 || h.snapshot().account(manualID) != nil || len(h.reg.List()) != 1 {
		t.Fatal("rotation did not unblock cleanup or preserve pairing")
	}
}
