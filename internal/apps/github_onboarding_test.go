package apps

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/rx1223/sparemill/internal/store"
)

// Reuse the scoped tokens and repository responses from multiFixture, but
// start the Coordinator itself with an empty profile and no repository name.
func ownerFixture(t *testing.T, kind string) *atomic.Bool {
	t.Helper()
	multiFixture(t, true)
	key := freshPEM(t)
	var noPrivate atomic.Bool
	base := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = base })
	http.DefaultTransport = monitorTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		switch r.Method + " " + r.URL.Path {
		case "POST /app-manifests/" + appTestCode + "/conversions":
			w.WriteHeader(201)
			fmt.Fprintf(w, `{"id":47,"slug":"sparemill-fixture","owner":{"login":"org","type":%q},"pem":%q}`, kind, key)
		case "GET /app":
			fmt.Fprint(w, `{"id":47,"slug":"sparemill-fixture"}`)
		case "GET /app/installations":
			fmt.Fprint(w, `[{"id":61,"app_id":47,"app_slug":"sparemill-fixture","account":{"login":"org"},"permissions":{"actions":"write","administration":"write"}}]`)
		case "GET /installation/repositories":
			if !noPrivate.Load() {
				return base.RoundTrip(r)
			}
			fmt.Fprint(w, `{"total_count":1,"repositories":[{"private":false,"visibility":"public","full_name":"org/public"}]}`)
		default:
			return base.RoundTrip(r)
		}
		return w.Result(), nil
	})
	return &noPrivate
}

func ownerManifest(t *testing.T, h *repositoryHub, personal bool) string {
	t.Helper()
	var start string
	path := "/settings/apps/new"
	if personal {
		v, err := h.DesktopAction(context.Background(), "github-connect", map[string]string{"account_type": "personal"}, "en")
		requireOK(t, err)
		start = v.(map[string]string)["url"]
	} else {
		w := runnerRequest(h, "POST", "/github-connect", url.Values{"account_type": {"organization"}, "organization": {"org"}})
		if w.Code != 303 {
			t.Fatalf("organization setup returned %d", w.Code)
		}
		start = w.Header().Get("Location")
		path = "/organizations/org" + path
	}
	w := runnerRequest(h, "GET", start, nil)
	match := regexp.MustCompile(`action="([^"]+)"`).FindStringSubmatch(w.Body.String())
	if w.Code != 200 || len(match) != 2 {
		t.Fatal("missing GitHub form")
	}
	u, err := url.Parse(html.UnescapeString(match[1]))
	requireOK(t, err)
	state := u.Query().Get("state")
	if u.Host != "github.com" || u.Path != path || state == "" || runnerRequest(h, "GET", start, nil).Code != 403 {
		t.Fatal("wrong registration destination or reusable ticket")
	}
	if v := h.githubSetupStatus(); v.Stage != "creating" || v.Repository != "" || v.Owner != "" {
		t.Fatal("registration requires a repository or guessed the owner")
	}
	callback := "/github-app/return?code=" + appTestCode + "&state=" + url.QueryEscape(state)
	if runnerRequest(h, "GET", callback+"&state=bad", nil).Code != 403 {
		t.Fatal("duplicate state accepted")
	}
	return callback
}

func TestChooseRepositoriesAfterGitHub(t *testing.T) {
	for _, kind := range []string{"User", "Organization"} {
		t.Run(kind, func(t *testing.T) {
			ownerFixture(t, kind)
			dir := t.TempDir()
			h := openMulti(t, dir)
			callback := ownerManifest(t, h, kind == "User")
			w := runnerRequest(h, "GET", callback+"&installation_id=999", nil)
			if w.Code != 303 || w.Header().Get("Location") != appTestURL || runnerRequest(h, "GET", callback, nil).Code != 403 {
				t.Fatal("invalid installation redirect or callback reuse")
			}
			appFlowEventually(t, func() bool { return h.githubSetupStatus().Stage == "connected" })
			w = runnerRequest(h, "GET", "/github-setup-status", nil)
			var status appStatus
			requireOK(t, json.Unmarshal(w.Body.Bytes(), &status))
			if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || status.Owner != "org" || status.ConnectionID != manualID || status.Repository != "" ||
				strings.Contains(w.Body.String(), "PRIVATE KEY") || strings.Contains(w.Body.String(), "key_ref") {
				t.Fatal("unsafe or incomplete repository picker status")
			}
			s := h.snapshot()
			if len(s.Accounts) != 1 || s.Accounts[0].App.TokenPolicy == "" || h.current().engine != nil || s.find("org/first") != nil {
				t.Fatal("registration enabled jobs or dropped the token scope")
			}
			page := runnerRequest(h, "GET", "/", nil)
			if page.Code != 200 || !strings.Contains(page.Body.String(), `id="repos-`+manualID+`"`) {
				t.Fatal("missing repository picker after installation")
			}
			names, err := h.appRepositories(context.Background(), manualID)
			requireOK(t, err)
			if strings.Join(names, ",") != "org/first,org/second,org/third" {
				t.Fatalf("wrong authorized private repositories %v", names)
			}
			_, err = h.DesktopAction(context.Background(), "connection-add", map[string]string{"id": manualID, "auth_mode": "app", "repositories": "org/second"}, "en")
			requireOK(t, err)
			if h.githubSetupStatus().Stage != "" {
				t.Fatal("picker still requested after explicit selection")
			}
			h.close()
			h = openMulti(t, dir)
			s = h.snapshot()
			if row := s.find("org/second"); row == nil || row.PoolID != noDevices || row.GitHubID != manualID || len(s.Repositories) != 1 || h.githubSetupStatus().Stage != "" {
				t.Fatal("selected repository or pool changed on restart")
			}
		})
	}
}

func TestOwnerSetupResumeAndCancel(t *testing.T) {
	noPrivate := ownerFixture(t, "Organization")
	noPrivate.Store(true)
	dir := t.TempDir()
	h := openMulti(t, dir)
	callback := ownerManifest(t, h, false)
	if runnerRequest(h, "GET", callback, nil).Code != 303 {
		t.Fatal("conversion failed")
	}
	appFlowEventually(t, func() bool { return h.githubSetupStatus().Stage == "paused" })
	if status := h.githubSetupStatus(); status.Error == "" || len(h.snapshot().Accounts) != 0 {
		t.Fatal("an installation with only public repositories must remain pending")
	}
	var pending pendingRegistration
	requireOK(t, store.Load(h.onboard.pendingPath(), &pending))
	if !pending.validOwner() || pending.App.KeyRef == "" {
		t.Fatal("missing resumable account")
	}
	h.close()
	h = openMulti(t, dir)
	if v := h.githubSetupStatus(); v.Stage != "paused" || v.Owner != "org" || v.Organization != "org" {
		t.Fatal("could not recover pending registration")
	}
	for _, f := range []map[string]string{
		{"account_type": "personal"}, {"account_type": "organization", "organization": "different"}, {"repository": "org/first"},
	} {
		if _, err := h.startConnection(context.Background(), f); err == nil {
			t.Fatal("resumed another account's setup")
		}
	}
	noPrivate.Store(false)
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/cli/github-connect", strings.NewReader(`{"account_type":"organization","organization":"ORG"}`))
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), appTestURL) {
		t.Fatalf("CLI failed to resume GitHub installation, HTTP %d", w.Code)
	}
	appFlowEventually(t, func() bool { return h.githubSetupStatus().Stage == "connected" })
	if _, err := os.Stat(h.onboard.pendingPath()); !os.IsNotExist(err) {
		t.Fatal("pending file survived successful registration")
	}
	requireOK(t, h.changeAccount(manualID, "disconnect"))
	if h.githubSetupStatus().ConnectionID != "" {
		t.Fatal("picker for a disconnected account")
	}
	callback = ownerManifest(t, h, false)
	requireOK(t, h.onboard.cancelSetup())
	if runnerRequest(h, "GET", callback, nil).Code != 403 || h.githubSetupStatus().Stage != "" {
		t.Fatal("cancelled callback remained valid")
	}
}

func TestOwnerSetupRejectsAmbiguousTargets(t *testing.T) {
	h := openMulti(t, t.TempDir())
	page := runnerRequest(h, "GET", "/", nil)
	_, form, found := strings.Cut(page.Body.String(), `action="/github-connect"`)
	form, _, closed := strings.Cut(form, "</form>")
	if page.Code != 200 || !found || !closed || strings.Contains(form, `name="repository"`) ||
		!strings.Contains(form, `name="account_type"`) || !strings.Contains(form, "<button>连接 GitHub</button>") {
		t.Fatal("first-run GitHub connection should not require a repository")
	}
	for _, f := range []map[string]string{
		{}, {"organization": "org"}, {"account_type": "other"}, {"account_type": "organization"},
		{"account_type": "organization", "organization": "org/project"}, {"account_type": "personal", "organization": "org"},
		{"account_type": "personal", "repository": "org/project"},
	} {
		if _, err := h.startConnection(context.Background(), f); err == nil || h.githubSetupStatus().Stage != "" {
			t.Fatal("invalid registration target accepted")
		}
	}
}

func TestOwnerSetupKeepsExistingPATAndPool(t *testing.T) {
	dir, _ := multiFixture(t, false)
	pat := http.DefaultTransport
	ownerFixture(t, "Organization")
	app := http.DefaultTransport
	http.DefaultTransport = monitorTransport(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") == "Bearer fixture-first" {
			return pat.RoundTrip(r)
		}
		return app.RoundTrip(r)
	})
	h := openMulti(t, dir)
	before := h.snapshot()
	original := before.find("org/first")
	if original == nil || original.Settings.AuthMode != "pat" {
		t.Fatal("missing PAT fixture")
	}
	if w := runnerRequest(h, "GET", ownerManifest(t, h, false), nil); w.Code != 303 {
		t.Fatal("additional connection failed")
	}
	appFlowEventually(t, func() bool { return h.githubSetupStatus().Stage == "connected" })
	after := h.snapshot()
	r := after.find("org/first")
	if len(after.Accounts) != 2 || after.Selected != before.Selected || r == nil || r.panel != original.panel ||
		r.Settings != original.Settings || r.PoolID != original.PoolID || r.GitHubID != original.GitHubID {
		t.Fatal("a new App registration changed the existing PAT repository")
	}
	names, err := h.appRepositories(context.Background(), h.githubSetupStatus().ConnectionID)
	requireOK(t, err)
	if strings.Join(names, ",") != "org/second,org/third" {
		t.Fatal("offered an already enabled repository")
	}
}
