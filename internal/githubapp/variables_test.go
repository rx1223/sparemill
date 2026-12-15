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

func TestManifestVariableWriteIsIndependentOfWorkflowRead(t *testing.T) {
	mockAPI(t, func(http.ResponseWriter, *http.Request) { t.Fatal("unexpected GitHub lookup") })
	for _, tc := range []struct {
		owner              string
		preview, variables bool
	}{
		{"", false, true},
		{"Team", true, true},
		{"Team", true, false},
		{"", false, false},
	} {
		_, raw, err := RegistrationForOwner(context.Background(), tc.owner, "state", testManifestCallback, "abc123", tc.preview, tc.variables)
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
		if tc.preview {
			want["contents"] = "read"
		}
		if tc.variables {
			want["actions_variables"] = "write"
		}
		if !maps.Equal(manifest.Permissions, want) {
			t.Errorf("preview=%t variables=%t: got %v, want %v", tc.preview, tc.variables, manifest.Permissions, want)
		}
	}
}

func TestVariableSourceRestrictsRepositoryPermissionsAndTokenCache(t *testing.T) {
	creds, key := credentials(t)
	creds.InstallationID, creds.TokenPolicy = 42, ciWithPreview
	ci, err := NewSource(creds, "team/project")
	if err != nil {
		t.Fatal(err)
	}
	ciPermissions := map[string]string{"actions": "write", "administration": "write", "contents": "read", "metadata": "read"}
	variablePermissions := map[string]string{"actions_variables": "write", "metadata": "read"}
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
		want := variablePermissions
		if calls == 0 {
			want = ciPermissions
		}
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
	check(ci, "ghs_fake.1")
	variables := ci.VariableSource()
	check(variables, "ghs_fake.2")
	check(variables, "ghs_fake.2")
	check(ci, "ghs_fake.1")
	variables.Invalidate("ghs_fake.2")
	check(variables, "ghs_fake.3")
	check(ci, "ghs_fake.1")
}

func TestVariableSourceDeniesUnexpectedTokenGrants(t *testing.T) {
	creds, _ := credentials(t)
	creds.InstallationID = 42
	ci, err := NewSource(creds, "team/project")
	if err != nil {
		t.Fatal(err)
	}
	variables := ci.VariableSource()
	for _, tc := range []struct {
		name        string
		repo        string
		permissions map[string]string
	}{
		{"missing write", "team/project", map[string]string{"actions_variables": "read", "metadata": "read"}},
		{"extra privilege", "team/project", map[string]string{"actions_variables": "write", "metadata": "read", "actions": "write"}},
		{"wrong repository", "team/other", map[string]string{"actions_variables": "write", "metadata": "read"}},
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
			if token, err := variables.Token(context.Background()); !errors.Is(err, errResponse) || token != "" {
				t.Fatal("accepted an improperly scoped variable token")
			}
		})
	}
}
