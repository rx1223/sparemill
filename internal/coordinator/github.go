package coordinator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rx1223/sparemill/internal/appsecret"
	"github.com/rx1223/sparemill/internal/githubapp"
)

type installationTokenSource interface {
	Token(context.Context) (string, error)
	Invalidate(string)
}

type githubAPI struct {
	base          string
	token         string
	app           installationTokenSource
	appErr        error
	client        *http.Client
	mu            sync.Mutex
	retryAfter    time.Time
	optionalReset time.Time // reserve the last requests for live work
}

func (a AppInstallation) credentials(dir string) (githubapp.Credentials, error) {
	key, err := appsecret.Load(dir, a.KeyRef)
	if err != nil {
		return githubapp.Credentials{}, err
	}
	return githubapp.Credentials{AppID: a.AppID, InstallationID: a.InstallationID, Slug: a.Slug, PrivateKey: key, TokenPolicy: a.TokenPolicy}, nil
}

// AppRepositories returns private repositories already authorized for this
// installation. It never falls back to a saved PAT or changes stored settings.
func AppRepositories(ctx context.Context, settings Settings, keyDir string) ([]string, error) {
	if settings.GitHubApp == nil {
		return nil, githubapp.ErrNotInstalled
	}
	creds, err := settings.GitHubApp.credentials(keyDir)
	if err != nil {
		return nil, err
	}
	return githubapp.PrivateRepositories(ctx, creds, settings.Repository)
}

// Keep the local settings UI available if the key was moved or access was
// revoked. Never silently fall back to an administrator's PAT.
func (g *githubAPI) useApp(dir, repo string, a AppInstallation) {
	g.token = ""
	creds, err := a.credentials(dir)
	if err == nil {
		g.app, err = githubapp.NewSource(creds, repo)
	}
	if err != nil {
		g.appErr = errors.New("无法使用 GitHub App 私钥，请重新连接或切换到个人令牌")
	}
}

// PrepareAppKey creates a fresh token cache for this repository. The caller
// serializes settings changes and invokes the returned swap only after all
// repositories are ready and the new key reference is durable.
func (c *Coordinator) PrepareAppKey(next AppInstallation, keyDir string) (func(), error) {
	g := &c.api
	g.mu.Lock()
	current := c.settings.GitHubApp
	g.mu.Unlock()
	if c.settings.AuthMode != "app" || current == nil || current.AppID != next.AppID || current.InstallationID != next.InstallationID {
		return nil, githubapp.ErrAccessDenied
	}
	creds, err := next.credentials(keyDir)
	if err != nil {
		return nil, err
	}
	source, err := githubapp.NewSource(creds, c.settings.Repository)
	if err != nil {
		return nil, err
	}
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		c.settings.GitHubApp = &next
		g.app, g.appErr = source, nil
	}, nil
}

func newGitHubAPI(repository, token string) githubAPI {
	return githubAPI{base: "https://api.github.com/repos/" + repository, token: token,
		client: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
}

func (g *githubAPI) checkActionsAccess(ctx context.Context) error {
	if err := g.request(ctx, "GET", "/actions/runs?per_page=1", nil, nil); err != nil {
		return g.setupCheckError(err, "任务列表", "确认仓库已启用 GitHub Actions，令牌具有 Actions 读取权限")
	}
	if err := g.request(ctx, "GET", "/actions/runners?per_page=1", nil, nil); err != nil {
		return g.setupCheckError(err, "Runner 列表", "请用有仓库管理权限的账号，给令牌授予 Administration 读写权限")
	}
	return nil
}

type apiStatus int

func (s apiStatus) Error() string { return fmt.Sprintf("GitHub returned HTTP %d", int(s)) }

func (g *githubAPI) setupCheckError(err error, resource, guidance string) error {
	g.mu.Lock()
	retry := g.retryAfter
	g.mu.Unlock()
	if time.Now().Before(retry) {
		return fmt.Errorf("GitHub 已限制请求次数，请在 %s 后重试", retry.Local().Format("15:04:05"))
	}
	var status apiStatus
	if !errors.As(err, &status) {
		return fmt.Errorf("无法从 GitHub 读取%s，请检查网络后重试：%w", resource, err)
	}
	switch status {
	case http.StatusUnauthorized:
		return fmt.Errorf("GitHub 未接受令牌，请重新复制有效令牌并粘贴到本机面板（%w）", err)
	case http.StatusForbidden, http.StatusNotFound:
		return fmt.Errorf("无法读取%s。%s。组织若要求审批，请确认令牌已获批准（%w）", resource, guidance, err)
	default:
		return fmt.Errorf("GitHub 暂时无法返回%s，请稍后重试（%w）", resource, err)
	}
}

var errRateLimited = errors.New("GitHub rate limit")

func (g *githubAPI) deferOptionalReads() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	return now.Before(g.optionalReset) || now.Before(g.retryAfter)
}

func (g *githubAPI) request(ctx context.Context, method, path string, input, output any) error {
	return g.attempt(ctx, method, path, input, output, true)
}

func (g *githubAPI) attempt(ctx context.Context, method, path string, input, output any, refresh bool) error {
	g.mu.Lock()
	retry := g.retryAfter
	// A response from a pre-rotation request must only invalidate its own
	// token source. Never hold the lock for the network round trip.
	source, sourceErr := g.app, g.appErr
	g.mu.Unlock()
	if time.Now().Before(retry) {
		return fmt.Errorf("%w, retry after %s", errRateLimited, retry.Format(time.RFC3339))
	}
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, g.base+path, body)
	if err != nil {
		return err
	}
	token := g.token
	if sourceErr != nil {
		return sourceErr
	}
	if source != nil {
		token, err = source.Token(ctx)
		if err != nil {
			return err
		}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	page, _ := output.(*runListPage)
	if page != nil && page.ifNoneMatch != "" {
		req.Header.Set("If-None-Match", page.ifNoneMatch)
	}
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return fmt.Errorf("contact GitHub: %w", err)
	}
	if resp.StatusCode == http.StatusUnauthorized && source != nil {
		resp.Body.Close()
		source.Invalidate(token)
		// Never replay a dispatch, registration or retry request.
		if refresh && method == http.MethodGet {
			return g.attempt(ctx, method, path, input, output, false)
		}
		return githubapp.ErrAccessDenied
	}
	defer resp.Body.Close()
	limited := resp.StatusCode == 429 || resp.Header.Get("X-RateLimit-Remaining") == "0"
	if remaining, err := strconv.Atoi(resp.Header.Get("X-RateLimit-Remaining")); err == nil && remaining < 100 {
		if reset, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			g.mu.Lock()
			g.optionalReset = time.Unix(reset, 0).Add(time.Second)
			g.mu.Unlock()
		}
	}
	if resp.StatusCode == 403 && !limited {
		// An ordinary permission error (e.g. a read-only token attempting a
		// dispatch) must not disable permitted reads of the workflow queue.
		var body struct{ Message string }
		_ = json.NewDecoder(io.LimitReader(resp.Body, 8<<10)).Decode(&body)
		limited = resp.Header.Get("Retry-After") != "" || strings.Contains(strings.ToLower(body.Message), "rate limit")
	}
	if limited {
		var until time.Time
		if resp.StatusCode == 403 || resp.StatusCode == 429 {
			until = time.Now().Add(time.Minute)
		}
		if sec, err := strconv.ParseInt(resp.Header.Get("Retry-After"), 10, 64); err == nil && sec > 0 {
			until = time.Now().Add(time.Duration(sec) * time.Second)
		}
		if reset, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil && resp.Header.Get("X-RateLimit-Remaining") == "0" && time.Unix(reset, 0).After(until) {
			until = time.Unix(reset, 0).Add(time.Second)
		}
		g.mu.Lock()
		if until.After(g.retryAfter) {
			g.retryAfter = until
		}
		g.mu.Unlock()
	}
	if page != nil && page.ifNoneMatch != "" && resp.StatusCode == http.StatusNotModified {
		return nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if limited && (resp.StatusCode == 403 || resp.StatusCode == 429) {
			return fmt.Errorf("%w: %w", errRateLimited, apiStatus(resp.StatusCode))
		}
		return apiStatus(resp.StatusCode)
	}
	if output == nil {
		return nil
	}
	if page != nil {
		page.etag = resp.Header.Get("ETag")
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(output)
}

var errNotPrivate = errors.New("a private GitHub repository is required")

func (c *Coordinator) repository(ctx context.Context) (string, error) {
	var repo struct {
		Private       bool
		Visibility    string
		DefaultBranch string `json:"default_branch"`
		FullName      string `json:"full_name"`
	}
	if err := c.api.request(ctx, "GET", "", nil, &repo); err != nil {
		return "", err
	}
	if !repo.Private || repo.Visibility != "private" || !strings.EqualFold(repo.FullName, c.settings.Repository) {
		return "", errNotPrivate
	}
	if repo.DefaultBranch == "" {
		return "", errors.New("GitHub returned no default branch")
	}
	return repo.DefaultBranch, nil
}

type demand struct {
	queued    map[string]*poolDemand
	trust     trustChecks // scoped to this short scan batch
	blocked   map[string]bool
	busy      map[int64]bool
	history   []githubWorkflowJob
	jobs      []QueueJob
	excluded  []workflowRun
	truncated bool
	observed  bool  // at least one REST page read successfully in this batch
	warning   error // most recent temporary failure in a partial sweep
}

type poolDemand struct {
	smart           *smartRoute
	key, arch       string
	cpus, memoryMiB int
	count           int
	trusted         []*workflowRun // one original event per grant needing a final writer check
	oldest          time.Time
}

func (d *demand) countJob(j QueueJob, source *workflowRun) {
	p := d.queued[j.pool]
	if p == nil {
		p = &poolDemand{key: j.pool, arch: j.Arch, cpus: j.CPUs, memoryMiB: j.MemoryMiB, oldest: j.CreatedAt}
		d.queued[j.pool] = p
	}
	p.count++
	if source != nil {
		p.trusted = append(p.trusted, source)
	}
	if j.CreatedAt.Before(p.oldest) {
		p.oldest = j.CreatedAt
	}
}

var queueRunStatuses = [...]string{"queued", "in_progress"}

// A sweep can span many claims. Only one bounded batch owns its cursor at a
// time. Keep the REST page and deduplication state when the caller goes away.
type queueCursor struct {
	runningTag    string
	runningIDs    map[int64]bool
	queuedShortID int64
	status        int
	page          int
	runs          []workflowRun
	seenRuns      map[int64]bool
	blocked       map[string]bool // pools with an observed ineligible job in this sweep
	jobPage       int
	seenJobs      map[int64]bool
}

func newQueueCursor() *queueCursor {
	return &queueCursor{page: 1, seenRuns: make(map[int64]bool), blocked: make(map[string]bool)}
}

func (s *queueCursor) complete() bool {
	return s.status == len(queueRunStatuses) && len(s.runs) == 0
}

func unavailableQueuePage(err error) bool {
	if errors.Is(err, errRateLimited) {
		return false
	}
	var status apiStatus
	var transportErr *url.Error
	return errors.As(err, &transportErr) || (errors.As(err, &status) && (status == 408 || status >= 500))
}

// Each step reads one queue page plus any necessary trust checks. A missing or temporarily unreadable
// run cannot discard verified jobs from other runs; it will be revisited in
// the next sweep. Repository-wide permission and rate-limit errors fail closed.
func (s *queueCursor) step(ctx context.Context, c *Coordinator, branch, arch string, d *demand) error {
	if len(s.runs) != 0 {
		run := s.runs[0]
		if s.jobPage == 0 {
			s.jobPage, s.seenJobs = 1, make(map[int64]bool)
		}
		jobs, err := c.jobPage(ctx, run.ID, s.jobPage)
		if err != nil {
			if ctx.Err() != nil || (!errors.Is(err, apiStatus(404)) && !unavailableQueuePage(err)) {
				return err
			}
			d.truncated = true
			d.warning = err
		} else {
			d.observed = true
			reason := c.policyReason(run, branch)
			var source *workflowRun
			if reason == "" && run.requiresTrust(branch) {
				source = &run
				for _, job := range jobs {
					if item, ok := c.queueJob(run, job, arch); (ok && item.PolicyReason == "") || c.matchSmartRoute(run, job, arch) != nil {
						reason, err = c.verifyTrust(ctx, run, &d.trust)
						if err != nil {
							if ctx.Err() != nil || errors.Is(err, errRateLimited) {
								return err
							}
							d.truncated, d.warning = true, err
						}
						break
					}
				}
			}
			if reason == "" && c.settings.SmartFallback {
				c.addSmartRoutes(ctx, run, jobs, arch, d)
				// A run can be in progress before its hosted route starts.
				// Keep only one queued short marker as a cache hint, never a permit.
				for _, j := range jobs {
					if j.ID > s.queuedShortID && j.RunID == run.ID && j.Status == "queued" && j.Conclusion == "" &&
						len(j.Labels) == 1 && j.Labels[0] == "ubuntu-latest" && strings.HasSuffix(j.Name, "-15") && routeName.MatchString(j.Name) {
						s.queuedShortID = j.ID
					}
				}
			}
			c.observeJobPage(run, jobs, arch, reason, source, s.seenJobs, d)
			if len(jobs) == 100 {
				s.jobPage++
				return nil
			}
		}
		s.runs, s.jobPage, s.seenJobs = s.runs[1:], 0, nil
		return nil
	}

	var result runListPage
	status := queueRunStatuses[s.status]
	path := fmt.Sprintf("/actions/runs?status=%s&per_page=100&page=%d", status, s.page)
	if err := c.api.request(ctx, "GET", path, nil, &result); err != nil {
		if ctx.Err() != nil || !unavailableQueuePage(err) {
			return err
		}
		// There may still be jobs in the other status, or in the next sweep
		// before this missing page. Keep confirmed work and mark the gap.
		s.status++
		s.page = 1
		d.truncated = true
		d.warning = err
		return nil
	}
	d.observed = true
	if status == "in_progress" && s.page == 1 && c.settings.SmartFallback {
		s.runningTag = result.etag
		s.runningIDs = make(map[int64]bool, len(result.Runs))
		for _, run := range result.Runs {
			s.runningIDs[run.ID] = true
		}
	}
	for _, run := range result.Runs {
		if run.ID <= 0 || s.seenRuns[run.ID] {
			continue
		}
		s.seenRuns[run.ID] = true
		// In trusted mode, inspect ineligible runs too. A rejected job with
		// the same label could otherwise consume a valid job's registration.
		if c.settings.TrustedBranches || c.policyReason(run, branch) == "" {
			s.runs = append(s.runs, run)
		} else if len(d.excluded) < policyPageBudget {
			d.excluded = append(d.excluded, run)
		} else {
			d.truncated = true
		}
	}
	if s.page == 10 && len(result.Runs) == 100 && (result.TotalCount > 1000 || result.TotalCount == 0) {
		d.truncated = true
	}
	if len(result.Runs) < 100 || s.page == 10 {
		s.status++
		s.page = 1
	} else {
		s.page++
	}
	return nil
}

// GitHub's created_at is job creation time. Dependencies and approvals can
// make it earlier than the moment this job became eligible for a runner.
type githubWorkflowJob struct {
	ID              int64
	RunID           int64     `json:"run_id"`
	Attempt         int64     `json:"run_attempt"`
	Workflow        string    `json:"workflow_name"`
	StartedAt       time.Time `json:"started_at"`
	CompletedAt     time.Time `json:"completed_at"`
	Name            string
	Status          string
	Conclusion      string
	RunnerName      string `json:"runner_name"`
	RunnerGroupName string `json:"runner_group_name,omitempty"`
	RunnerID        int64  `json:"runner_id"`
	Labels          []string
	CreatedAt       time.Time `json:"created_at"`
}

func (c *Coordinator) jobPage(ctx context.Context, runID int64, page int) ([]githubWorkflowJob, error) {
	var result struct{ Jobs []githubWorkflowJob }
	path := fmt.Sprintf("/actions/runs/%d/jobs?filter=latest&per_page=100&page=%d", runID, page)
	err := c.api.request(ctx, "GET", path, nil, &result)
	return result.Jobs, err
}

func (c *Coordinator) jobURL(runID, jobID int64) string {
	return fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", c.settings.Repository, runID, jobID)
}

const waitingForDefaultArch = "等待仓库默认架构。请连接一台 Runner，让 Coordinator 推荐并保存默认架构。"

// NeedsDefaultArch excludes jobs that also have an independent policy denial.
func (j QueueJob) NeedsDefaultArch() bool { return j.PolicyReason == waitingForDefaultArch }

func (c *Coordinator) queueJob(run workflowRun, job githubWorkflowJob, defaultArch string) (QueueJob, bool) {
	if job.Status != "queued" {
		return QueueJob{}, false
	}
	pool, reason, local := queueLabels(job.Labels)
	if !local {
		return QueueJob{}, false
	}
	arch := pool.Arch
	if reason == "" && arch == "" {
		arch = defaultArch
		if arch == "" {
			reason = waitingForDefaultArch
		}
	}
	var cpus, memory int
	if pool.Key != "" {
		cpus, memory = pool.resources(c.settings.MinimumCPUs(), c.settings.MemoryMiB)
	}
	return QueueJob{
		ID: job.ID, RunID: run.ID, WorkflowID: run.WorkflowID, Name: job.Name, Workflow: run.Name, Arch: arch, Branch: run.HeadBranch, Event: run.Event,
		URL:       c.jobURL(run.ID, job.ID),
		CreatedAt: job.CreatedAt, Labels: job.Labels, PolicyReason: reason, pool: pool.Key, CPUs: cpus, MemoryMiB: memory,
	}, true
}

func (c *Coordinator) observeJobPage(run workflowRun, jobs []githubWorkflowJob, arch, reason string, source *workflowRun, seenJobs map[int64]bool, d *demand) {
	c.comparisons.offer(run, jobs)
	for _, job := range jobs {
		if job.ID > 0 {
			if seenJobs[job.ID] {
				continue
			}
			seenJobs[job.ID] = true
		}
		if reason == "" && job.ID > 0 && (job.RunID == 0 || job.RunID == run.ID) && watchJob(job) && len(d.history) < maxTrackedJobs {
			job.RunID, job.Workflow = run.ID, run.Name
			d.history = append(d.history, job)
		}
		if job.Status == "in_progress" && job.RunnerID > 0 {
			d.busy[job.RunnerID] = true
		}
		item, ok := c.queueJob(run, job, arch)
		if !ok {
			continue
		}
		if reason != "" {
			if item.pool != "" {
				d.blocked[item.pool] = true
			}
			item.PolicyReason = strings.TrimSpace(reason + " " + item.PolicyReason)
		} else if item.PolicyReason == "" {
			d.countJob(item, source)
		}
		if item.ID > 0 {
			if len(d.jobs) < maxQueueJobs {
				d.jobs = append(d.jobs, item)
			} else {
				d.truncated = true
			}
		}
	}
}

func (c *Coordinator) register(ctx context.Context, id, pool string) (int64, string, error) {
	// A JIT registration can take any job matching its labels. Keep ordinary
	// jobs separate from the two interchangeable explicit architecture aliases.
	labels := []string{pool}
	if pool == "arm64" || pool == "x64" {
		labels = []string{"sparemill-" + pool, "local-ci-" + pool}
	}
	input := struct {
		Name   string   `json:"name"`
		Group  int      `json:"runner_group_id"`
		Labels []string `json:"labels"`
		Work   string   `json:"work_folder"`
	}{"local-ci-" + id, 1, labels, "_work"}
	var result struct {
		Runner struct{ ID int64 }
		Config string `json:"encoded_jit_config"`
	}
	if err := c.api.request(ctx, "POST", "/actions/runners/generate-jitconfig", input, &result); err != nil {
		return 0, "", err
	}
	if result.Runner.ID <= 0 || result.Config == "" {
		return result.Runner.ID, "", errors.New("GitHub returned an incomplete JIT registration")
	}
	return result.Runner.ID, result.Config, nil
}

func (c *Coordinator) unregister(ctx context.Context, id string, runnerID int64) error {
	// A process or network failure after the POST can leave the numeric ID unknown.
	if runnerID == 0 {
		for page := 1; ; page++ {
			var result struct {
				Runners []struct {
					ID   int64
					Name string
				}
			}
			path := fmt.Sprintf("/actions/runners?per_page=100&page=%d", page)
			if err := c.api.request(ctx, "GET", path, nil, &result); err != nil {
				return err
			}
			for _, r := range result.Runners {
				if r.Name == "local-ci-"+id {
					runnerID = r.ID
					break
				}
			}
			if runnerID > 0 || len(result.Runners) < 100 {
				break
			}
		}
	}
	if runnerID == 0 {
		return nil
	}
	err := c.api.request(ctx, "DELETE", fmt.Sprintf("/actions/runners/%d", runnerID), nil, nil)
	if errors.Is(err, apiStatus(404)) {
		return nil
	} // Normal single-job deregistration.
	return err
}

func (c *Coordinator) runnerBusy(ctx context.Context, id int64) (bool, error) {
	var result struct{ Busy bool }
	err := c.api.request(ctx, "GET", fmt.Sprintf("/actions/runners/%d", id), nil, &result)
	if errors.Is(err, apiStatus(404)) {
		return false, nil
	}
	return result.Busy, err
}
