package apps

import (
	"context"
	_ "embed"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/localui"
)

//go:embed workflow_connect.html
var workflowConnectHTML string

//go:embed workflow-connect.js
var workflowConnectJS string
var workflowConnectPage = localui.NewPage("接入自己的 CI", workflowConnectHTML)

type poolOption struct {
	Arch, Label string
	Ready       bool
}

func readyPools(hosts []deviceapi.DeviceSnapshot, s coordinator.Settings) map[string]bool {
	available := map[string]bool{}
	for _, h := range hosts {
		if canAcceptVM(h, coordinator.AutoArch, s.MinimumCPUs(), s.MemoryMiB, s.Docker) {
			available[h.Arch] = true
		}
	}
	return available
}

type previewRow struct {
	coordinator.WorkflowJobPreview
	Suggested poolOption
	Options   []poolOption
}

func workflowRow(job coordinator.WorkflowJobPreview, defaultArch string, ready map[string]bool) previewRow {
	row := previewRow{WorkflowJobPreview: job}
	if job.PinnedArch != "" {
		row.Suggested = poolOption{job.PinnedArch, "sparemill-" + job.PinnedArch, ready[job.PinnedArch]}
		return row
	}
	row.Suggested = poolOption{defaultArch, "sparemill", ready[defaultArch]}
	if defaultArch == coordinator.AutoArch {
		row.Suggested.Ready = ready["arm64"] || ready["x64"]
	}
	for _, arch := range []string{"arm64", "x64"} {
		row.Options = append(row.Options, poolOption{arch, "sparemill-" + arch, ready[arch]})
	}
	return row
}

func (c *control) serveWorkflowConnect(w http.ResponseWriter, r *http.Request) {
	c.mu.RLock()
	engine := c.engine
	s := c.settings
	c.mu.RUnlock()
	if engine == nil {
		http.Redirect(w, r, "/#repo-setup", http.StatusSeeOther)
		return
	}
	v := struct {
		Catalog                   coordinator.WorkflowCatalog
		Review                    coordinator.WorkflowReview
		Rows                      []previewRow
		Page, Prev, Next          int
		Selected, Pasted          bool
		SmartExample, SmartMatrix string
		Err                       string
	}{}
	if s.SmartFallback {
		v.SmartExample, v.SmartMatrix = smartWorkflow(s.TrustedBranches, false), smartWorkflow(s.TrustedBranches, true)
	}
	q := r.URL.Query()
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	if q.Has("id") {
		v.Selected = true
		id, err := strconv.ParseInt(q.Get("id"), 10, 64)
		if err != nil || id <= 0 {
			http.Error(w, "工作流编号无效", 400)
			return
		}
		var source string
		if r.Method == http.MethodPost {
			if err := r.ParseForm(); err != nil {
				http.Error(w, "工作流内容过大或格式不正确", 400)
				return
			}
			source = r.PostForm.Get("source")
			if strings.TrimSpace(source) == "" {
				http.Error(w, "请先粘贴工作流 YAML", 400)
				return
			}
			v.Pasted = true
		}
		v.Review, err = engine.WorkflowReview(ctx, id, source)
		if err != nil {
			v.Err = err.Error()
		}
		ready := readyPools(c.eligibleDevices(time.Now()), s)
		for _, j := range v.Review.Jobs {
			v.Rows = append(v.Rows, workflowRow(j, s.DefaultArch, ready))
		}
	} else {
		if r.Method != http.MethodGet {
			http.Error(w, "请先选择工作流", 400)
			return
		}
		page := 1
		if q.Has("page") {
			var err error
			page, err = strconv.Atoi(q.Get("page"))
			if err != nil || page < 1 || page > 10000 {
				http.Error(w, "页码无效", 400)
				return
			}
		}
		v.Page, v.Prev, v.Next = page, page-1, page+1
		var err error
		v.Catalog, err = engine.WorkflowCatalog(ctx, page)
		if err != nil {
			v.Err = err.Error()
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = workflowConnectPage.ExecuteTemplate(w, "page", v)
}
