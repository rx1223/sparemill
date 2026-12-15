package apps

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/rx1223/sparemill/internal/coordinator"
)

func attachCheckFixture(app *control) {
	app.inviteTransport = monitorTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		app.deviceHandler().ServeHTTP(w, r)
		return w.Result(), nil
	})
}

func TestCheckCompanyAddressWithoutTailscale(t *testing.T) {
	app := adminTestPanel(t, t.TempDir())
	app.settings.Repository, app.engine = "example/build", &coordinator.Coordinator{}
	attachCheckFixture(app)
	ctx := context.Background()
	const address = "https://ci.company.example:9443"
	v, err := app.DesktopAction(ctx, "check-address", map[string]string{"address": address}, "en")
	if err != nil || v.(map[string]string)["verified"] != "true" {
		t.Fatalf("desktop check %v %v", v, err)
	}
	panel := http.HandlerFunc(app.panel)
	w := runnerRequest(panel, "POST", "/invite/check", url.Values{"address": {address}})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"verified":"true"`) || len(app.reg.Invitations()) != 0 {
		t.Fatal("check must work without issuing codes", w.Code, w.Body.String())
	}
	if w := runnerRequest(panel, "POST", "/invite/setup", nil); w.Code != 400 {
		t.Fatal("setup requires confirmation")
	}
	if _, err := app.DesktopAction(ctx, "setup-serve", map[string]string{}, "en"); err != errServeConfirm {
		t.Fatal("desktop setup requires confirmation", err)
	}
	_, invites, err := app.makePanelInvites(ctx, "team", address, "", []string{"Alice"})
	if err != nil {
		t.Fatal(err)
	}
	other := adminTestPanel(t, t.TempDir())
	attachCheckFixture(other)
	app.inviteTransport = other.inviteTransport
	if _, _, err := app.makePanelInvites(ctx, "team", address, "", []string{"Bob"}); err == nil {
		t.Fatal("wrong Coordinator accepted")
	}
	if _, _, err := app.reissueChecked(ctx, invites[0].ID, true); err == nil {
		t.Fatal("wrong Coordinator on reissue")
	}
	if items := app.reg.Invitations(); len(items) != 1 || items[0].ID != invites[0].ID || items[0].Status != "pending" {
		t.Fatal("failed probe rotated or issued invitations")
	}
	if _, _, err := app.makePanelInvites(ctx, "code", "", "", []string{"Manual"}); err != nil {
		t.Fatal("manual pairing code needs no address", err)
	}
}

func TestInviteAddressCheckIsLocalizedAndDoesNotEchoInput(t *testing.T) {
	app := adminTestPanel(t, t.TempDir())
	app.settings.Repository, app.engine = "example/build", &coordinator.Coordinator{}
	other := adminTestPanel(t, t.TempDir())
	attachCheckFixture(other)
	app.inviteTransport = other.inviteTransport
	for _, tc := range []struct{ lang, address, want string }{
		{"en", "https://ci.company.example", "This address did not reach this Coordinator"},
		{"zh-CN", "https://ci.company.example", "身份检查"},
		{"en", "https://user:private@ci.company.example", "HTTPS"},
		{"en", "https://ci.company.example/?code=private", "device API address"},
	} {
		req := httptest.NewRequest("POST", "/invite/check", strings.NewReader(url.Values{"address": {tc.address}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		w.Header().Set("Content-Language", tc.lang)
		app.panel(w, req)
		body := w.Body.String()
		if w.Code != 400 || !strings.Contains(body, tc.want) || strings.Contains(body, "private") || strings.Contains(body, "ci.company.example") || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("unexpected address check %s: %d, %s", tc.lang, w.Code, body)
		}
	}
}
