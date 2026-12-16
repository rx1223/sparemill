package localui

import (
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestWarmPoolInBothLanguages(t *testing.T) {
	body, err := os.ReadFile("../apps/runner.html")
	if err != nil {
		t.Fatal(err)
	}
	page := NewPage("Runner · 共享端", string(body))
	for _, tc := range []struct{ lang, title, ready, preparing, capacity, image string }{
		{"en", "Warm Pool size", "1</strong> ready", "1</strong> preparing", "waiting for shared resources", "image could not be prepared"},
		{"zh-CN", "预热池大小", "1</strong> 台就绪", "1</strong> 台准备中", "等待可用共享资源", "预热镜像准备失败"},
	} {
		for _, code := range []string{"", "capacity", "image"} {
			activity := RunnerActivity{Stage: "idle", MaxRunners: 3, WarmVMs: 2, WarmReady: 1, WarmError: code}
			view := map[string]any{"LocalActivity": activity, "MaxRunners": 3, "WarmPool": 2, "Phase": "share", "Paired": true, "CapacityKnown": true, "ReserveRevision": "v1"}
			w := httptest.NewRecorder()
			if err := page.ExecuteTemplate(&languageWriter{w, tc.lang}, "page", view); err != nil {
				t.Fatal(err)
			}
			html := w.Body.String()
			for _, text := range []string{tc.title, tc.ready, tc.preparing, "0 / 3", "3 GiB", "512 MiB", `name="warm_pool" min="0" max="3" value="2"`, `name="revision" value="v1"`} {
				if !strings.Contains(html, text) {
					t.Errorf("%s missing %q", tc.lang, text)
				}
			}
			if strings.Contains(html, tc.capacity) != (code == "capacity") || strings.Contains(html, tc.image) != (code == "image") || strings.Contains(html, `role="timer"`) {
				t.Fatalf("wrong idle pool status for %s: %q", tc.lang, code)
			}
		}
	}
}
