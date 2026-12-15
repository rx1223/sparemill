package apps

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

func TestRecommendedArchUsesReportingDevicesAndVMSize(t *testing.T) {
	ready := deviceapi.DeviceSnapshot{State: "available", CapacityKnown: true, Arch: "arm64", CPUs: 2, MemoryMiB: 2048}
	small := ready
	small.Arch, small.CPUs = "x64", 1
	stale := ready
	stale.State = "unknown"
	for _, tc := range []struct {
		name    string
		devices []deviceapi.DeviceSnapshot
		cpus    int
		want    string
	}{
		{"no reports", []deviceapi.DeviceSnapshot{stale}, 1, ""},
		{"VM fits only on ARM", []deviceapi.DeviceSnapshot{small, small, ready}, 2, "arm64"},
		{"more ready x64 devices", []deviceapi.DeviceSnapshot{ready, small, small}, 1, "x64"},
		{"equal pools", []deviceapi.DeviceSnapshot{ready, small}, 1, "x64"},
		{"ready ARM, paused x64", []deviceapi.DeviceSnapshot{{State: "paused", Arch: "x64"}, ready}, 2, "arm64"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := recommendedArch(tc.devices, tc.cpus, 2048); got != tc.want {
				t.Errorf("recommended architecture = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLegacySettingsLearnFromHeartbeatAndKeepArchitectureAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	if err := store.Save(path, map[string]any{"Repository": "Example/CI", "GitHubToken": "fixture", "CPUs": 2, "MemoryMiB": 2048, "schema_version": 1}); err != nil {
		t.Fatal(err)
	}
	var api http.Handler
	original := http.DefaultTransport
	http.DefaultTransport = monitorTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "paired.example" {
			w := httptest.NewRecorder()
			api.ServeHTTP(w, r)
			return w.Result(), nil
		}
		body := "{}"
		if r.URL.Path == "/repos/Example/CI" {
			body = `{"private":true,"visibility":"private","full_name":"Example/CI","default_branch":"main"}`
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	open := func() *control {
		t.Helper()
		app := adminTestPanel(t, dir)
		var saved savedConfiguration
		if err := store.Load(path, &saved); err != nil {
			t.Fatal(err)
		}
		if err := app.apply(saved.Settings, false, nil); err != nil {
			t.Fatal(err)
		}
		return app
	}
	app := open()
	defer func() { app.stopMaintain(); http.DefaultTransport = original }()
	check := func(want string) {
		t.Helper()
		if status := adminRequest(t, app, "GET", "/cli/status", "", 200); status["default_arch"] != want {
			t.Fatalf("CLI reports architecture %q, want %q", status["default_arch"], want)
		}
		var saved savedConfiguration
		if err := store.Load(path, &saved); err != nil || saved.DefaultArch != want {
			t.Fatalf("persisted architecture %q, want %q (%v)", saved.DefaultArch, want, err)
		}
	}
	check("")
	api = deviceapi.Handler(app.reg, app, coordinator.ErrLeaseInvalid)
	const deviceURL = "https://paired.example"
	client, err := deviceapi.NewClient(deviceURL, "")
	if err != nil {
		t.Fatal(err)
	}
	report := func(arch string) {
		t.Helper()
		token, err := client.Pair(context.Background(), arch, testPairingCode(t, app.reg))
		if err != nil {
			t.Fatal(err)
		}
		device, err := deviceapi.NewClient(deviceURL, token)
		if err != nil {
			t.Fatal(err)
		}
		err = device.Heartbeat(context.Background(), protocol.Heartbeat{Offer: protocol.Offer{Arch: arch}, State: "paused"})
		if err != nil {
			t.Fatal(err)
		}
	}
	report("arm64")
	check("arm64")
	report("x64")
	check("arm64")
	app.stopMaintain()
	app = open()
	check("arm64")
	cfg := `{"repository":"Example/CI","cpus":2,"memory_mib":2048}`
	adminRequest(t, app, "POST", "/cli/configure", cfg, 200)
	check("arm64")
	adminRequest(t, app, "POST", "/cli/configure", strings.TrimSuffix(cfg, "}")+`,"default_arch":"invalid"}`, 400)
	check("arm64")
	form := url.Values{"repository": {"Example/CI"}, "cpus": {"2"}, "memory": {"2048"}, "defaultArch": {"x64"}}
	if w := runnerRequest(http.HandlerFunc(app.panel), "POST", "/settings", form); w.Code != http.StatusSeeOther {
		t.Fatalf("change default architecture: HTTP %d", w.Code)
	}
	check("x64")
}

func TestAutoArchitecturePersistsPerRepository(t *testing.T) {
	ctx := context.Background()
	dir, _ := multiFixture(t, true)
	h := openMulti(t, dir)
	check := func(want string) {
		t.Helper()
		got := adminRequest(t, h.current(), "GET", "/cli/status", "", http.StatusOK)
		if got["default_arch"] != want {
			t.Fatalf("repository %s: got default_arch %q, want %q", got["repository"], got["default_arch"], want)
		}
	}
	check("arm64")
	fields := map[string]string{"repository": "org/first", "connection_id": "org/first", "cpus": "2", "memory_mib": "2048", "default_arch": "auto"}
	_, err := h.DesktopAction(ctx, "configure", fields, "en")
	requireOK(t, err)
	check("auto")
	// Saving unrelated fields from an older client must not re-pin the repo.
	adminRequest(t, h.current(), "POST", "/cli/configure", `{"repository":"org/first","cpus":2,"memory_mib":2048}`, http.StatusOK)
	requireOK(t, h.addWithPool(ctx, "org/first", "app", "", "org/second", "", allDevices))
	check("")
	requireOK(t, h.change("org/first", "switch"))
	h.close()
	h = openMulti(t, dir)
	check("auto")
	if got := h.current().MenuState().Label; !strings.Contains(got, "自动选择架构") {
		t.Fatalf("unexpected menu label %q", got)
	}
	s := h.snapshot().find("org/first").Settings
	if !s.AutoRetryRunnerLoss || s.HostedFallback || s.AuthMode != "app" || s.GitHubApp == nil {
		t.Fatal("architecture change modified unrelated settings")
	}
	form := url.Values{"repository": {"org/first"}, "connection_id": {"org/first"}, "cpus": {"2"}, "memory": {"2048"}, "defaultArch": {"x64"}}
	if w := runnerRequest(h, "POST", "/settings", form); w.Code != http.StatusSeeOther {
		t.Fatalf("switch to x64: HTTP %d", w.Code)
	}
	check("x64")
	adminRequest(t, h.current(), "POST", "/cli/configure", `{"repository":"org/first","cpus":2,"memory_mib":2048,"default_arch":"auto"}`, http.StatusOK)
	check("auto")
}
