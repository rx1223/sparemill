package localui

import (
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestSmartSharingInBothLanguages(t *testing.T) {
	body, err := os.ReadFile("../apps/runner.html")
	if err != nil {
		t.Fatal(err)
	}
	page := NewPage("Runner · 共享端", string(body))
	for _, tc := range []struct{ lang, title, selector, detail string }{
		{"en", "Smart Sharing", "Sharing mode", "CPU load is high"},
		{"zh-CN", "智能共享", "共享模式", "CPU 负载较高"},
	} {
		view := map[string]any{
			"Paired": true, "CapacityKnown": true, "SmartSupported": true,
			"SmartSharing": true, "SmartActive": true, "SharingReason": SharingReason("cpu"),
			"MaxCPUs": 6, "MaxGiB": 32.0, "OfferCPUs": 2, "OfferGiB": 7.5,
		}
		w := httptest.NewRecorder()
		if err := page.ExecuteTemplate(&languageWriter{w, tc.lang}, "page", view); err != nil {
			t.Fatal(err)
		}
		html := w.Body.String()
		for _, text := range []string{tc.title, tc.selector, tc.detail, `name="smart_sharing"`, `value="true" selected`, "6 vCPU · 32.0 GiB", "2 vCPU · 7.5 GiB"} {
			if !strings.Contains(html, text) {
				t.Errorf("%s missing %q", tc.lang, text)
			}
		}
	}
}
