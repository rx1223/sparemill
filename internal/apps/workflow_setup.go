package apps

import (
	"context"
	_ "embed"
	"net/http"
	"net/url"
	"time"

	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/localui"
)

//go:embed workflow_setup.html
var workflowSetupHTML string

var workflowSetupPage = localui.NewPage("验收工作流", workflowSetupHTML)

type workflowSetupView struct {
	coordinator.WorkflowSetup
	FileURL, NewFileURL, ActionsURL, Template string
	Err                                       error
}

func workflowSetupLinks(info coordinator.WorkflowSetup, err error) workflowSetupView {
	v := workflowSetupView{WorkflowSetup: info, Err: err, Template: string(coordinator.SmokeWorkflowYAML())}
	if info.Branch == "" || info.Repository == "" {
		return v
	}
	repo := "https://github.com/" + info.Repository
	branch := url.PathEscape(info.Branch)
	const path = ".github/workflows/smoke.yml"
	v.FileURL = repo + "/blob/" + branch + "/" + path
	v.ActionsURL = repo + "/actions/workflows/smoke.yml"
	if info.Status == "missing" {
		q := url.Values{"filename": {path}, "value": {v.Template}}
		v.NewFileURL = repo + "/new/" + branch + "?" + q.Encode()
	}
	return v
}

func (c *control) serveWorkflowSetup(w http.ResponseWriter, r *http.Request) {
	c.mu.RLock()
	engine := c.engine
	c.mu.RUnlock()
	if engine == nil {
		http.Redirect(w, r, "/#repo-setup", http.StatusSeeOther)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	info, err := engine.SmokeWorkflow(ctx)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = workflowSetupPage.ExecuteTemplate(w, "page", workflowSetupLinks(info, err))
}
