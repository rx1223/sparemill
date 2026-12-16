package apps

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

func TestSmartSchedulingSettingsPerRepository(t *testing.T) {
	ctx := context.Background()
	dir, _ := multiFixture(t, false)
	h := openMulti(t, dir)
	const cfg = `{"repository":"org/first","cpus":2,"memory_mib":2048`
	check := func(repo string, enabled bool, minimum int) {
		t.Helper()
		status := adminRequest(t, h.current(), "GET", "/cli/status", "", http.StatusOK)
		page := runnerRequest(h, "GET", "/", nil).Body.String()
		if status["repository"] != repo || status["smart_scheduling"] != enabled ||
			status["scheduling_min_cpus"] != float64(minimum) ||
			strings.Contains(page, `name="smartScheduling" checked`) != enabled ||
			!strings.Contains(page, `type="hidden" name="smartScheduling" value="off"`) ||
			!strings.Contains(page, `name="schedulingMinCPUs" type="number" min="0" max="256" value="`+strconv.Itoa(minimum)+`"`) {
			t.Fatalf("expected scheduling=%t minimum=%d on %s", enabled, minimum, repo)
		}
	}
	check("org/first", false, 0)
	_, originalRevision := h.current().statusWithRevision()
	adminRequest(t, h.current(), "POST", "/cli/configure", cfg+`,"smart_scheduling":true}`, http.StatusOK)
	_, enabledRevision := h.current().statusWithRevision()
	adminRequest(t, h.current(), "POST", "/cli/configure", cfg+`,"scheduling_min_cpus":1}`, http.StatusOK)
	_, minimumRevision := h.current().statusWithRevision()
	if originalRevision == enabledRevision || enabledRevision == minimumRevision {
		t.Fatal("scheduling changes did not invalidate stale settings")
	}
	// A client from before v0.23 omits both fields.
	adminRequest(t, h.current(), "POST", "/cli/configure", cfg+"}", http.StatusOK)
	check("org/first", true, 1)
	requireOK(t, h.addWithPool(ctx, "org/first", "pat", "org/second", "", "fixture-second", allDevices))
	check("org/second", false, 0)
	requireOK(t, h.change("org/first", "switch"))
	h.close()
	h = openMulti(t, dir)
	check("org/first", true, 1)

	fields := map[string]string{"repository": "org/first", "connection_id": "org/first", "cpus": "2", "memory_mib": "2048", "smart_scheduling": "false"}
	for _, bad := range []string{"3", "-1", "1.5"} {
		fields["scheduling_min_cpus"] = bad
		if _, err := h.DesktopAction(ctx, "configure", fields, "en"); err == nil {
			t.Fatalf("accepted minimum %q", bad)
		}
	}
	check("org/first", true, 1)
	fields["scheduling_min_cpus"] = "0"
	_, err := h.DesktopAction(ctx, "configure", fields, "en")
	requireOK(t, err)
	check("org/first", false, 0)
	form := url.Values{"repository": {"org/first"}, "connection_id": {"org/first"}, "cpus": {"2"}, "memory": {"2048"}, "smartScheduling": {"on", "off"}, "schedulingMinCPUs": {"1"}}
	for _, enabled := range []bool{true, false} {
		if w := runnerRequest(h, "POST", "/settings", form); w.Code != http.StatusSeeOther {
			t.Fatalf("save smart scheduling = %v returned %d", enabled, w.Code)
		}
		check("org/first", enabled, 1)
		form.Set("smartScheduling", "off")
	}
	saved := h.snapshot().find("org/first").Settings
	if !saved.AutoRetryRunnerLoss || saved.SmartFallback || saved.GitHubToken != "fixture-first" || saved.MinimumCPUs() != 2 {
		t.Fatal("unrelated policy changed or disabled scheduling still lowers the minimum")
	}
}

func TestSmartSchedulingHTTPRespectsReportedCapacity(t *testing.T) {
	ctx := context.Background()
	dir, api := multiFixture(t, true)
	h := openMulti(t, dir)
	server := httptest.NewServer(h.current().deviceHandler())
	defer server.Close()
	client, _ := pairPoolDevice(t, h, server.URL)
	const cfg = `{"repository":"org/first","cpus":2,"memory_mib":2048,"smart_scheduling":true`
	adminRequest(t, h.current(), "POST", "/cli/configure", cfg+"}", http.StatusOK)
	if l, err := client.Claim(ctx, 1, 2048, "arm64"); err != nil || l != nil {
		t.Fatal("lowered CPU minimum without explicit consent", err)
	}
	adminRequest(t, h.current(), "POST", "/cli/configure", cfg+`,"scheduling_min_cpus":1}`, http.StatusOK)
	if l, err := client.Claim(ctx, 1, 2047, "arm64"); err != nil || l != nil {
		t.Fatal("lowered minimum memory", err)
	}
	// Smart Sharing reports a lower live offer than its configured ceiling.
	requireOK(t, client.Heartbeat(ctx, protocol.Heartbeat{
		Offer: protocol.Offer{CPUs: 1, MemoryMiB: 2048, Arch: "arm64"}, State: "available", CapacityKnown: true,
		Sharing: &protocol.Sharing{MaxCPUs: 6, MaxMemoryMiB: 32768, CPUs: 1, MemoryMiB: 2048},
	}))
	q := adminRequest(t, h.current(), "GET", "/cli/queue", "", http.StatusOK)
	if q["required_cpu"] != 1.0 || q["required_memory_mib"] != 2048.0 {
		t.Fatal("wrong effective CPU or memory requirement")
	}
	status, data := h.DesktopSnapshot("en")
	if data["readiness"].(map[string]any)["ready"] != 1 || status.(map[string]any)["cpus"] != 2 {
		t.Fatal("readiness and repository defaults disagree with the scheduling policy")
	}
	lease, err := client.Claim(ctx, 1, 2048, "arm64")
	requireOK(t, err)
	if lease == nil || lease.CPUs != 1 || lease.MemoryMiB != 2048 || api.registered.Load() != 1 {
		t.Fatal("expected one lease sized to the reported offer")
	}
	evidence, ok := h.reg.Evidence(lease.ID)
	if !ok || evidence.CPUs != 1 || evidence.MemoryMiB != 2048 {
		t.Fatal("lease history did not reflect actual VM size")
	}
	requireOK(t, client.ReportProgress(ctx, lease.ID, protocol.VMDeleted))
	requireOK(t, client.Finish(ctx, lease.ID))
}

func TestFirstSchedulingPreference(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{"app", "pat", "configure", "override"} {
		t.Run(mode, func(t *testing.T) {
			dir, _ := multiFixture(t, mode == "app")
			file := filepath.Join(dir, "settings.json")
			var old savedConfiguration
			requireOK(t, store.Load(file, &old))
			requireOK(t, store.Save(file, savedConfiguration{SchemaVersion: 1}))
			h := openMulti(t, dir)
			if mode == "app" {
				requireOK(t, h.installConnection(old.Settings.Repository, *old.Settings.GitHubApp))
			}
			if h.current().statusReport()["smart_scheduling"] != false {
				t.Fatal("enabled without opt-in")
			}
			_, err := h.DesktopAction(ctx, "first-scheduling", map[string]string{"enabled": "true"}, "en")
			requireOK(t, err)
			adminRequest(t, h.current(), "POST", "/cli/configure", `{"smart_scheduling":false}`, 200)
			if h.current().statusReport()["smart_scheduling"] != false {
				t.Fatal("could not disable")
			}
			adminRequest(t, h.current(), "POST", "/cli/configure", `{"smart_scheduling":true}`, 200)
			for _, bad := range []string{`{"smart_scheduling":false,"token":"unused"}`, `{"smart_scheduling":false,"trusted_branches":true}`, `{"smart_scheduling":false,"scheduling_min_cpus":1}`} {
				adminRequest(t, h.current(), "POST", "/cli/configure", bad, 400)
			}
			h.close()
			h = openMulti(t, dir)
			status := h.current().statusReport()
			if status["configured"] != false || status["smart_scheduling"] != true || h.snapshot().find("").Settings != (coordinator.Settings{SmartScheduling: true}) {
				t.Fatal("empty slot did not preserve just the preference")
			}
			switch mode {
			case "app":
				requireOK(t, h.addWithPool(ctx, appID(old.Settings.GitHubApp), "app", "", "org/first org/second", "", noDevices))
				if h.snapshot().find("org/second").Settings.SmartScheduling || len(h.snapshot().Accounts) != 1 {
					t.Fatal("batch inherited beyond first or lost App connection")
				}
			case "pat":
				requireOK(t, h.addWithPool(ctx, "", "pat", "org/first", "", "fixture-first", noDevices))
			default:
				options := ""
				if mode == "override" {
					options = `,"smart_scheduling":false`
				}
				adminRequest(t, h.current(), "POST", "/cli/configure", `{"repository":"org/first","token":"fixture-first","cpus":2,"memory_mib":3072`+options+`}`, 200)
			}
			enabled := mode != "override"
			before := h.snapshot().find("org/first").Settings
			if before.SmartScheduling != enabled || before.SchedulingMinCPUs != 0 || (before.GitHubApp != nil) != (mode == "app") || (before.GitHubToken == "fixture-first") != (mode != "app") {
				t.Fatal("incorrect first connection settings")
			}
			adminRequest(t, h.current(), "POST", "/cli/configure", `{"smart_scheduling":`+strconv.FormatBool(!enabled)+`}`, 400)
			if h.snapshot().find("org/first").Settings != before {
				t.Fatal("configured repository modified")
			}
			assignTestPool(t, h, "org/first", allDevices)
			server := httptest.NewServer(h.current().deviceHandler())
			client, _ := pairPoolDevice(t, h, server.URL)
			l, err := client.Claim(ctx, 6, 16384, "arm64")
			server.Close()
			requireOK(t, err)
			want := 6
			if !enabled {
				want = 2
			}
			if l == nil || l.CPUs != want {
				t.Fatalf("first connection did not apply %d vCPUs", want)
			}
			h.close()
			h = openMulti(t, dir)
			if h.current().statusReport()["smart_scheduling"] != enabled {
				t.Fatal("first repository lost setting on reopen")
			}
		})
	}
}
