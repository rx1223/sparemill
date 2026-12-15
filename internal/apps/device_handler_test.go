package apps

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/protocol"
)

func TestCoordinatorIgnoresLegacyUpdateSource(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "release-source.json")
	const legacy = `{"Token":"retired-fixture"}`
	if err := os.WriteFile(file, []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	hub, err := loadRepositories(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.close()

	for _, method := range []string{"GET", "POST"} {
		w := runnerRequest(hub, method, "/update-source", url.Values{"action": {"disable"}})
		if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "retired-fixture") {
			t.Errorf("%s /update-source returned %d", method, w.Code)
		}
	}
	if _, err := hub.DesktopAction(ctx, "update-source", map[string]string{"action": "disable"}, "en"); err == nil {
		t.Error("legacy update source action was accepted")
	}
	status, _ := hub.DesktopSnapshot("en")
	for key := range status.(map[string]any) {
		if strings.HasPrefix(key, "update_source") {
			t.Errorf("legacy update field still present: %s", key)
		}
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != legacy {
		t.Fatal("legacy release credential was modified")
	}
}

func TestPairedRunnerUsesDeviceAPIWithoutUpdateRelay(t *testing.T) {
	ctx := context.Background()
	hub, err := loadRepositories(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer hub.close()
	api := hub.current().deviceHandler()
	server := httptest.NewServer(api)
	defer server.Close()

	client, err := deviceapi.NewClient(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	token, err := client.Pair(ctx, "Test Mac", testPairingCode(t, hub.reg))
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/v1/updates/access", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	api.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Errorf("paired device could still request update tickets: %d", w.Code)
	}
	w = httptest.NewRecorder()
	api.ServeHTTP(w, httptest.NewRequest("GET", "/v1/updates/"+strings.Repeat("a", 32)+"/runner.xml", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("unexpected device download route: %d", w.Code)
	}
	paired, err := deviceapi.NewClient(server.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	if err := paired.Heartbeat(ctx, protocol.Heartbeat{Offer: protocol.Offer{Arch: "arm64"}, State: "paused"}); err != nil {
		t.Fatal(err)
	}
}
