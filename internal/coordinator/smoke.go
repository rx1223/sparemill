package coordinator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rx1223/sparemill/.github/workflows"
	"github.com/rx1223/sparemill/internal/store"
)

// SmokeWorkflowYAML is the read-only download offered to repository owners.
// SpareMill never edits the customer's repository to install a workflow.
func SmokeWorkflowYAML() []byte { return []byte(workflows.Smoke) }

const smokeWorkflowPath = ".github/workflows/smoke.yml"
const smokeWorkflowName = "SpareMill smoke test"

// WorkflowSetup reports the registered workflow metadata on the repository's
// current default branch. Dispatch separately checks the expected inputs.
type WorkflowSetup struct {
	Repository, Branch, Status string
	ID                         int64
}

func (c *Coordinator) SmokeWorkflow(ctx context.Context) (WorkflowSetup, error) {
	info := WorkflowSetup{Repository: c.settings.Repository}
	branch, err := c.privateBranch(ctx, true)
	if err != nil {
		return info, err
	}
	info.Branch = branch
	var workflow struct {
		ID                int64
		Name, Path, State string
	}
	err = c.api.request(ctx, "GET", "/actions/workflows/smoke.yml", nil, &workflow)
	switch {
	case errors.Is(err, apiStatus(404)):
		// GitHub may also return 404 for a file Actions cannot see or parse.
		info.Status = "missing"
	case err != nil:
		return info, err
	case workflow.ID <= 0 || (workflow.Name != smokeWorkflowName && workflow.Name != "Local CI smoke test") || workflow.Path != smokeWorkflowPath:
		info.Status = "different"
	case workflow.State != "active":
		info.Status = "disabled"
	default:
		info.Status, info.ID = "ready", workflow.ID
	}
	return info, nil
}

type SmokeStep struct {
	Name, Status, Conclusion string
}

// Completed describes GitHub's result. VM deletion has a separate, device-sourced receipt.
type SmokeRun struct {
	ID, Repository, Pool, Branch                        string
	WorkflowID, RunID, JobID, RunnerID                  int64
	RunURL, JobURL, LeaseID                             string
	Status, Conclusion, JobStatus, JobConclusion, Error string
	StartedAt, JobStartedAt, JobCompletedAt             time.Time
	Steps                                               []SmokeStep
}

func (r SmokeRun) Done() bool { return r.Status == "completed" || r.Status == "failed" }

type SmokeTracker struct {
	file        string
	op          sync.Mutex // serialize upstream requests, including duplicate button submissions
	mu          sync.RWMutex
	current     SmokeRun
	nextRefresh time.Time // protected by op
}

func NewSmokeTracker(dir string) (*SmokeTracker, error) {
	s := &SmokeTracker{file: filepath.Join(dir, "smoke-test.json")}
	if err := store.Load(s.file, &s.current); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *SmokeTracker) Current() SmokeRun {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r := s.current
	r.Steps = slices.Clone(r.Steps)
	return r
}

func (s *SmokeTracker) save(r SmokeRun) (SmokeRun, error) {
	if err := store.Save(s.file, r); err != nil {
		return s.Current(), err
	}
	s.mu.Lock()
	s.current = r
	s.current.Steps = slices.Clone(r.Steps)
	s.mu.Unlock()
	return r, nil
}

func (s *SmokeTracker) Start(ctx context.Context, c *Coordinator, pool string) (SmokeRun, error) {
	s.op.Lock()
	defer s.op.Unlock()
	switch pool {
	case "sparemill", "local-ci-x64", "local-ci-arm64", "sparemill-x64", "sparemill-arm64":
	default:
		return s.Current(), errors.New("请选择支持的测试架构")
	}
	r := s.Current()
	if r.ID != "" && !r.Done() {
		if !strings.EqualFold(r.Repository, c.settings.Repository) {
			return r, errors.New("另一仓库的验收仍在跟踪中")
		}
		return r, nil
	}
	workflow, err := c.SmokeWorkflow(ctx)
	if err != nil {
		return r, err
	}
	switch workflow.Status {
	case "ready":
	case "missing":
		return r, errors.New("请打开「检查验收工作流」，将模板提交至默认分支的 " + smokeWorkflowPath + "，并确认 Actions 已启用")
	default:
		return r, errors.New("默认分支的 " + smokeWorkflowPath + " 不是已启用的余力验收工作流，请打开「检查验收工作流」核对")
	}
	r = SmokeRun{ID: store.Secret(16), Repository: c.settings.Repository, Pool: pool, Branch: workflow.Branch, WorkflowID: workflow.ID, StartedAt: c.clock(), Status: "dispatching"}
	// Journal intent before POST. A lost response or crash is reconciled by its
	// cryptographically random run-name; polling never repeats the POST.
	if _, err = s.save(r); err != nil {
		return s.Current(), err
	}
	input := map[string]any{"ref": r.Branch, "return_run_details": true, "inputs": map[string]string{"pool": r.Pool, "check_id": r.ID}}
	var result struct {
		ID int64 `json:"workflow_run_id"`
	}
	err = c.api.request(ctx, "POST", fmt.Sprintf("/actions/workflows/%d/dispatches", r.WorkflowID), input, &result)
	s.nextRefresh = time.Time{}
	if err == nil && result.ID > 0 {
		r.setRunID(result.ID)
		return s.save(r)
	}
	var status apiStatus
	if errors.As(err, &status) && status >= 400 && status < 500 && status != 408 {
		r.Status = "failed"
		switch status {
		case 403, 401:
			r.Error = "GitHub 拒绝触发测试，请检查该仓库的 Actions 读写权限和组织策略"
		case 422:
			r.Error = "GitHub 未接受测试参数，请更新默认分支的工作流为本面板提供的模板"
		default:
			r.Error = fmt.Sprintf("GitHub 未接受测试请求（HTTP %d）", status)
		}
		if _, saveErr := s.save(r); saveErr != nil {
			return r, saveErr
		}
		return r, errors.New(r.Error)
	}
	r.Status = "unknown"
	r.Error = "派发结果尚未确认，正在按本次测试编号核对 GitHub"
	return s.save(r)
}

func (r *SmokeRun) setRunID(id int64) {
	r.RunID = id
	r.RunURL = fmt.Sprintf("https://github.com/%s/actions/runs/%d", r.Repository, id)
	r.Status = "queued"
	r.Error = ""
}

type smokeGitHubRun struct {
	ID                        int64
	WorkflowID                int64  `json:"workflow_id"`
	DisplayTitle              string `json:"display_title"`
	HeadBranch                string `json:"head_branch"`
	Event, Status, Conclusion string
}

func (r SmokeRun) matches(g smokeGitHubRun) bool {
	// Installed workflows and in-flight checks can still have the original run name.
	validTitle := g.DisplayTitle == "SpareMill smoke "+r.ID || g.DisplayTitle == "Local CI smoke "+r.ID
	return g.ID > 0 && g.WorkflowID == r.WorkflowID && g.HeadBranch == r.Branch && g.Event == "workflow_dispatch" && validTitle
}

func (r SmokeRun) findRun(ctx context.Context, c *Coordinator) (int64, error) {
	// GitHub caps a filtered search at 1,000 runs. Scope to the dispatch
	// window as well as the branch to avoid scanning old workflow history.
	params := url.Values{
		"event": {"workflow_dispatch"}, "branch": {r.Branch}, "per_page": {"100"},
		"created": {">=" + r.StartedAt.Add(-24*time.Hour).UTC().Format(time.RFC3339)},
	}
	for page := 1; page <= 10; page++ {
		params.Set("page", strconv.Itoa(page))
		var list struct {
			Runs []smokeGitHubRun `json:"workflow_runs"`
		}
		path := fmt.Sprintf("/actions/workflows/%d/runs?%s", r.WorkflowID, params.Encode())
		if err := c.api.request(ctx, "GET", path, nil, &list); err != nil {
			return 0, err
		}
		for _, g := range list.Runs {
			if r.matches(g) {
				return g.ID, nil
			}
		}
		if len(list.Runs) < 100 {
			break
		}
	}
	return 0, nil
}

var runnerLeaseName = regexp.MustCompile(`^local-ci-([0-9a-f]{32})$`)

type smokeJob struct {
	ID                       int64
	Name, Status, Conclusion string
	Labels                   []string
	RunnerID                 int64     `json:"runner_id"`
	RunnerName               string    `json:"runner_name"`
	StartedAt                time.Time `json:"started_at"`
	CompletedAt              time.Time `json:"completed_at"`
	Steps                    []SmokeStep
}

func (r *SmokeRun) inspect(ctx context.Context, c *Coordinator) error {
	if r.RunID == 0 {
		id, err := r.findRun(ctx, c)
		if err != nil {
			return err
		}
		if id == 0 {
			return nil
		}
		r.setRunID(id)
	}
	// Track the original attempt. A later "Re-run jobs" uses other devices/VMs.
	path := fmt.Sprintf("/actions/runs/%d/attempts/1", r.RunID)
	var g smokeGitHubRun
	if err := c.api.request(ctx, "GET", path, nil, &g); err != nil {
		// GitHub may return no attempt yet for a new dispatch.
		if r.JobID != 0 || !(errors.Is(err, apiStatus(404)) || errors.Is(err, io.EOF)) {
			return err
		}
	}
	if g.ID != r.RunID || !r.matches(g) {
		// The attempt endpoint may expose incomplete metadata while GitHub
		// resolves the dispatch inputs. Withhold all job reads until the full
		// identity matches. A different run ID is a definitive conflict.
		if r.JobID == 0 && (g.ID == 0 || g.ID == r.RunID) && c.clock().Before(r.StartedAt.Add(90*time.Second)) {
			return nil
		}
		r.Status = "failed"
		r.Error = "GitHub 返回的工作流与本次验收的编号、分支或模板不匹配"
		return nil
	}
	var list struct{ Jobs []smokeJob }
	if err := c.api.request(ctx, "GET", path+"/jobs?per_page=100", nil, &list); err != nil {
		return err
	}
	r.Conclusion = g.Conclusion
	r.Error = ""
	if g.Status == "in_progress" {
		r.Status = "in_progress"
	} else {
		r.Status = "queued"
	}
	for _, j := range list.Jobs {
		if j.Name != "smoke" || !slices.Equal(j.Labels, []string{r.Pool}) {
			continue
		}
		// A completed ephemeral runner can lose some registration metadata in
		// later GitHub responses. Keep the exact previously observed identity
		// for this attempt/job, but never combine conflicting observations.
		if (r.JobID != 0 && r.JobID != j.ID) || (r.LeaseID != "" &&
			((j.RunnerID > 0 && r.RunnerID != j.RunnerID) || (j.RunnerName != "" && j.RunnerName != "local-ci-"+r.LeaseID))) {
			r.Status, r.Error = "failed", "同一验收任务的 GitHub job 或 runner 身份发生冲突，无法核验设备回收"
			r.LeaseID = ""
			return nil
		}
		r.JobID = j.ID
		r.JobURL = fmt.Sprintf("%s/job/%d", r.RunURL, j.ID)
		r.JobStatus = j.Status
		r.JobConclusion = j.Conclusion
		r.JobStartedAt = j.StartedAt
		r.JobCompletedAt = j.CompletedAt
		r.Steps = j.Steps
		if r.LeaseID == "" {
			r.RunnerID = j.RunnerID
			if m := runnerLeaseName.FindStringSubmatch(j.RunnerName); m != nil && j.RunnerID > 0 {
				r.LeaseID = m[1]
			}
		}
		if g.Status == "completed" && j.Status == "completed" {
			r.Status = "completed"
			if g.Conclusion == "success" && j.Conclusion == "success" {
				for _, name := range []string{"Check the guest", "Build and test a Python module"} {
					if !slices.ContainsFunc(j.Steps, func(step SmokeStep) bool {
						return step.Name == name && step.Status == "completed" && step.Conclusion == "success"
					}) {
						r.Status, r.Error = "failed", "GitHub 未报告完成模板中的验收步骤："+name
						break
					}
				}
			}
		}
		return nil
	}
	if g.Status == "completed" {
		r.Status = "failed"
		r.Error = "GitHub 测试已结束，未找到匹配所选设备池的 smoke 任务"
	}
	return nil
}

// Refresh performs bounded polling and never creates a run. Terminal GitHub
// results stay available across restarts while the UI waits for VM cleanup.
func (s *SmokeTracker) Refresh(ctx context.Context, c *Coordinator) (SmokeRun, error) {
	if !s.op.TryLock() {
		return s.Current(), nil
	}
	defer s.op.Unlock()
	r := s.Current()
	if r.ID == "" || r.Done() {
		return r, nil
	}
	if !strings.EqualFold(r.Repository, c.settings.Repository) {
		return r, errors.New("测试记录属于另一仓库")
	}
	now := c.clock()
	if now.Before(s.nextRefresh) {
		return r, nil
	}
	s.nextRefresh = now.Add(8 * time.Second)
	_, err := c.privateBranch(ctx, false)
	if err == nil {
		err = r.inspect(ctx, c)
	}
	if !r.Done() && ((r.RunID == 0 && now.Sub(r.StartedAt) > 15*time.Minute) || now.Sub(r.StartedAt) > 26*time.Hour) {
		r.Status = "failed"
		r.Error = "超过验收跟踪时限，请在 GitHub 核对或取消原测试后重新运行"
	}
	if err != nil && !r.Done() {
		return r, err
	}
	return s.save(r)
}
