package coordinator

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

type runRepository struct {
	ID       int64
	FullName string `json:"full_name"`
}
type runActor struct {
	ID          int64
	Login, Type string
}

func (a runActor) validUser() bool {
	return a.Type == "User" && a.ID > 0 && validLogin.MatchString(a.Login)
}

type runRef struct {
	Ref, SHA string
	Repo     runRepository
}
type runPullRequest struct {
	Number     int64
	Head, Base runRef
}
type workflowRun struct {
	ID              int64
	WorkflowID      int64 `json:"workflow_id"`
	Name, Event     string
	HeadBranch      string        `json:"head_branch"`
	HeadSHA         string        `json:"head_sha"`
	HeadRepository  runRepository `json:"head_repository"`
	Repository      runRepository
	Actor           runActor
	TriggeringActor runActor         `json:"triggering_actor"`
	PullRequests    []runPullRequest `json:"pull_requests"`
}

func (r workflowRun) requiresTrust(branch string) bool {
	return r.Event == "pull_request" || r.HeadBranch != branch
}

var commitSHA = regexp.MustCompile("^[0-9a-f]{40}$")

// Only the original event can confer trust. A maintainer re-running a fork's
// workflow cannot turn it into a trusted event. GitHub also uses the original
// actor's privileges when an automatic recovery triggers the second attempt.
func (c *Coordinator) policyReason(r workflowRun, branch string) string {
	repository := c.settings.Repository
	if !strings.EqualFold(r.HeadRepository.FullName, repository) {
		return fmt.Sprintf("任务来源为 %s（事件 %s，分支 %s）。仅允许已连接的同一仓库。", r.HeadRepository.FullName, r.Event, r.HeadBranch)
	}
	if r.Event != "push" && r.Event != "workflow_dispatch" {
		if !c.settings.TrustedBranches {
			return fmt.Sprintf("此池只为 push 和 workflow_dispatch 供给容量，本次事件为 %s，分支为 %s。", r.Event, r.HeadBranch)
		}
		if r.Event != "pull_request" {
			return fmt.Sprintf("可信分支策略不支持事件 %s。", r.Event)
		}
	}
	if !r.requiresTrust(branch) {
		return ""
	}
	if !c.settings.TrustedBranches {
		return fmt.Sprintf("本次 %s 在分支 %s 上。此池只为默认分支 %s 供给容量。", r.Event, r.HeadBranch, branch)
	}
	if r.Repository.ID <= 0 || r.HeadRepository.ID != r.Repository.ID || !strings.EqualFold(r.Repository.FullName, repository) ||
		!validHead(r.HeadBranch) || !commitSHA.MatchString(r.HeadSHA) {
		return "无法核实同仓分支和提交。"
	}
	if !r.Actor.validUser() {
		return "仅允许由具备写权限的个人账号发起的任务。"
	}
	if r.Event == "pull_request" {
		const denied = "PR 必须来自同一仓库、指向默认分支，且提交与本次运行匹配。"
		if len(r.PullRequests) != 1 {
			return denied
		}
		p := r.PullRequests[0]
		if p.Number <= 0 || p.Head.Repo.ID != r.Repository.ID || p.Base.Repo.ID != r.Repository.ID ||
			p.Base.Ref != branch || p.Head.Ref == branch || p.Head.Ref != r.HeadBranch || p.Head.SHA != r.HeadSHA {
			return denied
		}
	}
	return ""
}

var validLogin = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_-]*$")

func validHead(ref string) bool {
	if strings.HasPrefix(ref, "refs/") || strings.ContainsAny(ref, "\\?") {
		return false
	}
	for _, part := range strings.Split(ref, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// Never reuse these positive results across scan batches, changes of policy,
// or retry decisions. The full repository context belongs to one Coordinator.
type trustChecks struct {
	writers map[runActor]bool
	heads   map[string]string
}

const missingBranchAccess = "无法读取分支提交，请确认具有 Contents 读取权限。"

func (c *Coordinator) verifyWriter(ctx context.Context, actor runActor, checks *trustChecks) (string, error) {
	if checks.writers == nil {
		checks.writers = make(map[runActor]bool)
	}
	ok, seen := checks.writers[actor]
	if !seen {
		var access struct {
			Permission string
			User       runActor
		}
		err := c.api.request(ctx, "GET", "/collaborators/"+url.PathEscape(actor.Login)+"/permission", nil, &access)
		if err != nil && !errors.Is(err, apiStatus(404)) {
			return "无法核验触发账号的仓库写权限。", err
		}
		ok = err == nil && access.User.ID == actor.ID && strings.EqualFold(access.User.Login, actor.Login) &&
			(access.Permission == "admin" || access.Permission == "write")
		checks.writers[actor] = ok
	}
	if !ok {
		return "触发账号没有已核实的仓库写权限。", nil
	}
	return "", nil
}

// verifyTrust checks eligible non-default runs and all smart routes. For
// PRs, Actions already supplies the head and base repo IDs, refs and head SHA.
// Push and dispatch event metadata can also describe a tag. Require a live
// branch at the exact commit before giving those events capacity.
func (c *Coordinator) verifyTrust(ctx context.Context, r workflowRun, checks *trustChecks) (string, error) {
	if reason, err := c.verifyWriter(ctx, r.Actor, checks); err != nil || reason != "" {
		return reason, err
	}
	if r.Event == "pull_request" {
		return "", nil
	}
	if checks.heads == nil {
		checks.heads = make(map[string]string)
	}
	sha, seen := checks.heads[r.HeadBranch]
	if !seen {
		var head struct {
			Ref    string
			Object struct{ Type, SHA string }
		}
		parts := strings.Split(r.HeadBranch, "/")
		for i := range parts {
			parts[i] = url.PathEscape(parts[i])
		}
		refs := &c.api
		if c.settings.SmartFallback {
			var err error
			if _, refs, err = c.smartAPIs(); err != nil {
				return missingBranchAccess, err
			}
		}
		err := refs.request(ctx, "GET", "/git/ref/heads/"+strings.Join(parts, "/"), nil, &head)
		if err != nil && !errors.Is(err, apiStatus(404)) {
			return missingBranchAccess, err
		}
		if err == nil && head.Ref == "refs/heads/"+r.HeadBranch && head.Object.Type == "commit" {
			sha = head.Object.SHA
		}
		checks.heads[r.HeadBranch] = sha
	}
	if sha != r.HeadSHA {
		return "仅允许当前分支的最新提交，无法核实此分支或提交已更新。", nil
	}
	return "", nil
}
