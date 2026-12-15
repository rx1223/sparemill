package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func metadataToken() string {
	return fmt.Sprintf(`{"token":"metadata-only","expires_at":%q,"permissions":{"metadata":"read"}}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
}

func TestPrivateRepositoriesAndIndependentJobTokens(t *testing.T) {
	creds, key := credentials(t)
	creds.InstallationID = 42
	var calls int
	mockAPI(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch r.Method + " " + r.URL.RequestURI() {
		case "POST /app/installations/42/access_tokens":
			verifyJWT(t, r, &key.PublicKey)
			body, _ := io.ReadAll(r.Body)
			switch string(body) {
			case `{"permissions":{"metadata":"read"}}`:
				io.WriteString(w, metadataToken())
			case `{"repositories":["project"]}`:
				io.WriteString(w, tokenJSON(1))
			case `{"repositories":["another"]}`:
				io.WriteString(w, strings.Replace(tokenJSON(2), "Team/Project", "Team/Another", 1))
			default:
				t.Fatal("requested a token with unexpected permissions")
			}
		case "GET /installation/repositories?per_page=100&page=1", "GET /installation/repositories?per_page=100&page=2":
			if r.Header.Get("Authorization") != "Bearer metadata-only" {
				t.Fatal("only the metadata token may be used in the picker")
			}
			w.Header().Set("Link", `<https://unexpected.invalid/next>; rel="next"`)
			var rows []map[string]any
			if r.URL.Query().Get("page") == "1" {
				for _, repo := range []string{"Team/Project", "team/PROJECT", "team/..", "other/project", "team/repo?bad", "team/more/parts"} {
					rows = append(rows, map[string]any{"full_name": repo, "private": true, "visibility": "private"})
				}
				for _, flag := range []string{"archived", "disabled"} {
					rows = append(rows, map[string]any{"full_name": "team/" + flag, "private": true, "visibility": "private", flag: true})
				}
				rows = append(rows, map[string]any{"full_name": "team/internal", "private": true, "visibility": "internal"})
				for len(rows) < 100 {
					rows = append(rows, map[string]any{"full_name": "team/public", "private": false, "visibility": "public", "description": strings.Repeat("x", 7200)})
				}
			} else {
				rows = append(rows, map[string]any{"full_name": "Team/Another", "private": true, "visibility": "private"})
			}
			json.NewEncoder(w).Encode(map[string]any{"total_count": 101, "repositories": rows})
		default:
			t.Fatal("unexpected GitHub endpoint")
		}
	})

	ctx := context.Background()
	repos, err := PrivateRepositories(ctx, creds, "team/project")
	if err != nil || !slices.Equal(repos, []string{"Team/Another", "Team/Project"}) || calls != 3 {
		t.Fatalf("unexpected repository picker result: %v %v", repos, err)
	}
	var sources []*Source
	for _, repo := range []string{"team/project", "team/another"} {
		src, err := NewSource(creds, repo)
		if err != nil {
			t.Fatal(err)
		}
		sources = append(sources, src)
	}
	for pass := 0; pass < 2; pass++ {
		for i, source := range sources {
			if tok, err := source.Token(ctx); err != nil || tok != fmt.Sprintf("ghs_73.fake.%d", i+1) {
				t.Fatal("repository received the wrong installation token")
			}
		}
	}
	if calls != 5 {
		t.Fatal("expected each token to be minted exactly once")
	}
}

func TestPrivateRepositoriesRejectsUnsafeResponses(t *testing.T) {
	creds, _ := credentials(t)
	if _, err := PrivateRepositories(context.Background(), creds, "team/project"); !errors.Is(err, ErrNotInstalled) {
		t.Fatal("an App without an installation cannot list repositories")
	}
	creds.InstallationID = 42
	for _, tc := range []struct {
		name, token, page string
		status            int
	}{
		{"excess-permissions", strings.Replace(metadataToken(), `"metadata":"read"`, `"metadata":"read","administration":"write"`, 1), "", 0},
		{"expired", `{"token":"metadata-only","permissions":{"metadata":"read"},"expires_at":"2024-01-01T00:00:00Z"}`, "", 0},
		{"malformed", metadataToken(), "metadata-only", 200},
		{"redirect", metadataToken(), "metadata-only", 302},
		{"denied", metadataToken(), "metadata-only", 403},
		{"missing-list", metadataToken(), `{"total_count":0}`, 200},
		{"incomplete", metadataToken(), `{"total_count":1,"repositories":[]}`, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mockAPI(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "POST" {
					io.WriteString(w, tc.token)
					return
				}
				if tc.status == 0 {
					t.Fatal("attempted to use an invalid metadata token")
				}
				w.Header().Set("Location", "https://unexpected.invalid/redirect")
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.page)
			})
			got, err := PrivateRepositories(context.Background(), creds, "team/project")
			if got != nil || err == nil || strings.Contains(err.Error(), "metadata-only") {
				t.Fatal("unsafe response accepted or credential leaked")
			}
		})
	}
}
