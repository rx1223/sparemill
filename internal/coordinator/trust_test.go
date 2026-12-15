package coordinator

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

func examplePR(repo string) workflowRun {
	r := runRepository{ID: 10, FullName: repo}
	head := runRef{Ref: "topic/build", SHA: strings.Repeat("b", 40), Repo: r}
	return workflowRun{
		ID: 82, Event: "pull_request", HeadBranch: head.Ref, HeadSHA: head.SHA,
		HeadRepository: r, Repository: r, Actor: runActor{ID: 8, Login: "demo", Type: "User"},
		PullRequests: []runPullRequest{{Number: 23, Head: head, Base: runRef{Ref: "main", Repo: r}}},
	}
}

func TestTrustedSources(t *testing.T) {
	_, c := newFixture(t)
	r := examplePR(c.settings.Repository)
	if c.policyReason(r, "main") == "" {
		t.Fatal("enabled without opt-in")
	}
	c.settings.TrustedBranches = true
	if reason := c.policyReason(r, "main"); reason != "" {
		t.Fatal(reason)
	}
	for name, change := range map[string]func(*workflowRun){
		"fork":           func(r *workflowRun) { r.HeadRepository.FullName = "fork/repo" },
		"fork head id":   func(r *workflowRun) { r.PullRequests[0].Head.Repo.ID++ },
		"different base": func(r *workflowRun) { r.PullRequests[0].Base.Repo.ID++ },
		"other target":   func(r *workflowRun) { r.PullRequests[0].Base.Ref = "stage" },
		"stale commit":   func(r *workflowRun) { r.HeadSHA = strings.Repeat("a", 40) },
		"missing head":   func(r *workflowRun) { r.HeadSHA = ""; r.PullRequests[0].Head.SHA = "" },
		"other source":   func(r *workflowRun) { r.HeadBranch = "other" },
		"missing pr":     func(r *workflowRun) { r.PullRequests = nil },
		"ambiguous":      func(r *workflowRun) { r.PullRequests = append(r.PullRequests, r.PullRequests[0]) },
		"target event":   func(r *workflowRun) { r.Event = "pull_request_target"; r.HeadBranch = "main" },
		"indirect event": func(r *workflowRun) { r.Event = "workflow_run" },
		"bot":            func(r *workflowRun) { r.Actor.Type = "Bot" },
		"fake login":     func(r *workflowRun) { r.Actor.Login = "../demo" },
		"unknown actor":  func(r *workflowRun) { r.Actor.ID = 0 },
		"refs":           func(r *workflowRun) { r.Event = "push"; r.HeadBranch = "refs/tags/release" },
		"invalid ref":    func(r *workflowRun) { r.Event = "workflow_dispatch"; r.HeadBranch = "topic/../x" },
	} {
		t.Run(name, func(t *testing.T) {
			run := examplePR(c.settings.Repository)
			change(&run)
			if c.policyReason(run, "main") == "" {
				t.Fatal("unexpectedly allowed")
			}
		})
	}
}

func TestTrustedQueueAndJIT(t *testing.T) {
	for _, tc := range []struct {
		name, event, permission string
		status                  int
		allow                   bool
	}{
		{"pr", "pull_request", "write", 200, true}, {"admin", "pull_request", "admin", 200, true},
		{"not writer", "pull_request", "read", 200, false}, {"revoked", "pull_request", "", 404, false},
		{"permission unavailable", "pull_request", "write", 503, false}, {"identity changed", "pull_request", "write", 200, false},
		{"push", "push", "write", 200, true}, {"manual", "workflow_dispatch", "write", 200, true},
		{"revoked after queue", "pull_request", "write", 200, true},
		{"branch moved after queue", "push", "write", 200, true},
		{"tag only", "push", "write", 200, false}, {"stale", "workflow_dispatch", "write", 200, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c := newFixture(t)
			c.settings.TrustedBranches = true
			run := examplePR(c.settings.Repository)
			run.Event = tc.event
			if tc.event != "pull_request" {
				run.PullRequests = nil
			}
			permissions, refs := 0, 0
			c.api.client.Transport = transport(func(req *http.Request) (*http.Response, error) {
				switch strings.TrimPrefix(req.URL.Path, "/repos/owner/repo") {
				case "/actions/runs":
					return queueReply(200, map[string]any{"workflow_runs": []workflowRun{run}}), nil
				case "/actions/runs/82/jobs":
					return queueReply(200, map[string]any{"jobs": []githubWorkflowJob{{ID: 1, RunID: 82, Status: "queued", Labels: []string{"sparemill-arm64"}}}}), nil
				case "/collaborators/demo/permission":
					permissions++
					if tc.name == "revoked after queue" && permissions > 1 {
						return queueReply(200, map[string]any{"permission": "read", "user": run.Actor}), nil
					}
					user := run.Actor
					if tc.name == "identity changed" {
						user.ID++
					}
					return queueReply(tc.status, map[string]any{"permission": tc.permission, "user": user}), nil
				case "/git/ref/heads/topic/build":
					refs++
					if tc.name == "tag only" {
						return queueReply(404, nil), nil
					}
					sha := run.HeadSHA
					if tc.name == "stale" || (tc.name == "branch moved after queue" && refs > 1) {
						sha = strings.Repeat("a", 40)
					}
					return queueReply(200, map[string]any{"ref": "refs/heads/topic/build", "object": map[string]string{"type": "commit", "sha": sha}}), nil
				}
				return f.reply(req)
			})
			ctx := context.Background()
			q, err := c.Queue(ctx)
			if err != nil || len(q.Jobs) != 1 || (q.Jobs[0].PolicyReason == "") != tc.allow {
				t.Fatalf("queue mismatch %+v %v", q, err)
			}
			l, err := c.Claim(ctx, "host", 4, 4096, "arm64")
			allowRegistration := tc.allow && !strings.HasSuffix(tc.name, "after queue")
			checks := 1
			if tc.allow {
				checks++
			}
			wantRefs := 0
			if tc.event != "pull_request" {
				wantRefs = checks
			}
			if err != nil || (l != nil) != allowRegistration || (f.registrations == 1) != allowRegistration || permissions != checks || refs != wantRefs {
				t.Fatalf("lease=%v err=%v registrations=%d permissions=%d refs=%d", l != nil, err, f.registrations, permissions, refs)
			}
			f.now = f.now.Add(time.Minute)
			if _, err = c.Queue(ctx); err != nil || permissions != checks+1 {
				t.Fatal("stale permission check", err, permissions)
			}
		})
	}
}

func TestTrustedPRRetryRechecksWriteAccess(t *testing.T) {
	for _, access := range []string{"write", "read"} {
		f := newOutage(t, true)
		f.c.settings.TrustedBranches = true
		run := examplePR("o/r")
		f.c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/repos/o/r/actions/runs/82":
				return queueReply(200, retryRun{workflowRun: run, Attempt: 1, Status: "completed", Conclusion: "failure"}), nil
			case "/repos/o/r/collaborators/demo/permission":
				return queueReply(200, map[string]any{"permission": access, "user": run.Actor}), nil
			}
			return f.reply(r)
		})
		f.reap(false)
		f.finish("failure", "cancelled")
		f.distinctHost()
		f.tick()
		f.tick()
		if f.posts > 1 || (f.posts == 1) != (access == "write") {
			t.Fatalf("access=%s posts=%d state=%s", access, f.posts, f.entry().Retry.Status)
		}
	}
}

func TestTrustedBranchWithIssueNumber(t *testing.T) {
	_, c := newFixture(t)
	c.settings.TrustedBranches = true
	run := examplePR(c.settings.Repository)
	run.HeadBranch = "topic/#123"
	run.PullRequests[0].Head.Ref = run.HeadBranch
	if reason := c.policyReason(run, "main"); reason != "" {
		t.Fatal(reason)
	}
	run.Event = "push"
	c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/collaborators/") {
			return queueReply(200, map[string]any{"permission": "write", "user": run.Actor}), nil
		}
		if !strings.HasSuffix(r.URL.EscapedPath(), "/git/ref/heads/topic/%23123") || r.URL.Fragment != "" {
			t.Errorf("invalid branch URL %v", r.URL)
		}
		return queueReply(200, map[string]any{"ref": "refs/heads/topic/#123", "object": map[string]string{"type": "commit", "sha": run.HeadSHA}}), nil
	})
	if reason, err := c.verifyTrust(context.Background(), run, &trustChecks{}); reason != "" || err != nil {
		t.Fatalf("%s %v", reason, err)
	}
}

func TestTrustedPoolConflicts(t *testing.T) {
	for _, tc := range []struct {
		name, label string
		fork, allow bool
	}{
		{"writer and read-only share label", "local-ci-arm64", false, false},
		{"writer and fork share label", "sparemill-arm64", true, false},
		{"different labels", "sparemill-x64", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c := newFixture(t)
			c.settings.TrustedBranches = true
			a, b := examplePR(c.settings.Repository), examplePR(c.settings.Repository)
			b.ID = 83
			b.Actor = runActor{ID: 9, Login: "reader", Type: "User"}
			if tc.fork {
				b.HeadRepository.FullName = "other/repo"
			}
			c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
				switch strings.TrimPrefix(r.URL.Path, "/repos/owner/repo") {
				case "/actions/runs":
					return queueReply(200, map[string]any{"workflow_runs": []workflowRun{a, b}}), nil
				case "/actions/runs/82/jobs":
					return queueReply(200, map[string]any{"jobs": []githubWorkflowJob{{ID: 1, RunID: 82, Status: "queued", Labels: []string{"sparemill-arm64"}}}}), nil
				case "/actions/runs/83/jobs":
					return queueReply(200, map[string]any{"jobs": []githubWorkflowJob{{ID: 2, RunID: 83, Status: "queued", Labels: []string{tc.label}}}}), nil
				case "/collaborators/demo/permission":
					return queueReply(200, map[string]any{"permission": "write", "user": a.Actor}), nil
				case "/collaborators/reader/permission":
					return queueReply(200, map[string]any{"permission": "read", "user": b.Actor}), nil
				}
				return f.reply(r)
			})
			ctx := context.Background()
			q, err := c.Queue(ctx)
			if err != nil || len(q.Jobs) != 2 || (q.Jobs[0].PolicyReason == "") != tc.allow || q.Jobs[1].PolicyReason == "" {
				t.Fatalf("incorrect queue %+v %v", q, err)
			}
			l, err := c.Claim(ctx, "host", 4, 4096, "arm64")
			if err != nil || (l != nil) != tc.allow || (f.registrations == 1) != tc.allow {
				t.Fatal("incorrect JIT registration", f.registrations, err)
			}
		})
	}
}
