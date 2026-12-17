package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

const testManifestCallback = "http://127.0.0.1:8786/github-app/return"

func TestRegistrationForOwnerNeedsNoRepositoryOrLookup(t *testing.T) {
	mockAPI(t, func(http.ResponseWriter, *http.Request) { t.Fatal("unexpected GitHub lookup") })
	ctx := context.Background()
	const state = "challenge-state+1234&abc"
	for _, tc := range []struct{ organization, path string }{
		{"", "/settings/apps/new"},
		{"Test-Co", "/organizations/Test-Co/settings/apps/new"},
	} {
		endpoint, manifest, err := RegistrationForOwner(ctx, tc.organization, state, testManifestCallback, "abc123", RegistrationOptions{})
		u, parseErr := url.Parse(endpoint)
		if err != nil || parseErr != nil || u.Scheme != "https" || u.Host != "github.com" ||
			u.Path != tc.path || u.Query().Get("state") != state || len(u.Query()) != 1 {
			t.Fatal("unexpected account registration route")
		}
		var m struct {
			Name        string
			Public      *bool
			Redirect    string            `json:"redirect_url"`
			Permissions map[string]string `json:"default_permissions"`
		}
		if json.Unmarshal([]byte(manifest), &m) != nil || m.Redirect != testManifestCallback || m.Public == nil ||
			*m.Public || !ValidOwner(m.Name) || !maps.Equal(m.Permissions, map[string]string{"actions": "write", "administration": "write"}) {
			t.Fatal("invalid private App manifest")
		}
	}
	for _, org := range []string{"team/repo", "github.com/team", " team", "team--name", "-team", "team-", "team?x", strings.Repeat("a", 40)} {
		if endpoint, manifest, err := RegistrationForOwner(ctx, org, state, testManifestCallback, "abc123", RegistrationOptions{}); err == nil || endpoint != "" || manifest != "" {
			t.Fatal("invalid organization used in GitHub URL")
		}
		if _, _, err := ConvertForOwner(ctx, org, "code-1234567890"); err == nil {
			t.Fatal("invalid organization accepted for conversion")
		}
	}
	if _, _, err := RegistrationForOwner(ctx, "", state, testManifestCallback+"?forward=1", "abc123", RegistrationOptions{}); err == nil {
		t.Fatal("accepted unsafe callback")
	}
	if _, _, err := RegistrationForOwner(ctx, "", "", testManifestCallback, "abc123", RegistrationOptions{}); err == nil {
		t.Fatal("accepted empty challenge")
	}
}

func TestConvertForOwnerChecksAccountTypeAndLogin(t *testing.T) {
	const code = "test-code-0123456789abcdef"
	key, _ := credentials(t)
	for _, tc := range []struct {
		organization, login, kind string
		public, valid             bool
	}{
		{"", "Alice", "User", false, true},
		{"team", "TEAM", "Organization", false, true},
		{"", "team", "Organization", false, false},
		{"team", "team", "User", false, false},
		{"team", "other", "Organization", false, false},
		{"", "team/name", "User", false, false},
		{"", "alice", "", false, false},
		{"", "", "User", false, false},
		{"team", "team", "Organization", true, false},
	} {
		mockAPI(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "POST" || r.URL.Path != "/app-manifests/"+code+"/conversions" || r.Header.Get("Authorization") != "" {
				t.Fatal("unexpected manifest conversion request")
			}
			json.NewEncoder(w).Encode(map[string]any{
				"id": key.AppID, "slug": "mill-fixture", "owner": map[string]string{"login": tc.login, "type": tc.kind},
				"pem": key.PrivateKey, "public": tc.public, "client_secret": "never-echo",
			})
		})
		creds, owner, err := ConvertForOwner(context.Background(), tc.organization, code)
		if tc.valid {
			if err != nil || creds.AppID != key.AppID || creds.Slug != "mill-fixture" || creds.PrivateKey != key.PrivateKey || owner != tc.login {
				t.Errorf("valid %s conversion failed", tc.kind)
			}
		} else if creds != (Credentials{}) || owner != "" || !errors.Is(err, errConversion) {
			t.Error("unverified owner accepted or response details exposed")
		}
	}
}

func TestDiscoverForOwnerChecksInstallationBeforeListing(t *testing.T) {
	ctx := context.Background()
	creds, key := credentials(t)
	creds.Slug = "mill-fixture"
	rows := ""
	allowListing := false
	page := `{"total_count":0,"repositories":[]}`
	mockAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/installation/repositories" {
			verifyJWT(t, r, &key.PublicKey)
		}
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /app":
			io.WriteString(w, existingIdentity)
		case "GET /app/installations?per_page=100&page=1":
			fmt.Fprintf(w, "[%s]", rows)
		case "POST /app/installations/42/access_tokens":
			body, _ := io.ReadAll(r.Body)
			if !allowListing || string(body) != `{"permissions":{"metadata":"read"}}` {
				t.Fatal("issued token before verification or with excess grants")
			}
			io.WriteString(w, metadataToken())
		case "GET /installation/repositories?per_page=100&page=1":
			if !allowListing || r.Header.Get("Authorization") != "Bearer metadata-only" {
				t.Fatal("unexpected listing credential")
			}
			io.WriteString(w, page)
		default:
			t.Fatal("unexpected endpoint")
		}
	})
	if got, names, err := DiscoverForOwner(ctx, creds, "team"); !errors.Is(err, ErrNotInstalled) || got != (Credentials{}) || names != nil {
		t.Fatal("expected to wait for installation")
	}
	for _, row := range []string{
		strings.Replace(activeInstallation, `"team"`, `"other"`, 1),
		strings.Replace(activeInstallation, `"permissions"`, `"suspended_at":"2026-01-02T03:04:05Z","permissions"`, 1),
		strings.Replace(activeInstallation, `"actions":"write"`, `"actions":"read"`, 1),
		activeInstallation + "," + strings.Replace(activeInstallation, `"id":42`, `"id":43`, 1),
	} {
		rows = row
		if got, names, err := DiscoverForOwner(ctx, creds, "team"); err == nil || got != (Credentials{}) || names != nil {
			t.Fatal("unverified installation accepted")
		}
	}
	rows = activeInstallation
	other := creds
	other.Slug = "another-app"
	if _, _, err := DiscoverForOwner(ctx, other, "team"); err == nil {
		t.Fatal("accepted a different App")
	}
	allowListing = true
	if found, names, err := DiscoverForOwner(ctx, creds, "Team"); err != nil || len(names) != 0 || found.InstallationID != 42 {
		t.Fatal("empty installation not distinguished from a pending approval")
	}
	page = `{"total_count":3,"repositories":[{"full_name":"Team/Alpha","visibility":"private","private":true},{"full_name":"Team/Public","visibility":"public"},{"full_name":"Other/Beta","visibility":"private","private":true}]}`
	got, names, err := DiscoverForOwner(ctx, creds, "Team")
	if err != nil || got.AppID != creds.AppID || got.Slug != creds.Slug || got.InstallationID != 42 || got.TokenPolicy != ciOnly ||
		!slices.Equal(names, []string{"Team/Alpha"}) {
		t.Fatal("expected only eligible repositories from the manifest owner", err)
	}
}

func TestPrivateAppRegistration(t *testing.T) {
	const state = "challenge-state-0123456789abcdef"
	for _, tc := range []struct {
		owner, kind, path string
		preview           bool
	}{
		{"Example", "User", "/settings/apps/new", false},
		{"Company", "Organization", "/organizations/Company/settings/apps/new", true},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			mockAPI(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/users/"+tc.owner || r.Header.Get("Authorization") != "" {
					t.Fatal("expected anonymous owner lookup")
				}
				fmt.Fprintf(w, `{"login":%q,"type":%q}`, strings.ToLower(tc.owner), tc.kind)
			})
			endpoint, manifest, err := Registration(context.Background(), tc.owner+"/private-project", state, testManifestCallback, "abc123", RegistrationOptions{WorkflowRead: tc.preview})
			u, parseErr := url.Parse(endpoint)
			if err != nil || parseErr != nil || u.Scheme != "https" || u.Host != "github.com" || u.Path != tc.path ||
				u.Query().Get("state") != state || len(u.Query()) != 1 {
				t.Fatal("wrong owner route or missing CSRF challenge")
			}
			var data struct {
				Name        string
				URL         string
				Redirect    string `json:"redirect_url"`
				Public      *bool
				Permissions map[string]string `json:"default_permissions"`
				Events      []string          `json:"default_events"`
				OAuth       bool              `json:"request_oauth_on_install"`
				Hook        json.RawMessage   `json:"hook_attributes"`
			}
			if json.Unmarshal([]byte(manifest), &data) != nil || data.Public == nil || *data.Public || data.OAuth ||
				len(data.Events) != 0 || data.Hook != nil || data.Redirect != testManifestCallback ||
				!strings.Contains(data.Name, "SpareMill") || data.URL == "" ||
				strings.Contains(manifest, "private-project") || strings.Contains(manifest, state) {
				t.Fatal("registration must keep the app private and send only required registration data")
			}
			want := map[string]string{"administration": "write", "actions": "write"}
			if tc.preview {
				want["contents"] = "read"
			}
			if !maps.Equal(data.Permissions, want) {
				t.Fatal("unexpected default permissions")
			}
		})
	}
}

func TestManifestRejectsUnverifiedOwner(t *testing.T) {
	for _, body := range []string{
		`{"login":"other","type":"Organization"}`,
		`{"login":"team","type":"Bot"}`,
		`{"message":"secret-sentinel"}`,
	} {
		mockAPI(t, func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, body)
		})
		u, manifest, err := Registration(context.Background(), "team/project", "challenge-state-0123456789abcdef", testManifestCallback, "abc123", RegistrationOptions{})
		if err == nil || u != "" || manifest != "" || strings.Contains(err.Error(), "secret-sentinel") {
			t.Fatal("owner lookup must fail closed without exposing response details")
		}
	}
}

func TestManifestConversion(t *testing.T) {
	const code = "test-code-0123456789abcdef"
	key, _ := credentials(t)
	response := map[string]any{
		"id": key.AppID, "slug": "sparemill-team", "owner": map[string]string{"login": "TEAM"},
		"pem": key.PrivateKey, "client_secret": "unused-secret", "webhook_secret": "unused-secret",
	}
	mockAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/app-manifests/"+code+"/conversions" || r.Header.Get("Authorization") != "" {
			t.Fatal("manifest conversion did not use the one-time code as its only credential")
		}
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(response)
	})
	// GitHub's conversion response can omit "public" and has no installation ID.
	creds, err := Convert(context.Background(), "team/project", code)
	if err != nil || creds.AppID != key.AppID || creds.InstallationID != 0 || creds.PrivateKey != key.PrivateKey ||
		InstallURL(creds.Slug) != "https://github.com/apps/sparemill-team/installations/new" {
		t.Fatal("valid private App conversion failed")
	}
	for k, bad := range map[string]any{
		"id": 0, "slug": "../another", "public": true, "pem": "unused-secret",
		"owner": map[string]string{"login": "other"},
	} {
		old := response[k]
		response[k] = bad
		got, err := Convert(context.Background(), "team/project", code)
		if got != (Credentials{}) || err == nil || strings.Contains(err.Error(), code) ||
			strings.Contains(err.Error(), "unused-secret") || strings.Contains(err.Error(), "PRIVATE KEY") {
			t.Errorf("conversion with invalid %s accepted or leaked credentials", k)
		}
		response[k] = old
	}
}

func TestManifestRejectsUnsafeInputAndRedirect(t *testing.T) {
	const code = "test-code-0123456789abcdef"
	calls := 0
	mockAPI(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Location", "https://redirect.invalid/"+code)
		w.WriteHeader(http.StatusTemporaryRedirect)
	})
	for _, tc := range []struct{ repo, redirect string }{
		{"team/.", testManifestCallback}, {"team/..", testManifestCallback},
		{"team/project", "https://remote.invalid/github-app/return"},
		{"team/project", "http://127.0.0.1:8786@remote.invalid/github-app/return"},
		{"team/project", testManifestCallback + "?forward=1"},
	} {
		if _, _, err := Registration(context.Background(), tc.repo, "challenge-state-0123456789abcdef", tc.redirect, "abc123", RegistrationOptions{}); err == nil {
			t.Error("unsafe manifest callback or repository accepted")
		}
	}
	for _, value := range []string{"", "//evil", "../escape", "x#fragment", code + "?x", strings.Repeat("z", 257)} {
		if InstallURL(value) != "" {
			t.Error("untrusted slug accepted")
		}
		if _, err := Convert(context.Background(), "team/project", value); err == nil {
			t.Error("untrusted manifest code accepted")
		}
	}
	if calls != 0 {
		t.Fatal("malformed code sent to GitHub")
	}
	got, err := Convert(context.Background(), "team/project", code)
	if calls != 1 || got != (Credentials{}) || err == nil || strings.Contains(err.Error(), code) {
		t.Fatal("manifest conversion followed redirect or disclosed single-use code")
	}
}
