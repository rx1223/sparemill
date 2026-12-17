package apps

import (
	"bytes"
	"encoding/csv"
	"strings"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/coordinator"
)

func TestDashboardRendersCostAndComparison(t *testing.T) {
	pct, usd, seconds := 0.0, .012, 73.0
	dist := coordinator.Distribution{Samples: 1, P50: &seconds, P95: &seconds}
	d := coordinator.Dashboard{LocalPercent: &pct, NetUSD: &usd, WeightedRunChange: &pct,
		Comparisons: []coordinator.JobComparison{{Workflow: "Unit", Name: "<sample>", Local: coordinator.PhaseTimings{Run: dist}}}}
	d.Routed = &coordinator.Dashboard{EstimatedUSD: &usd}
	var b bytes.Buffer
	if err := jobsPage.ExecuteTemplate(&b, "page", coordinator.JobReport{Dashboard: d}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"USD 0.0120", "0.0%", "73 / 73", "&lt;sample&gt;", "route"} {
		if !strings.Contains(b.String(), want) {
			t.Fatalf("missing comparison %q", want)
		}
	}
}

func TestJobCSVPreservesUnknownsZeroAndSafeText(t *testing.T) {
	zero := int64(0)
	deleted := time.Date(2026, 1, 4, 0, 5, 9, 0, time.UTC)
	report := coordinator.JobReport{Jobs: []coordinator.JobRecord{
		{JobID: 100, RunID: 10, Name: " \t=SUM(1,2)", Device: "工作站,\nMac", QueueSeconds: &zero, CPUs: 4, MemoryMiB: 8192,
			Workflow: "＠BAD", Status: "completed", Conclusion: "failure", DeletedAt: &deleted, RetryStatus: "submitted", RetryDetail: "已请求重试"},
		{JobID: 101, RunID: 10, Attempt: 2},
	}}
	data, err := jobCSV(report)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(bytes.NewReader(data)).ReadAll()
	if err != nil || len(rows) != 3 || len(rows[0]) != 22 {
		t.Fatalf("invalid CSV %q, %v", data, err)
	}
	index := make(map[string]int)
	for i, k := range rows[0] {
		index[k] = i
	}
	for field, want := range map[string]string{"job_id": "100", "run_attempt": "", "workflow": "'＠BAD", "device": "工作站,\nMac",
		"job": "' \t=SUM(1,2)", "created_to_start_seconds": "0", "vm_preparation_seconds": "", "job_run_seconds": "",
		"vm_deleted_at": "2026-01-04T00:05:09Z", "vm_cleanup": "confirmed", "retry_status": "submitted", "retry_detail": "已请求重试", "cpus": "4", "memory_mib": "8192"} {
		k, ok := index[field]
		if !ok || rows[1][k] != want {
			t.Fatalf("%s: got %q want %q", field, rows[1][k], want)
		}
	}
	if rows[2][index["run_attempt"]] != "2" || rows[2][index["vm_cleanup"]] != "unconfirmed" || rows[2][index["vm_deleted_at"]] != "" || rows[2][index["cpus"]] != "" || rows[2][index["memory_mib"]] != "" {
		t.Fatalf("invented cleanup or missing attempt %v", rows[2])
	}
	var rendered bytes.Buffer
	if err := jobsPage.ExecuteTemplate(&rendered, "page", report); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"0 秒", "工作站,", "导出 CSV", "已确认", "待回执", "失联重试 · 已请求重试", "4 vCPU · 8192 MiB"} {
		if !strings.Contains(rendered.String(), want) {
			t.Fatalf("missing HTML evidence %q", want)
		}
	}
}
