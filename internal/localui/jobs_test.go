package localui

import (
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/rx1223/sparemill/internal/coordinator"
)

func TestJobHistoryEstimatesInBothLanguages(t *testing.T) {
	body, err := os.ReadFile("../apps/jobs.html")
	if err != nil {
		t.Fatal(err)
	}
	page := NewPage("任务记录", string(body))
	left, zero := int64(21), int64(0)
	report := coordinator.JobReport{
		Savings: coordinator.SavingsReport{
			WindowDays: 30, HistoryLimit: 1024, HistoryAtLimit: true, Excluded: 2,
			Jobs: 4, Minutes: 5, ARM64Minutes: 3, X64Minutes: 2, EstimatedUSD: 0.027,
			X64USDPerMinute: 0.006, ARM64USDPerMinute: 0.005,
		},
		Insights: coordinator.JobInsights{
			LongestRun: &coordinator.JobTiming{
				Workflow: "CI", Name: "<script>job</script>", Arch: "x64", Samples: 4, MedianSeconds: 81,
			},
			MinimumSamples: 3, PassedOnRetry: 1,
		},
		Jobs: []coordinator.JobRecord{
			{Status: "in_progress", EstimateSamples: 4, EstimatedRemainingSeconds: &left},
			{Status: "in_progress", EstimateSamples: 4, EstimatedRemainingSeconds: &zero},
			{Status: "in_progress", EstimateSamples: 2},
		},
	}
	for lang, words := range map[string][]string{
		"en":    {"About 21 s left", "Reached typical runtime", "No estimate yet", "81 s", "History has reached", "Excluded 2", "Passed immediately"},
		"zh-CN": {"预计还需 21 秒", "已达到历史耗时中位数", "暂无预估", "81 秒", "保留上限", "2 个已结束", "重跑通过"},
	} {
		w := httptest.NewRecorder()
		if err := page.ExecuteTemplate(&languageWriter{w, lang}, "page", report); err != nil {
			t.Fatal(err)
		}
		out := w.Body.String()
		for _, word := range append(words, "USD 0.027", "USD 0.006", "USD 0.005", "&lt;script&gt;job&lt;/script&gt;") {
			if !strings.Contains(out, word) {
				t.Errorf("%s missing %q", lang, word)
			}
		}
		if strings.Contains(out, "<script>job</script>") {
			t.Fatal("unsafe job name rendered in findings")
		}
	}
}
