package apps

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rx1223/sparemill/internal/localui"
	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/worker"
)

func TestRunnerClassifiesPairFailuresAndOmitsPrivateData(t *testing.T) {
	const name, invite, deviceToken = "private-employee-host", "private-invitation-code", "private-device-bearer"
	a := &runnerApp{ctx: context.Background(), prefs: runnerPrefs{Name: name, Token: deviceToken}, multipassState: "ready",
		status: worker.Status{Message: "sensitive raw backend output"}}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/pair" {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		http.Error(w, "private proxy or coordinator output", http.StatusForbidden)
	}))
	defer api.Close()
	address := api.URL
	a.prefs.CoordinatorURL = address
	for _, tc := range []struct{ category, issue, want string }{
		{"invitation_rejected", "http_403", "重新生成"},
		{"unreachable", "connection_refused", "Tailscale"},
	} {
		if tc.category == "unreachable" {
			api.Close()
		}
		w := runnerRequest(a.action(a.pair), "POST", "/pair", url.Values{"code": {address + " " + invite}})
		if w.Code != 400 || !strings.Contains(w.Body.String(), tc.want) {
			t.Fatalf("%s did not show actionable recovery", tc.category)
		}
		report := runnerCommand(http.HandlerFunc(a.cli), "GET", "/cli/diagnostics", "").Body.String()
		var d runnerDiagnostics
		if err := json.Unmarshal([]byte(report), &d); err != nil || d.PairingResult != tc.category || d.PairingIssue != tc.issue || d.State != "paused" || !d.Paired {
			t.Fatalf("wrong diagnostic after %s: %s", tc.category, report)
		}
		for _, secret := range []string{name, invite, deviceToken, address, a.status.Message, "private proxy"} {
			if strings.Contains(report, secret) {
				t.Fatalf("private content appeared in the copyable diagnostic")
			}
		}
		if a.prefs.Token != deviceToken || a.phase != "" {
			t.Fatal("failed re-pair changed an existing pairing or enabled sharing")
		}
	}
}

func TestRunnerPairNetworkErrorsAcrossNativeAndCLI(t *testing.T) {
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = monitorTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() == "100.68.0.4" {
			return nil, context.DeadlineExceeded
		}
		return nil, &net.DNSError{Name: r.URL.Hostname(), Err: "private resolver information"}
	})
	a := &runnerApp{ctx: context.Background(), dir: t.TempDir(), prefs: runnerPrefs{Name: "private name"}}
	panel := &runnerPanel{app: a}
	if _, err := panel.DesktopAction(a.ctx, "pair", map[string]string{"code": "http://100.68.0.4:8787 private-invite"}, "en"); err == nil || !strings.Contains(localui.EnglishMessage(err.Error()), ".ts.net") {
		t.Fatalf("missing address correction for an insecure invitation: %v", err)
	}
	if d := a.snapshot().diagnostics(); d.PairingResult != "invalid_address" || d.PairingIssue != "tailnet_ip" || d.Paired {
		t.Fatalf("invalid address changed the pairing contract: %+v", d)
	}
	_, err := panel.DesktopAction(a.ctx, "pair", map[string]string{"code": "https://100.68.0.4 private-invite"}, "en")
	if err == nil {
		t.Fatal("accepted a failed request")
	}
	en := localui.EnglishMessage(err.Error())
	if !strings.Contains(en, "timed out") || !strings.Contains(en, ".ts.net") || strings.Contains(en, "100.68") || strings.Contains(en, "private") {
		t.Fatalf("unsafe or incomplete timeout hint: %q", en)
	}
	if d := a.snapshot().diagnostics(); d.PairingResult != "unreachable" || d.PairingIssue != "timeout" || d.Paired {
		t.Fatalf("invalid timeout diagnostics: %+v", d)
	}
	w := runnerCommand(http.HandlerFunc(a.cli), "POST", "/cli/pair", `{"url":"https://private.example","name":"private name","code":"private-invite"}`)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "MagicDNS") || strings.Contains(w.Body.String(), "private") {
		t.Fatalf("unexpected CLI failure: %d %q", w.Code, w.Body.String())
	}
	if d := a.snapshot().diagnostics(); d.PairingIssue != "dns" || strings.Contains(d.text(), "private") {
		t.Fatalf("unexpected DNS diagnostics: %+v", d)
	}
	a.prefs.setTeams([]runnerTeam{{ID: "one", Name: "private computer", Token: "private token", CoordinatorURL: "https://private.example"}})
	a.phase = "share"
	if _, err := (&runnerRouter{app: a}).Claim(a.ctx, 2, 4096, "arm64"); err == nil || !strings.Contains(err.Error(), "MagicDNS") || strings.Contains(err.Error(), "private") {
		t.Fatalf("unexpected claim error in device status: %v", err)
	}
}

func TestRunnerHeartbeatFailureIsScopedAndClearsOnRecovery(t *testing.T) {
	api := newTeamFixture(t, "private")
	defer api.Close()
	a := &runnerApp{ctx: context.Background(), dir: t.TempDir()}
	team := runnerTeam{ID: "one", Name: "private computer", Token: api.token, CoordinatorURL: api.URL}
	other := runnerTeam{ID: "two", Name: "other", Token: "other token", CoordinatorURL: "https://other.example"}
	a.prefs.setTeams([]runnerTeam{team, other})
	check := func(fail bool) runnerSnapshot {
		api.fail.Store(fail)
		a.teamHeartbeat(team, protocol.Heartbeat{State: "paused"}, worker.Resources{}, worker.Status{})
		return a.snapshot()
	}
	s := check(true)
	if s.CoordinatorState != "unexpected_response" || s.ConnectionIssue != "http_503" || !strings.Contains(s.nextAction(), "503") || len(s.Connections) != 2 || s.Connections[1].ConnectionHint != "" {
		t.Fatalf("missing or misattributed heartbeat failure: %+v", s)
	}
	if report := s.diagnostics().text(); !strings.Contains(report, "http_503") || strings.Contains(report, api.URL) || strings.Contains(report, "private") || strings.Contains(report, "8787") {
		t.Fatalf("copyable diagnostics should contain only a failure code: %q", report)
	}
	panel := &runnerPanel{app: a}
	status, _ := panel.DesktopSnapshot("en")
	b, err := json.Marshal(status)
	if err != nil || !strings.Contains(string(b), "HTTP 503") || !strings.Contains(string(b), "8787") || strings.Contains(string(b), "设备 API") {
		t.Fatalf("missing English desktop recovery hint: %s", b)
	}
	// Switching the primary must leave the recovery hint on the failing team.
	a.prefs.setTeams([]runnerTeam{other, team})
	a.connection = ""
	page := httptest.NewRecorder()
	a.render(page, http.StatusOK, "", "")
	if strings.Count(page.Body.String(), "HTTP 503") != 1 || strings.Contains(a.snapshot().nextAction(), "503") {
		t.Fatal("web panel did not isolate the secondary team's failure")
	}
	a.prefs.setTeams([]runnerTeam{team, other})
	s = check(false)
	if s.CoordinatorState != "connected" || s.ConnectionIssue != "" || s.Connections[0].ConnectionHint != "" || strings.Contains(s.nextAction(), "503") {
		t.Fatalf("successful heartbeat retained an old failure: %+v", s)
	}
}

func TestRunnerRuntimePermissionIssueIsActionable(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if err := os.WriteFile(filepath.Join(dir, "multipass"), []byte("#!/bin/sh\necho 'client is not authenticated: secret-output' >&2\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	h, stop, err := Runner(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if w := runnerRequest(h, "POST", "/check-runtime", nil); w.Code != http.StatusSeeOther {
		t.Fatalf("runtime check status = %d", w.Code)
	}
	page := runnerRequest(h, "GET", "/", nil).Body.String()
	if !strings.Contains(page, "当前账号无权使用 Multipass") || strings.Contains(page, "secret-output") || !strings.Contains(page, "复制诊断信息") {
		t.Fatal("panel did not present a sanitized, actionable permission result")
	}
	status := runnerResult(t, runnerCommand(h, "GET", "/cli/status", ""))
	if status.MultipassState != "access_denied" || status.State != "paused" || status.Paired {
		t.Fatal("check did not distinguish denied access, or mutated onboarding state")
	}
}

func TestRunnerPowerSettingSurvivesLegacyReservation(t *testing.T) {
	dir := t.TempDir()
	h, stop, err := Runner(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	cli := func(body string) runnerSnapshot {
		return runnerResult(t, runnerCommand(h, "POST", "/cli/reserve", body))
	}
	if !cli(`{"cpu":0,"memory_mib":512,"only_on_ac":true}`).OnlyOnAC || !cli(`{"cpu":1,"memory_mib":512}`).OnlyOnAC {
		t.Fatal("an existing caller reset the saved power policy")
	}
	if p := runnerRequest(h, "GET", "/", nil).Body.String(); !strings.Contains(p, `name="onlyOnAC" checked`) {
		t.Fatal("panel did not reflect the CLI setting")
	}
	if w := runnerRequest(h, "POST", "/settings", url.Values{"cpus": {"0"}, "memoryGiB": {"1"}, "onlyOnAC": {"off"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("settings failed: %d", w.Code)
	}
	if s := runnerResult(t, runnerCommand(h, "GET", "/cli/status", "")); s.OnlyOnAC || s.State != "paused" {
		t.Fatal("unchecked panel setting did not take effect")
	}
}

func TestRunnerReadinessExplainsCurrentBlock(t *testing.T) {
	for _, tc := range []struct {
		s    runnerSnapshot
		want string
	}{
		{runnerSnapshot{Paired: true, CoordinatorState: "unreachable"}, "Tailscale"},
		{runnerSnapshot{Paired: true, CoordinatorState: "access_denied"}, "设备授权"},
		{runnerSnapshot{Paired: true, State: "accepting", CapacityKnown: true}, "预留量"},
		{runnerSnapshot{Paired: true, State: "working", CapacityKnown: true}, ""},
	} {
		if got := tc.s.nextAction(); (tc.want == "" && got != "") || !strings.Contains(got, tc.want) {
			t.Fatalf("unexpected status hint %q", got)
		}
	}
	for _, activity := range []string{"waiting_for_disk", "waiting_for_power", "waiting_for_idle", "waiting_for_schedule"} {
		s := (&runnerApp{phase: "share", status: worker.Status{State: activity}}).snapshot()
		if s.State != "accepting" || s.Activity != activity {
			t.Fatalf("policy wait hid sharing intent: %+v", s)
		}
	}
}

func TestRunnerGuidesRevokedDeviceBackToPairing(t *testing.T) {
	a := &runnerApp{
		ctx: context.Background(), prefs: runnerPrefs{Token: "device-token"},
		connection: "access_denied", multipassState: "ready",
	}
	response := httptest.NewRecorder()
	a.render(response, http.StatusOK, "", "")
	page := response.Body.String()
	if !strings.Contains(page, `id="repair-device" open`) || strings.Contains(page, `action="/start"`) || !strings.Contains(page, "设备授权") {
		t.Fatal("an idle revoked device must show the new-invitation form")
	}
	a.phase = "share"
	response = httptest.NewRecorder()
	a.render(response, http.StatusOK, "", "")
	page = response.Body.String()
	if strings.Contains(page, `id="team-pair"`) || !strings.Contains(page, `action="/pause"`) || !strings.Contains(page, "请先暂停") {
		t.Fatal("a sharing device must drain before re-pairing")
	}
}
