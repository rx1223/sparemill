package apps

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestHostedLifecycle(t *testing.T) {
	for _, scope := range []string{"repository", "account"} {
		t.Run(scope, func(t *testing.T) {
			dir, _ := multiFixture(t, false)
			upstream := http.DefaultTransport
			var denied atomic.Bool
			var writes atomic.Int32
			http.DefaultTransport = monitorTransport(func(r *http.Request) (*http.Response, error) {
				if !strings.Contains(r.URL.Path, "/actions/variables") {
					return upstream.RoundTrip(r)
				}
				if r.URL.Path != "/repos/org/first/actions/variables/SPAREMILL_HOSTED" {
					return nil, fmt.Errorf("unexpected variable request")
				}
				w := httptest.NewRecorder()
				switch {
				case denied.Load():
					w.WriteHeader(403)
				case r.Method == "GET":
					fmt.Fprint(w, `{"name":"SPAREMILL_HOSTED","value":"local"}`)
				case r.Method == "PATCH":
					var value struct{ Name, Value string }
					if json.NewDecoder(r.Body).Decode(&value) != nil || value.Name != "SPAREMILL_HOSTED" || value.Value != "local" {
						return nil, fmt.Errorf("expected reset to local")
					}
					writes.Add(1)
					w.WriteHeader(204)
				default:
					return nil, fmt.Errorf("unexpected method")
				}
				return w.Result(), nil
			})
			h := openMulti(t, dir)
			c := h.current()
			s := c.settings
			enabled := true
			options := &repositoryOptions{HostedFallback: &enabled}
			tooBig := s
			tooBig.CPUs = 4
			if c.apply(tooBig, true, options) == nil || writes.Load() != 0 {
				t.Fatal("allowed an undersized cloud route")
			}
			denied.Store(true)
			if c.apply(s, true, options) == nil || h.snapshot().find("").Settings.HostedFallback {
				t.Fatal("enabled fallback without Variables access")
			}
			denied.Store(false)
			requireOK(t, c.apply(s, true, options))
			if writes.Load() != 1 {
				t.Fatal("write access not verified")
			}
			id := h.snapshot().find("").GitHubID
			change := func(action string) error {
				if scope == "account" {
					return h.changeAccount(id, action)
				}
				return h.change(s.Repository, action)
			}
			denied.Store(true)
			enabled = false
			if c.apply(s, true, options) == nil {
				t.Fatal("disabled without a reset")
			}
			for _, action := range []string{"pause", "disconnect"} {
				if change(action) == nil {
					t.Fatalf("%s without reset", action)
				}
				state := h.snapshot()
				row := state.find(s.Repository)
				if row == nil || !row.Settings.HostedFallback || row.Paused || state.blocked(id) || row.Settings.GitHubToken == "" {
					t.Fatal("lost prior settings after failure")
				}
			}
			denied.Store(false)
			requireOK(t, change("pause"))
			if writes.Load() < 2 {
				t.Fatal("missing reset before pause")
			}
			requireOK(t, change("resume"))
			before := writes.Load()
			requireOK(t, change("disconnect"))
			if writes.Load() <= before || h.snapshot().find(s.Repository) != nil {
				t.Fatal("missing reset on disconnect")
			}
		})
	}
}
