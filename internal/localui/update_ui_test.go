package localui

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestScheduledCheckLabelsInBothLanguages(t *testing.T) {
	for _, tc := range []struct{ lang, periodic, automatic, manual, notice string }{
		{"en", "Next check", "Automatic retry", "Check again after", "Update checks are temporarily rate limited."},
		{"zh-CN", "下次检查", "自动重试时间", "可再次检查时间", "更新检查暂时受限。"},
	} {
		t.Run(tc.lang, func(t *testing.T) {
			render := func(automatic, limited bool, label string) {
				t.Helper()
				u := &desktopUpdates{ctx: context.Background(), view: updateView{Available: true, Automatic: automatic}}
				if limited {
					u.backoff.RetryAt = time.Now().Add(time.Hour).Unix()
				}
				u.mu.Lock()
				u.scheduleLocked(time.Hour)
				u.mu.Unlock()
				defer func() { u.mu.Lock(); u.stopScheduleLocked(); u.mu.Unlock() }()
				rec := httptest.NewRecorder()
				u.serve(&languageWriter{ResponseWriter: rec, language: tc.lang}, httptest.NewRequest("GET", "/updates/status", nil))
				body := rec.Body.String()
				got := u.nativeView(tc.lang)
				if got["rate_limited"] != limited || got["next_check"] == "" || !strings.Contains(body, got["next_check"].(string)) || !strings.Contains(body, label) || strings.Contains(body, "disabled") != limited {
					t.Fatal(body, got)
				}
				if limited && (got["message"] != tc.notice || !strings.Contains(body, tc.notice)) {
					t.Fatal(body, got)
				}
			}
			render(true, false, tc.periodic)
			render(true, true, tc.automatic)
			render(false, true, tc.manual)
		})
	}
}
