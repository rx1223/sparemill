package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"
)

func TestManifestOptionalPermissions(t *testing.T) {
	mockAPI(t, func(http.ResponseWriter, *http.Request) { t.Fatal("unexpected GitHub lookup") })
	for _, tc := range []struct {
		owner                     string
		preview, variables, smart bool
	}{
		{"", false, true, false},
		{"Team", true, true, false},
		{"Team", true, false, false},
		{"", false, false, false},
		{"Team", false, false, true},
		{"", true, true, true},
	} {
		_, raw, err := RegistrationForOwner(context.Background(), tc.owner, "state", testManifestCallback, "abc123", RegistrationOptions{WorkflowRead: tc.preview, VariablesWrite: tc.variables, SmartFallback: tc.smart})
		if err != nil {
			t.Fatal(err)
		}
		var manifest struct {
			Permissions map[string]string `json:"default_permissions"`
		}
		if err := json.Unmarshal([]byte(raw), &manifest); err != nil {
			t.Fatal(err)
		}
		want := map[string]string{"actions": "write", "administration": "write"}
		if tc.smart {
			want["statuses"] = "write"
		}
		if tc.preview || tc.smart {
			want["contents"] = "read"
		}
		if tc.variables {
			want["actions_variables"] = "write"
		}
		if !maps.Equal(manifest.Permissions, want) {
			t.Errorf("preview=%t variables=%t smart=%t: got %v, want %v", tc.preview, tc.variables, tc.smart, manifest.Permissions, want)
		}
	}
}

func TestOptionalSourcesRestrictRepositoryPermissionsAndTokenCaches(t *testing.T) {
	creds, key := credentials(t)
	creds.InstallationID, creds.TokenPolicy = 42, ciWithPreview
	ci, err := NewSource(creds, "team/project")
	if err != nil {
		t.Fatal(err)
	}
	ciPermissions := map[string]string{"actions": "write", "administration": "write", "contents": "read", "metadata": "read"}
	sources := []struct {
		client      *Source
		permissions map[string]string
	}{
		{ci, ciPermissions},
		{ci.VariableSource(), map[string]string{"actions_variables": "write", "metadata": "read"}},
		{ci.StatusSource(), map[string]string{"statuses": "write", "metadata": "read"}},
		{ci.BranchSource(), map[string]string{"contents": "read", "metadata": "read"}},
	}
	calls := 0
	mockAPI(t, func(w http.ResponseWriter, r *http.Request) {
		verifyJWT(t, r, &key.PublicKey)
		if r.Method != http.MethodPost || r.URL.Path != "/app/installations/42/access_tokens" {
			t.Fatal("unexpected token endpoint")
		}
		var body struct {
			Repositories []string
			Permissions  map[string]string
		}
		if calls >= len(sources) {
			t.Fatal("token invalidation leaked across scopes")
		}
		want := sources[calls].permissions
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !slices.Equal(body.Repositories, []string{"project"}) || !maps.Equal(body.Permissions, want) {
			t.Fatalf("incorrect scope on token request %d: %+v", calls, body)
		}
		calls++
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{
			"token": fmt.Sprintf("ghs_fake.%d", calls), "expires_at": time.Now().Add(time.Hour),
			"repository_selection": "selected", "repositories": []map[string]string{{"full_name": "Team/Project"}},
			"permissions": want,
		})
	})
	check := func(source *Source, want string) {
		t.Helper()
		if got, err := source.Token(context.Background()); err != nil || got != want {
			t.Fatalf("unexpected cached token or scope (calls=%d, err=%v)", calls, err)
		}
	}
	for i, s := range sources {
		check(s.client, fmt.Sprintf("ghs_fake.%d", i+1))
	}
	for i, s := range sources {
		token := fmt.Sprintf("ghs_fake.%d", i+1)
		check(s.client, token)
		s.client.Invalidate(token)
	}
	// Refresh in order, making sure every cache was actually invalidated.
	calls = 0
	for i, s := range sources {
		check(s.client, fmt.Sprintf("ghs_fake.%d", i+1))
	}
	if calls != len(sources) {
		t.Fatal("not all scopes refreshed their tokens")
	}
}

func TestOptionalSourcesDenyUnexpectedTokenGrants(t *testing.T) {
	creds, _ := credentials(t)
	creds.InstallationID = 42
	ci, err := NewSource(creds, "team/project")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name        string
		source      *Source
		repo        string
		permissions map[string]string
	}{
		{"missing write", ci.VariableSource(), "team/project", map[string]string{"actions_variables": "read", "metadata": "read"}},
		{"extra privilege", ci.VariableSource(), "team/project", map[string]string{"actions_variables": "write", "metadata": "read", "actions": "write"}},
		{"wrong repository", ci.VariableSource(), "team/other", map[string]string{"actions_variables": "write", "metadata": "read"}},
		{"statuses read only", ci.StatusSource(), "team/project", map[string]string{"statuses": "read", "metadata": "read"}},
		{"statuses with contents", ci.StatusSource(), "team/project", map[string]string{"statuses": "write", "metadata": "read", "contents": "read"}},
		{"statuses wrong repository", ci.StatusSource(), "team/other", map[string]string{"statuses": "write", "metadata": "read"}},
		{"branch contents write", ci.BranchSource(), "team/project", map[string]string{"contents": "write", "metadata": "read"}},
		{"branch with statuses", ci.BranchSource(), "team/project", map[string]string{"contents": "read", "metadata": "read", "statuses": "write"}},
		{"branch wrong repository", ci.BranchSource(), "team/other", map[string]string{"contents": "read", "metadata": "read"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mockAPI(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusCreated)
				json.NewEncoder(w).Encode(map[string]any{
					"token": "ghs_fake.invalid", "expires_at": time.Now().Add(time.Hour),
					"repository_selection": "selected", "repositories": []map[string]string{{"full_name": tc.repo}},
					"permissions": tc.permissions,
				})
			})
			if token, err := tc.source.Token(context.Background()); !errors.Is(err, errResponse) || token != "" {
				t.Fatal("accepted an improperly scoped token")
			}
		})
	}
}
