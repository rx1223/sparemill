package coordinator

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/rx1223/sparemill/internal/githubapp"
)

type testInstallation struct {
	calls       int
	invalidated []string
	err         error
}

func (s *testInstallation) Token(context.Context) (string, error) {
	s.calls++
	if s.err != nil {
		return "", s.err
	}
	return fmt.Sprintf("app-secret-%d", s.calls), nil
}

func (s *testInstallation) Invalidate(token string) {
	s.invalidated = append(s.invalidated, token)
}

func TestAppRefreshOnlyRetriesReadsOnce(t *testing.T) {
	for _, tc := range []struct {
		name, method, path string
		statuses           []int
		want               error
	}{
		{"rotate", "GET", "/actions/runs", []int{401, 200}, nil},
		{"denied", "GET", "/actions/runs", []int{401, 401}, githubapp.ErrAccessDenied},
		{"forbidden", "GET", "/actions/runs", []int{403}, apiStatus(403)},
		{"dispatch", "POST", "/actions/workflows/test.yml/dispatches", []int{401}, githubapp.ErrAccessDenied},
		{"jit", "POST", "/actions/runners/generate-jitconfig", []int{401}, githubapp.ErrAccessDenied},
		{"rerun", "POST", "/actions/jobs/123/rerun", []int{401}, githubapp.ErrAccessDenied},
		{"delete", "DELETE", "/actions/runners/123", []int{401}, githubapp.ErrAccessDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newGitHubAPI("team/project", "pat-secret")
			src := &testInstallation{}
			api.app = src
			var rejected []string
			n := 0
			api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
				n++
				token := fmt.Sprintf("app-secret-%d", n)
				if n > len(tc.statuses) || r.Header.Get("Authorization") != "Bearer "+token ||
					r.Method != tc.method || r.URL.String() != api.base+tc.path {
					t.Fatal("unexpected replay or wrong GitHub credentials")
				}
				status := tc.statuses[n-1]
				if status == 401 {
					rejected = append(rejected, token)
				}
				if status == 200 {
					return queueReply(200, map[string]bool{"ok": true}), nil
				}
				return queueReply(status, map[string]string{"message": token}), nil
			})
			var out struct{ OK bool }
			err := api.request(context.Background(), tc.method, tc.path, nil, &out)
			if !errors.Is(err, tc.want) || out.OK != (err == nil) || strings.Contains(fmt.Sprint(err), "secret") ||
				n != len(tc.statuses) || src.calls != n || !slices.Equal(src.invalidated, rejected) {
				t.Fatal("incorrect error, invalidation, or refresh behavior")
			}
		})
	}
}

func TestAppKeyFailureKeepsPATInactiveUntilExplicitSwitch(t *testing.T) {
	cfg := Settings{
		Repository: "team/project", GitHubToken: "pat-secret", CPUs: 2, MemoryMiB: 2048,
		AuthMode: "app", GitHubApp: &AppInstallation{AppID: 10, InstallationID: 20, KeyRef: strings.Repeat("a", 32)},
	}
	dir := t.TempDir()
	c, err := New(cfg, dir)
	if err != nil {
		t.Fatal(err)
	}
	c.api.client.Transport = transport(func(*http.Request) (*http.Response, error) {
		t.Fatal("missing App key must never cause PAT fallback")
		return nil, nil
	})
	if err := c.Check(context.Background()); err == nil || strings.Contains(err.Error(), cfg.GitHubToken) ||
		strings.Contains(err.Error(), cfg.GitHubApp.KeyRef) || c.api.token != "" {
		t.Fatal("missing App key was accepted or leaked credentials")
	}
	for _, mode := range []string{"pat", ""} { // Explicit selection and pre-App settings.
		cfg.AuthMode = mode
		c, err := New(cfg, dir)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			n++
			if r.Header.Get("Authorization") != "Bearer "+cfg.GitHubToken {
				t.Fatal("PAT was not used")
			}
			return queueReply(401, map[string]string{"message": cfg.GitHubToken}), nil
		})
		err = c.api.request(context.Background(), "GET", "", nil, nil)
		if !errors.Is(err, apiStatus(401)) || n != 1 || strings.Contains(err.Error(), cfg.GitHubToken) {
			t.Fatal("PAT errors must not refresh, replay or expose a credential")
		}
	}
}

func TestAppRevocationEndsExistingLeases(t *testing.T) {
	f, c := newFixture(t)
	ctx := context.Background()
	lease, err := c.Claim(ctx, "worker", 4, 4096, "arm64")
	if err != nil || lease == nil {
		t.Fatalf("test lease: %v", err)
	}
	src := &testInstallation{err: githubapp.ErrUnavailable}
	c.api.app = src
	c.api.client.Transport = transport(func(*http.Request) (*http.Response, error) {
		t.Fatal("attempted an API request despite App token failure")
		return nil, nil
	})
	f.now = f.now.Add(scanInterval)
	if err := c.Renew(ctx, "worker", lease.ID); err != nil {
		t.Fatalf("temporary installation token outage did not respect grace: %v", err)
	}
	src.err = githubapp.ErrNotInstalled
	f.now = f.now.Add(scanInterval)
	if err := c.Renew(ctx, "worker", lease.ID); !errors.Is(err, ErrLeaseInvalid) || c.Active() != 0 || f.open().Active() != 0 {
		t.Fatal("removing App access must retire the lease durably")
	}
	if b, err := os.ReadFile(c.file); err != nil || strings.Contains(string(b), "secret") {
		t.Fatal("missing or unsafe lease journal")
	}
}
