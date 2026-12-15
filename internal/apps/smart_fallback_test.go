package apps

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

func TestSmartFallbackPerRepository(t *testing.T) {
	ctx := context.Background()
	dir, _ := multiFixture(t, false)
	h := openMulti(t, dir)
	check := func(repo string, enabled bool) {
		t.Helper()
		status := adminRequest(t, h.current(), "GET", "/cli/status", "", http.StatusOK)
		page := html.UnescapeString(runnerRequest(h, "GET", "/", nil).Body.String())
		if status["repository"] != repo || status["smart_fallback"] != enabled ||
			status["hosted_fallback"] != false || status["trusted_branches"] != false ||
			strings.Contains(page, `name="smartFallback" checked`) != enabled ||
			!strings.Contains(page, `type="hidden" name="smartFallback" value="off"`) {
			t.Fatalf("expected only Smart Fallback = %t on %s", enabled, repo)
		}
		for key, snippet := range map[string]string{"smart_fallback_yaml": smartWorkflow(false, false), "smart_fallback_matrix_yaml": smartWorkflow(false, true)} {
			if status[key] != snippet || !strings.Contains(page, snippet) ||
				!regexp.MustCompile(`uses: rx1223/sparemill/\.github/workflows/route\.yml@[a-f0-9]{40}\n`).MatchString(snippet) ||
				!strings.Contains(snippet, "actions: read\n      statuses: read") ||
				!strings.Contains(snippet, "runs-on: ${{ needs.route.result == 'success' && needs.route.outputs.attempt == github.run_attempt && ") || !strings.Contains(snippet, "|| 'ubuntu-latest' }}") ||
				strings.Contains(snippet, "SPAREMILL_HOSTED") || strings.Contains(snippet, "hosted-only:") {
				t.Errorf("workflow fragment %s missing or altered", key)
			}
		}
	}
	check("org/first", false)
	const cfg = `{"repository":"org/first","cpus":2,"memory_mib":2048`
	adminRequest(t, h.current(), "POST", "/cli/configure", cfg+`,"smart_fallback":true}`, http.StatusOK)
	adminRequest(t, h.current(), "POST", "/cli/configure", cfg+"}", http.StatusOK)
	check("org/first", true)
	requireOK(t, h.addWithPool(ctx, "org/first", "pat", "org/second", "", "fixture-second", allDevices))
	check("org/second", false)
	requireOK(t, h.change("org/first", "switch"))
	h.close()
	h = openMulti(t, dir)
	check("org/first", true)
	if !h.current().settings.AutoRetryRunnerLoss {
		t.Fatal("unrelated settings were reset on save")
	}
	fields := map[string]string{"repository": "org/first", "connection_id": "org/first", "cpus": "2", "memory_mib": "2048", "smart_fallback": "invalid"}
	if _, err := h.DesktopAction(ctx, "configure", fields, "en"); err == nil {
		t.Fatal("malformed policy accepted")
	}
	fields["smart_fallback"] = "false"
	_, err := h.DesktopAction(ctx, "configure", fields, "en")
	requireOK(t, err)
	check("org/first", false)
	form := url.Values{"repository": {"org/first"}, "connection_id": {"org/first"}, "cpus": {"2"}, "memory": {"2048"}, "smartFallback": {"on", "off"}}
	for _, enabled := range []bool{true, false} {
		if w := runnerRequest(h, "POST", "/settings", form); w.Code != http.StatusSeeOther {
			t.Fatalf("save smart fallback = %v returned %d", enabled, w.Code)
		}
		check("org/first", enabled)
		form.Set("smartFallback", "off")
	}
}

func TestSmartFallbackRequiresGitHubAppPermission(t *testing.T) {
	// The fixture permits only the standard CI scopes.
	dir, _ := multiFixture(t, true)
	h := openMulti(t, dir)
	s := h.current().settings
	enabled := true
	err := h.current().apply(s, true, &repositoryOptions{SmartFallback: &enabled})
	if err == nil || !strings.Contains(err.Error(), "提交状态") || h.snapshot().find("").Settings.SmartFallback {
		t.Fatal("failed to reject a GitHub App without Commit statuses permission")
	}
}

func TestSmartFallbackRegistrationOptIn(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		h := openMulti(t, t.TempDir())
		form := url.Values{"account_type": {"personal"}}
		if enabled {
			form.Set("smart_fallback_permissions", "true")
		}
		res := runnerRequest(h, "POST", "/github-connect", form)
		if res.Code != http.StatusSeeOther {
			t.Fatalf("registration failed with status %d", res.Code)
		}
		w := runnerRequest(h, "GET", res.Header().Get("Location"), nil)
		match := regexp.MustCompile(`name="manifest" value="([^"]+)"`).FindStringSubmatch(w.Body.String())
		if len(match) != 2 {
			t.Fatal("missing GitHub manifest")
		}
		var manifest struct {
			Permissions map[string]string `json:"default_permissions"`
		}
		requireOK(t, json.Unmarshal([]byte(html.UnescapeString(match[1])), &manifest))
		p := manifest.Permissions
		if (p["statuses"] == "write") != enabled || (p["contents"] == "read") != enabled || p["actions_variables"] != "" {
			t.Fatalf("unexpected GitHub permissions for Smart Fallback = %t: %v", enabled, p)
		}
	}
}

func TestSmartWorkflowMatchesSavedTrust(t *testing.T) {
	for _, trusted := range []bool{false, true} {
		for _, matrix := range []bool{false, true} {
			snippet := smartWorkflow(trusted, matrix)
			if strings.Contains(snippet, "allow-pr: false") == trusted ||
				strings.Contains(snippet, "slots: 8") != matrix ||
				strings.Contains(snippet, "strategy.job-index") != matrix ||
				strings.Count(snippet, "    with:") > 1 {
				t.Fatal(snippet)
			}
		}
	}
}
