package apps

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rx1223/sparemill/internal/store"
)

func TestRepositorySlug(t *testing.T) {
	for input, want := range map[string]string{
		" Example/build ":                     "Example/build",
		"https://github.com/Example/build/":   "Example/build",
		"github.com/Example/build":            "Example/build",
		"https://GITHUB.COM/Example/CI.git":   "Example/CI",
		"git@github.com:Example/CI.git":       "Example/CI",
		"Example/build.git":                   "Example/build.git",
		"https://github.com.evil.test/a/b":    "",
		"https://github.com/Example/CI/pull":  "",
		"https://github.com/Example/CI?key=x": "",
		"https://a:b@github.com/Example/CI":   "",
		"example/..":                          "",
		"github.com/example/.git":             "",
	} {
		if got := repositorySlug(input); got != want {
			t.Errorf("repositorySlug(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestRepositorySetupKeepsOnlyPublicFieldsOnError(t *testing.T) {
	app := adminTestPanel(t, t.TempDir())
	save := func(path, repository string) *httptest.ResponseRecorder {
		form := url.Values{"repository": {repository}, "token": {"secret-setup-test"}, "cpus": {"3"}, "memory": {"4096"}}
		return runnerRequest(http.HandlerFunc(app.panel), "POST", path, form)
	}
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	http.DefaultTransport = monitorTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.URL.String() != "https://api.github.com/repos/Example/CI" || r.Header.Get("Authorization") != "Bearer secret-setup-test" {
			t.Fatalf("unexpected GitHub request %s %s", r.Method, r.URL)
		}
		w := httptest.NewRecorder()
		w.WriteHeader(404)
		return w.Result(), nil
	})
	w := save("/settings", "https://github.com/Example/CI.git")
	page := w.Body.String()
	if w.Code != 400 || !strings.Contains(page, `name="repository" value="Example/CI"`) || !strings.Contains(page, `value="4096"`) || !strings.Contains(page, "组织若要求审批") || strings.Contains(page, "secret-setup-test") {
		t.Fatal("failed setup must preserve the public draft, show a recovery action and clear the token")
	}
	for _, path := range []string{"/settings", "/settings?token=secret-setup-test"} {
		w = save(path, "https://secret-setup-test@github.com/a/b")
		if w.Code != 400 || strings.Contains(w.Body.String(), "secret-setup-test") {
			t.Fatal("untrusted repo input or query must not be echoed")
		}
	}
	if app.settings.Repository != "" || app.engine != nil {
		t.Fatal("a failed configuration activated the repository")
	}
}

func TestRepositorySetupRedirectsAfterVerifyingAccess(t *testing.T) {
	app := adminTestPanel(t, t.TempDir())
	panel := http.HandlerFunc(app.panel)
	const saved = "已连接 Example/CI 并保存配置"
	if strings.Contains(runnerRequest(panel, "GET", "/?notice=configured", nil).Body.String(), "已验证任务列表") {
		t.Fatal("a notice parameter cannot announce success on an unconfigured panel")
	}
	old := http.DefaultTransport
	defer func() { app.stopMaintain(); http.DefaultTransport = old }()
	http.DefaultTransport = monitorTransport(func(r *http.Request) (*http.Response, error) {
		body := "{}"
		if r.URL.Path == "/repos/Example/CI" {
			body = `{"private":true,"visibility":"private","full_name":"Example/CI","default_branch":"main"}`
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	form := url.Values{"repository": {"https://github.com/Example/CI"}, "token": {"initial-test-token"}, "cpus": {"2"}, "memory": {"3072"}}
	for _, next := range []string{"/?notice=configured#invite-devices", "/?notice=configured"} {
		w := runnerRequest(panel, "POST", "/settings", form)
		if w.Code != 303 || w.Header().Get("Location") != next {
			t.Fatalf("save returned %d, location %q", w.Code, w.Header().Get("Location"))
		}
		form.Del("token") // An edit retains the already verified token.
		page := runnerRequest(panel, "GET", "/?notice=configured", nil).Body.String()
		if !strings.Contains(page, saved) || strings.Contains(page, "initial-test-token") {
			t.Fatal("redirected GET must confirm the repository without a credential")
		}
	}
}

func TestRunnerLossRetrySettingAcrossPanelCLIAndRestart(t *testing.T) {
	dir := t.TempDir()
	app := adminTestPanel(t, dir)
	panel := http.HandlerFunc(app.panel)
	old := http.DefaultTransport
	defer func() { app.stopMaintain(); http.DefaultTransport = old }()
	http.DefaultTransport = monitorTransport(func(r *http.Request) (*http.Response, error) {
		body := "{}"
		if r.URL.Path == "/repos/Example/CI" {
			body = `{"private":true,"visibility":"private","full_name":"Example/CI","default_branch":"main"}`
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	checkState := func(want bool) {
		t.Helper()
		status := adminRequest(t, app, "GET", "/cli/status", "", 200)
		page := runnerRequest(panel, "GET", "/", nil).Body.String()
		if status["auto_retry_runner_loss"] != want || strings.Contains(page, `name="autoRetryRunnerLoss" checked`) != want {
			t.Fatalf("control panel and CLI should both show retry = %t", want)
		}
	}
	checkState(false)

	form := url.Values{"repository": {"Example/CI"}, "token": {"test-token"}, "cpus": {"2"}, "memory": {"3072"}, "autoRetryRunnerLoss": {"on", "off"}}
	if w := runnerRequest(panel, "POST", "/settings", form); w.Code != http.StatusSeeOther {
		t.Fatalf("enabling retry returned %d", w.Code)
	}
	checkState(true)
	cfg := `{"repository":"Example/CI","cpus":2,"memory_mib":3072}`
	adminRequest(t, app, "POST", "/cli/configure", cfg, 200)
	checkState(true) // A CLI client that omits the flag preserves the saved preference.
	var saved savedConfiguration
	if err := store.Load(filepath.Join(dir, "settings.json"), &saved); err != nil || !saved.AutoRetryRunnerLoss {
		t.Fatalf("saved retry setting = %t, load error = %v", saved.AutoRetryRunnerLoss, err)
	}
	app.stopMaintain()
	app = adminTestPanel(t, dir)
	panel = http.HandlerFunc(app.panel)
	if err := app.apply(saved.Settings, false, nil); err != nil {
		t.Fatal(err)
	}
	checkState(true)
	form.Set("cpus", "0")
	form.Set("autoRetryRunnerLoss", "off")
	if w := runnerRequest(panel, "POST", "/settings", form); w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), `name="autoRetryRunnerLoss" checked`) {
		t.Fatal("invalid save should show the attempted preference")
	}
	checkState(true) // A failed edit changes only the draft.
	form.Set("cpus", "2")
	if w := runnerRequest(panel, "POST", "/settings", form); w.Code != http.StatusSeeOther {
		t.Fatalf("disabling retry returned %d", w.Code)
	}
	checkState(false)
	for _, flag := range []string{"true", "false"} {
		withFlag := strings.TrimSuffix(cfg, "}") + `,"auto_retry_runner_loss":` + flag + "}"
		adminRequest(t, app, "POST", "/cli/configure", withFlag, 200)
		checkState(flag == "true")
	}
}
