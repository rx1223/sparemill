package apps

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestNativeConfigurationRejectsStaleRepositoryPolicy(t *testing.T) {
	ctx := context.Background()
	dir, _ := multiFixture(t, false)
	h := openMulti(t, dir)
	c := h.current()
	revision := func() string {
		t.Helper()
		// Use the cached queue to keep the test independent of async checks.
		c.native.mu.Lock()
		c.native.engine, c.native.checked = c.engine, time.Now()
		c.native.mu.Unlock()
		raw, _ := c.DesktopSnapshot("en")
		rev, _ := raw.(map[string]any)["configuration_revision"].(string)
		if rev == "" || strings.Contains(rev, "fixture-first") {
			t.Fatal("missing or unsafe native configuration revision")
		}
		return rev
	}
	const base = `{"repository":"org/first","cpus":2,"memory_mib":2048,"trusted_branches":`
	adminRequest(t, c, "POST", "/cli/configure", base+"true}", http.StatusOK)
	fields := map[string]string{
		"connection_id": "org/first", "repository": "org/first", "auth_mode": "pat",
		"cpus": "4", "memory_mib": "2048", "default_arch": "arm64",
		"trusted_branches": "true", "revision": revision(),
	}
	// An administrator restricts PRs after the window's last refresh.
	adminRequest(t, c, "POST", "/cli/configure", base+"false}", http.StatusOK)
	for lang, hint := range map[string]string{"en": "Reload", "zh-CN": "重新载入"} {
		if _, err := h.DesktopAction(ctx, "configure", fields, lang); err == nil || !strings.Contains(err.Error(), hint) {
			t.Fatal("stale policy was not rejected with a localized reload prompt")
		}
	}
	check := func(cpus int) {
		t.Helper()
		saved := h.snapshot().find("org/first").Settings
		if saved.TrustedBranches || saved.CPUs != cpus || saved.GitHubToken != "fixture-first" {
			t.Fatal("unexpected repository settings or credential change")
		}
	}
	check(2)
	fields["revision"], fields["trusted_branches"] = revision(), "false"
	_, err := h.DesktopAction(ctx, "configure", fields, "en")
	requireOK(t, err)
	check(4)
	// Old desktop clients send no revision and continue to work.
	delete(fields, "revision")
	fields["cpus"] = "3"
	_, err = h.DesktopAction(ctx, "configure", fields, "en")
	requireOK(t, err)
	check(3)
}
