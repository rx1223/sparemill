package apps

import (
	"bytes"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/protocol"
)

func TestPanelInvitationCanPairOneEmployee(t *testing.T) {
	app := adminTestPanel(t, t.TempDir())
	attachCheckFixture(app)
	app.settings.Repository = "example/build"
	app.engine = &coordinator.Coordinator{}
	panel := http.HandlerFunc(app.panel)
	post := func(address string) *httptest.ResponseRecorder {
		return runnerRequest(panel, "POST", "/invite", url.Values{"address": {address}})
	}
	const address = "https://ci.example.ts.net:8443"
	w := post(address + "/")
	if w.Code != http.StatusOK {
		t.Fatalf("create invite: %d", w.Code)
	}
	field := regexp.MustCompile(`id="pairing-invitation" readonly value="([^"]+)"`).FindStringSubmatch(w.Body.String())
	if len(field) != 2 {
		t.Fatal("copyable invitation missing")
	}
	parts := strings.Fields(html.UnescapeString(field[1]))
	if len(parts) != 2 || parts[0] != address || parts[1] == "" {
		t.Fatal("expected device API address followed by a code")
	}
	code := parts[1]
	if strings.Count(w.Body.String(), code) != 1 ||
		!strings.Contains(w.Body.String(), `id="copy-invitation"`) ||
		!strings.Contains(w.Body.String(), `src="/coordinator-invite.js"`) {
		t.Fatal("invitation must appear only as the value of the copyable field")
	}

	for _, bad := range []string{"http://ci.example", "https://ci.example/?code=secret", "https://user:password@ci.example"} {
		if w := post(bad); w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "secret") || strings.Contains(w.Body.String(), "password@") {
			t.Fatal("invalid or sensitive device address accepted or echoed")
		}
	}
	if w := runnerRequest(panel, "POST", "/invite?address=http://invalid.example", nil); w.Code != http.StatusBadRequest {
		t.Fatal("unexpected invite query must not rotate the invitation")
	}
	page := runnerRequest(panel, "GET", "/", nil).Body.String()
	if !strings.Contains(page, `name="address" type="url" value="`+address+`"`) || strings.Contains(page, code) {
		t.Fatal("reopening the panel should remember only the valid address")
	}

	// The actual device endpoint consumes the displayed code. Rejected invite
	// requests above must have left the original invitation live.
	api := deviceapi.Handler(app.reg, app, coordinator.ErrLeaseInvalid)
	payload, err := json.Marshal(protocol.PairRequest{Name: "Design Mac", Code: code})
	if err != nil {
		t.Fatal(err)
	}
	pair := func() int {
		r := httptest.NewRequest("POST", "/v1/pair", bytes.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		api.ServeHTTP(w, r)
		return w.Code
	}
	if pair() != http.StatusOK || pair() == http.StatusOK || len(app.reg.List()) != 1 {
		t.Fatal("generated invitation should pair exactly one employee")
	}
	legacy := runnerRequest(panel, "POST", "/invite", nil)
	if legacy.Code != http.StatusOK || !strings.Contains(legacy.Body.String(), "配对码 <code>") || strings.Contains(legacy.Body.String(), `id="pairing-invitation"`) {
		t.Fatal("without an address the panel must still provide a standalone pairing code")
	}
}

func testPairingCode(t *testing.T, r *deviceapi.Registry) string {
	t.Helper()
	_, codes, err := r.IssueInvitations([]string{""}, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	return codes[0].Code
}

func TestPanelAndCLIManageIndividualInvitations(t *testing.T) {
	app := adminTestPanel(t, t.TempDir())
	attachCheckFixture(app)
	app.settings.Repository, app.engine = "example/build", &coordinator.Coordinator{}
	panel := http.HandlerFunc(app.panel)
	issue := func(names string) string {
		res := runnerRequest(panel, "POST", "/invite", url.Values{"address": {"https://pool.example"}, "mode": {"team"}, "view": {"current"}, "recipients": {names}, "invite_arch": {"x64"}})
		if res.Code != 303 {
			t.Fatalf("batch form returned %d", res.Code)
		}
		return strings.Split(res.Header().Get("Location"), "#")[0]
	}
	a, b := issue("Amy\nBob"), issue("Claire")
	items := app.reg.PanelBatch(strings.TrimPrefix(a, "/invite/current?batch="))
	if len(items) != 2 || a == b {
		t.Fatal("two invite batches collapsed")
	}
	result := runnerRequest(panel, "GET", a, nil).Body.String()
	for _, item := range items {
		if strings.Count(result, item.Code) != 1 || !strings.Contains(result, "复制给 "+item.Recipient) || !strings.Contains(result, "当前队列需要 x64 设备") {
			t.Fatal("batch result incomplete")
		}
		if strings.Contains(runnerRequest(panel, "GET", "/", nil).Body.String(), item.Code) {
			t.Fatal("secret on dashboard")
		}
	}
	status := runnerRequest(panel, "GET", "/invite/status", nil)
	if status.Code != 200 || !strings.Contains(status.Body.String(), "Amy") || !strings.Contains(status.Body.String(), "待加入") || strings.Contains(status.Body.String(), items[0].Code) {
		t.Fatal("status refresh exposed a secret or omitted a recipient")
	}
	countForm := runnerRequest(panel, "POST", "/invite", url.Values{"mode": {"local"}, "count": {"5"}})
	if countForm.Code != 200 || strings.Count(countForm.Body.String(), "data-copy-invite=") != 5 {
		t.Fatal("creating a batch by count did not show five separate copy actions")
	}
	replacement := runnerRequest(panel, "POST", "/invite/reissue", url.Values{"id": {items[0].ID}})
	if replacement.Code != 303 {
		t.Fatal("failed to reissue")
	}
	refreshed := runnerRequest(panel, "GET", a, nil).Body.String()
	if strings.Contains(refreshed, items[0].Code) || !strings.Contains(refreshed, items[1].Code) {
		t.Fatal("reissue affected wrong invitation")
	}
	revoke := runnerRequest(panel, "POST", "/invite/revoke", url.Values{"id": {items[1].ID}})
	if revoke.Code != 303 || strings.Contains(runnerRequest(panel, "GET", a, nil).Body.String(), items[1].Code) {
		t.Fatal("revoke failed")
	}
	resp := adminRequest(t, app, "POST", "/cli/invite", `{"count":5}`, 200)
	invites := resp["invites"].([]any)
	if len(invites) != 5 || resp["code"] != nil {
		t.Fatal("unexpected CLI batch size or ambiguous top-level code")
	}
	raw, _ := json.Marshal(adminRequest(t, app, "GET", "/cli/invites", "", 200))
	for _, row := range invites {
		item := row.(map[string]any)
		if item["status"] != "pending" || bytes.Contains(raw, []byte(item["code"].(string))) {
			t.Fatal("invalid CLI invite listing")
		}
	}
	id := invites[0].(map[string]any)["id"].(string)
	adminRequest(t, app, "POST", "/cli/invite-revoke", `{"id":"`+id+`"}`, 200)
	reissue := adminRequest(t, app, "POST", "/cli/invite-reissue", `{"id":"`+id+`"}`, 200)
	if reissue["id"] == id || reissue["code"] == "" {
		t.Fatal("CLI reissue failed")
	}
	adminRequest(t, app, "POST", "/cli/invite", `{"count":0}`, 400)
	adminRequest(t, app, "POST", "/cli/invite", `{"count":51}`, 400)
}
