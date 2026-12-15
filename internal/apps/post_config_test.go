package apps

import (
	"bytes"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/deviceapi"
)

func TestServeAddressUsesOnlyPrivateExclusiveHTTPSDeviceMapping(t *testing.T) {
	good := `{"TCP":{"8443":{"HTTPS":true}},"Web":{"ci.example.ts.net:8443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:8787/"}}}}}`
	for _, tc := range []struct{ input, want string }{
		{good, "https://ci.example.ts.net:8443"},
		{strings.ReplaceAll(good, "8443", "443"), "https://ci.example.ts.net"},
		{strings.Replace(good, "127.0.0.1", "localhost", 1), "https://ci.example.ts.net:8443"},
		{strings.ReplaceAll(good, "8787", "8786"), ""},
		{strings.Replace(good, "true", "false", 1), ""},
		{strings.Replace(good, "ci.example.ts.net:8443", "ci.example.ts.net:443", 1), ""},
		{strings.Replace(good, `"/":`, `"/v1":{"Proxy":"http://localhost:8786"},"/":`, 1), ""},
		{strings.Replace(good, `"TCP"`, `"AllowFunnel":{"ci.example.ts.net:8443":true},"TCP"`, 1), ""},
		{strings.Replace(good, `"TCP"`, `"Foreground":{"session":{}},"TCP"`, 1), ""},
		{strings.Replace(good, `"ci.example.ts.net:8443"`, `"other.example.ts.net:8443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:8787"}}},"ci.example.ts.net:8443"`, 1), ""},
		{strings.Replace(good, "ci.example.ts.net", "ci.example.ts.net@evil.example", 1), ""},
		{"null", ""}, {"invalid", ""},
	} {
		if got := suggestedServeAddress([]byte(tc.input)); got != tc.want {
			t.Errorf("Serve address = %q, want %q (%s)", got, tc.want, tc.input)
		}
	}
}

func TestPanelInvitationRefreshDoesNotRotateOrLeak(t *testing.T) {
	app := adminTestPanel(t, t.TempDir())
	attachCheckFixture(app)
	app.settings.Repository, app.engine = "example/build", &coordinator.Coordinator{}
	panel := http.HandlerFunc(app.panel)
	method := func(post, path string, fields url.Values) *httptest.ResponseRecorder {
		return runnerRequest(panel, post, path, fields)
	}
	issued := method("POST", "/invite", url.Values{"view": {"current"}, "mode": {"local"}})
	if issued.Code != 303 || !strings.HasPrefix(issued.Header().Get("Location"), "/invite/current?batch=") {
		t.Fatalf("unexpected invitation redirect: %d", issued.Code)
	}
	items := app.reg.PanelBatch("")
	if len(items) != 1 {
		t.Fatal("expected one invitation")
	}
	addr, code := items[0].Address, items[0].Code
	if addr != "http://"+deviceAddr || code == "" {
		t.Fatal("expected same-host invite")
	}
	if strings.Contains(issued.Body.String(), code) || strings.Contains(method("GET", "/", nil).Body.String(), code) {
		t.Fatal("invite exposed on unrelated page or redirect")
	}
	for range 2 {
		res := method("GET", "/invite/current", nil)
		if res.Code != 200 || strings.Count(res.Body.String(), code) != 1 || !strings.Contains(res.Body.String(), "仅在这台机器") {
			t.Fatal("refresh lost same-host invite")
		}
	}
	if res := method("POST", "/invite", url.Values{"mode": {"team"}, "address": {"http://127.0.0.1:8787"}}); res.Code != 400 {
		t.Fatal("employee invite accepted a local-only URL")
	}
	api := deviceapi.Handler(app.reg, app, coordinator.ErrLeaseInvalid)
	r := httptest.NewRequest("POST", "/v1/pair", strings.NewReader(`{"name":"Test","code":"`+code+`"}`))
	w := httptest.NewRecorder()
	api.ServeHTTP(w, r)
	if w.Code != 200 || strings.Contains(method("GET", "/invite/current", nil).Body.String(), code) {
		t.Fatal("refreshed invite unusable or visible after use")
	}
	// A code issued by the CLI never appears on the panel's previous result page.
	cliCode := testPairingCode(t, app.reg)
	if strings.Contains(method("GET", "/invite/current", nil).Body.String(), cliCode) {
		t.Fatal("CLI invite exposed on shared panel page")
	}
}

func TestWorkflowEditorTargetsActualBranchAndBundledYAML(t *testing.T) {
	info := coordinator.WorkflowSetup{Repository: "team/repo", Branch: "release/v2+ci", Status: "missing"}
	v := workflowSetupLinks(info, nil)
	link, err := url.Parse(v.NewFileURL)
	if err != nil || link.Host != "github.com" || link.EscapedPath() != "/team/repo/new/release%2Fv2+ci" || link.Query().Get("filename") != ".github/workflows/smoke.yml" || link.Query().Get("value") != string(coordinator.SmokeWorkflowYAML()) {
		t.Fatalf("editor URL did not round-trip branch, filename and workflow")
	}
	for _, state := range []string{"missing", "ready", "disabled", "different"} {
		info.Status = state
		v := workflowSetupLinks(info, nil)
		var page bytes.Buffer
		if err := workflowSetupPage.ExecuteTemplate(&page, "page", v); err != nil {
			t.Fatal(err)
		}
		content := html.UnescapeString(page.String())
		if strings.Contains(content, "#ZgotmplZ") || !strings.Contains(content, v.FileURL) && state != "disabled" || strings.Contains(content, "/new/") != (state == "missing") || !strings.Contains(content, string(coordinator.SmokeWorkflowYAML())) {
			t.Fatalf("bad workflow setup render for state %s", state)
		}
		if state == "missing" && !strings.Contains(content, v.NewFileURL) {
			t.Fatal("HTML link doesn't match editor URL")
		}
	}
	app := adminTestPanel(t, t.TempDir())
	res := runnerRequest(http.HandlerFunc(app.panel), "GET", "/smoke/setup", nil)
	if res.Code != http.StatusSeeOther || res.Header().Get("Location") != "/#repo-setup" {
		t.Fatal("unconfigured Coordinator did not route back to settings")
	}
}
