package apps

import (
	"bytes"
	_ "embed"
	"encoding/csv"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/localui"
)

//go:embed jobs.html
var jobsBody string
var jobsPage = localui.NewPage("任务记录", jobsBody)

// Spreadsheet applications can evaluate formula-looking cells even when the
// CSV field is quoted. Only display text comes from users or workflows.
func csvText(s string) string {
	trimmed := strings.TrimLeftFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || r == '\ufeff' })
	first, _ := utf8.DecodeRuneInString(trimmed)
	if strings.HasPrefix(s, "\t") || strings.HasPrefix(s, "\r") || strings.HasPrefix(s, "\n") || strings.ContainsRune("=+-@＝＋－＠", first) {
		return "'" + s
	}
	return s
}

func jobCSV(report coordinator.JobReport) ([]byte, error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	w.UseCRLF = true
	if err := w.Write([]string{
		"run_id", "job_id", "run_attempt", "job_url", "workflow", "job", "device", "arch", "status", "conclusion",
		"created_at", "started_at", "completed_at", "created_to_start_seconds", "vm_preparation_seconds",
		"job_run_seconds", "vm_deleted_at", "vm_cleanup", "retry_status", "retry_detail", "cpus", "memory_mib",
	}); err != nil {
		return nil, err
	}
	formatTime := func(t *time.Time) string {
		if t == nil {
			return ""
		}
		return t.UTC().Format(time.RFC3339Nano)
	}
	formatDuration := func(v *int64) string {
		if v == nil {
			return ""
		}
		return strconv.FormatInt(*v, 10)
	}
	for _, j := range report.Jobs {
		attempt := ""
		if j.Attempt > 0 {
			attempt = strconv.FormatInt(j.Attempt, 10)
		}
		cleanup := "unconfirmed"
		if j.DeletedAt != nil {
			cleanup = "confirmed"
		}
		var cpus, memory string
		if j.CPUs > 0 && j.MemoryMiB > 0 {
			cpus, memory = strconv.Itoa(j.CPUs), strconv.Itoa(j.MemoryMiB)
		}
		if err := w.Write([]string{
			strconv.FormatInt(j.RunID, 10), strconv.FormatInt(j.JobID, 10), attempt, j.URL,
			csvText(j.Workflow), csvText(j.Name), csvText(j.Device), csvText(j.Arch), csvText(j.Status), csvText(j.Conclusion),
			formatTime(j.CreatedAt), formatTime(j.StartedAt), formatTime(j.CompletedAt),
			formatDuration(j.QueueSeconds), formatDuration(j.PrepSeconds), formatDuration(j.RunSeconds),
			formatTime(j.DeletedAt), cleanup, csvText(j.RetryStatus), csvText(j.RetryDetail), cpus, memory,
		}); err != nil {
			return nil, err
		}
	}
	w.Flush()
	return buf.Bytes(), w.Error()
}

// A pool can include devices shared across repositories. Count each Mac once
// and include all active allocations from this Coordinator on those Macs.
// Snapshot the hub only after releasing control.mu.
func (c *control) dashboardPool(report *coordinator.JobReport, engine *coordinator.Coordinator, hosts []deviceapi.DeviceSnapshot, receipts []deviceapi.LeaseEvidence) {
	allocated := map[string]coordinator.PoolUsage{}
	if c.hub == nil {
		engine.AddAllocations(allocated, receipts)
	} else {
		for _, repo := range c.hub.snapshot().Repositories {
			if e := repo.panel.routing.Load(); e != nil {
				e.AddAllocations(allocated, receipts)
			}
		}
	}
	report.Dashboard.SetPool(hosts, allocated, time.Now())
}

func (c *control) serveJobs(w http.ResponseWriter, r *http.Request) {
	cli := r.URL.Path == "/cli/jobs"
	c.mu.RLock()
	if c.engine == nil {
		c.mu.RUnlock()
		if cli {
			writeCLIError(w, http.StatusConflict, errors.New("请先配置 GitHub 仓库"))
		} else {
			http.Error(w, "请先配置 GitHub 仓库", http.StatusConflict)
		}
		return
	}
	engine := c.engine
	receipts := c.reg.LeaseHistory()
	report := engine.JobReport(receipts)
	c.mu.RUnlock()
	c.dashboardPool(&report, engine, c.eligibleDevices(time.Now()), receipts)
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Path == "/jobs.csv" || cli && r.URL.Query().Get("format") == "csv" {
		data, err := jobCSV(report)
		if err != nil {
			http.Error(w, "导出失败", http.StatusInternalServerError)
			return
		}
		if cli {
			writeCLIJSON(w, http.StatusOK, map[string]any{"content": string(data)})
			return
		}
		w.Header().Set("Content-Disposition", `attachment; filename="sparemill-jobs.csv"`)
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		_, _ = w.Write(data)
		return
	}
	if cli {
		writeCLIJSON(w, http.StatusOK, report)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = jobsPage.ExecuteTemplate(w, "page", report)
}
