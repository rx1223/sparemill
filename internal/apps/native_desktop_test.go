package apps

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rx1223/sparemill/internal/protocol"
)

func TestNativeRunnerPairsAndReservesWithoutDisclosingCredentials(t *testing.T) {
	const code, token = "native-test-invite", "private-runner-token"
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/pair":
			var in protocol.PairRequest
			if json.NewDecoder(r.Body).Decode(&in) != nil || in.Name != "Design Mac" || in.Code != code {
				http.Error(w, "unexpected pairing", 400)
				return
			}
			_ = json.NewEncoder(w).Encode(protocol.Credential{Token: token})
		case "/v1/heartbeat":
			w.WriteHeader(204)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	raw, stop, err := Runner(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	panel := raw.(*runnerPanel)
	_, err = panel.DesktopAction(context.Background(), "pair", map[string]string{"code": api.URL + " " + code, "name": "Design Mac"}, "en")
	if err != nil {
		t.Fatal(err)
	}
	opts := map[string]string{"cpu": "0", "memory_mib": "256", "only_on_ac": "true", "idle_only": "true", "schedule": "weekdays@18:00-08:00"}
	if _, err = panel.DesktopAction(context.Background(), "reserve", opts, "en"); err != nil {
		t.Fatal(err)
	}
	status, data := panel.DesktopSnapshot("en")
	b, _ := json.Marshal(status)
	var s runnerSnapshot
	if json.Unmarshal(b, &s) != nil || !s.Paired || s.Name != "Design Mac" || !s.OnlyOnAC || !s.IdleOnly || s.ReserveMemoryMiB != 256 || s.Schedule != opts["schedule"] {
		t.Fatal("settings and snapshot disagree")
	}
	if strings.Contains(string(b), code) || strings.Contains(string(b), token) {
		t.Fatal("native status leaked credentials")
	}
	b, _ = json.Marshal(data)
	if strings.Contains(string(b), code) || strings.Contains(string(b), token) || strings.Contains(string(b), api.URL) {
		t.Fatal("native diagnostic dataset leaked private information")
	}
}

func TestNativeInviteCopyIsScopedToOneLiveInvitation(t *testing.T) {
	c := adminTestPanel(t, t.TempDir())
	batch, codes, err := c.reg.IssueInvitations([]string{"Test"}, "https://example.test", "", true)
	requireOK(t, err)
	i := codes[0]
	_, data := c.DesktopSnapshot("en")
	b, err := json.Marshal(data["invites"])
	requireOK(t, err)
	if !strings.Contains(string(b), `"can_copy":true`) || strings.Contains(string(b), i.Code) || strings.Contains(string(b), i.Address) {
		t.Fatal("invite availability must not include the credential")
	}
	call := func(op, id string) (any, error) {
		return c.DesktopAction(context.Background(), op, map[string]string{"id": id}, "en")
	}
	for _, id := range []string{"", batch, "missing"} {
		if _, err := call("invite-copy", id); err == nil {
			t.Fatal("accepted a non-invitation id")
		}
	}
	result, err := call("invite-copy", i.ID)
	requireOK(t, err)
	if result.(map[string]string)["text"] != i.Text() {
		t.Fatal("wrong invitation")
	}
	_, err = call("invite-revoke", i.ID)
	requireOK(t, err)
	if _, err := call("invite-copy", i.ID); err == nil {
		t.Fatal("copied revoked invitation")
	}
}

func TestNativeCoordinatorCredentialRemainsWriteOnly(t *testing.T) {
	c := adminTestPanel(t, t.TempDir())
	c.settings.GitHubToken = "credential-must-remain-private"
	status, data := c.DesktopSnapshot("en")
	view, _ := json.Marshal([]any{status, data})
	if strings.Contains(string(view), c.settings.GitHubToken) {
		t.Fatal("native Coordinator leaked token")
	}
	if _, err := c.DesktopAction(context.Background(), "configure", map[string]string{"repository": "not a repository", "cpus": "4", "memory_mib": "8192", "token": ""}, "en"); err == nil {
		t.Fatal("invalid repository should be rejected")
	}
	if c.settings.GitHubToken != "credential-must-remain-private" {
		t.Fatal("empty field discarded the existing token")
	}
	if _, err := c.DesktopAction(context.Background(), "smoke-run", nil, "en"); err == nil {
		t.Fatal("unconfigured Coordinator must not start a smoke test")
	}
}
