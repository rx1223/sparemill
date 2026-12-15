package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/githubapp"
	"github.com/rx1223/sparemill/internal/protocol"
)

type smartTest struct {
	*fixture
	c                                        *Coordinator
	run                                      workflowRun
	job                                      githubWorkflowJob
	labels, signals                          []string
	online, badLabel, lateProbe, failSignal  bool
	denyAfterScan, missingBusy, forbidSignal bool
	permissionReads                          int
}

func setupSmart(t *testing.T) *smartTest {
	f, c := newFixture(t)
	s := &smartTest{fixture: f, c: c, run: examplePR("owner/repo")}
	c.settings.SmartFallback = true
	c.settings.TrustedBranches = true
	c.settings.DefaultArch = AutoArch
	s.job = githubWorkflowJob{ID: 91, RunID: 82, Attempt: 1, StartedAt: f.now, Name: "route / sparemill-route-v1-unit-2-120", Status: "in_progress", Labels: []string{"ubuntu-latest"}}
	c.api.client.Transport = transport(s.handle)
	return s
}

func (s *smartTest) handle(req *http.Request) (*http.Response, error) {
	path := strings.TrimPrefix(req.URL.Path, "/repos/owner/repo")
	switch path {
	case "/actions/runs":
		var runs []workflowRun
		if req.URL.Query().Get("status") == "in_progress" {
			runs = []workflowRun{s.run}
		}
		return queueReply(200, map[string]any{"workflow_runs": runs}), nil
	case "/actions/runs/82/jobs":
		return queueReply(200, map[string]any{"jobs": []githubWorkflowJob{s.job}}), nil
	case "/actions/runs/82":
		return queueReply(200, retryRun{workflowRun: s.run, Status: "in_progress", Attempt: 1}), nil
	case "/actions/jobs/91":
		return queueReply(200, s.job), nil
	case "/collaborators/demo/permission":
		s.permissionReads++
		permission := "write"
		if s.denyAfterScan && s.permissionReads > 1 {
			permission = "read"
		}
		return queueReply(200, map[string]any{"permission": permission, "user": s.run.Actor}), nil
	case "/git/ref/heads/main":
		return queueReply(200, map[string]any{"ref": "refs/heads/main", "object": map[string]string{"type": "commit", "sha": s.run.HeadSHA}}), nil
	case "/actions/runners/generate-jitconfig":
		var reg struct {
			Name   string
			Labels []string
		}
		if err := json.NewDecoder(req.Body).Decode(&reg); err != nil {
			return nil, err
		}
		if len(reg.Labels) != 1 || !regexp.MustCompile(`^sparemill-jit-82-1-91-[0-9a-f]{16}$`).MatchString(reg.Labels[0]) || slices.Contains(s.labels, reg.Labels[0]) {
			return nil, fmt.Errorf("invalid registration %v", reg)
		}
		s.labels = append(s.labels, reg.Labels[0])
		return queueReply(201, map[string]any{"runner": map[string]any{"id": len(s.labels)}, "encoded_jit_config": "test-jit"}), nil
	case "/actions/runners/1", "/actions/runners/2":
		if req.Method == http.MethodDelete {
			s.deleted++
			return queueReply(204, nil), nil
		}
		id := int(path[len(path)-1] - '0')
		label := s.labels[id-1]
		if s.badLabel {
			label = "sparemill"
		}
		status := "offline"
		if s.online {
			status = "online"
		}
		if s.lateProbe {
			s.now = s.job.StartedAt.Add(121 * time.Second)
		}
		reply := map[string]any{"id": id, "status": status, "busy": s.busy, "labels": []map[string]string{{"name": label}}}
		if s.missingBusy {
			delete(reply, "busy")
		}
		return queueReply(200, reply), nil
	case "/statuses/" + s.run.HeadSHA:
		var signal struct{ Context, State, Description string }
		if err := json.NewDecoder(req.Body).Decode(&signal); err != nil {
			return nil, err
		}
		if req.Method != "POST" || signal.Context != "sparemill/route/82/1/91" || signal.State != "success" || (signal.Description != "preparing" && !slices.Contains(s.labels, signal.Description)) {
			return nil, fmt.Errorf("bad signal %v", signal)
		}
		s.signals = append(s.signals, signal.Description)
		if s.forbidSignal {
			return queueReply(http.StatusForbidden, map[string]string{"message": "private status permission details"}), nil
		}
		if s.failSignal {
			return nil, errors.New("ambiguous status response")
		}
		return queueReply(201, nil), nil
	}
	return s.reply(req)
}

func (s *smartTest) claim(device, arch string) *protocol.Lease {
	s.t.Helper()
	l, err := s.c.Claim(context.Background(), device, 4, 6144, arch)
	if err != nil {
		s.t.Fatal(err)
	}
	return l
}

func (s *smartTest) restart() {
	s.t.Helper()
	c, err := New(s.c.settings, s.dir)
	if err != nil {
		s.t.Fatal(err)
	}
	c.clock = func() time.Time { return s.now }
	c.api.client.Transport = transport(s.handle)
	s.c = c
}

func TestSmartPreparedSlotsAndSignals(t *testing.T) {
	s := setupSmart(t)
	ctx := context.Background()
	first := s.claim("host-a", "arm64")
	second := s.claim("host-b", "x64")
	if first == nil || second == nil || first.CPUs != 2 || second.MemoryMiB != 3072 || s.claim("host-c", "x64") != nil || len(s.labels) != 2 {
		t.Fatal("wrong number or size of JIT slots")
	}
	s.c.pollSmart(ctx, 0)
	if !slices.Equal(s.signals, []string{"preparing"}) {
		t.Fatal(s.signals)
	}
	s.online = true
	s.badLabel = true
	s.c.pollSmart(ctx, 0)
	s.badLabel = false
	s.busy = true
	s.c.pollSmart(ctx, 0)
	if len(s.signals) != 1 {
		t.Fatal(s.signals)
	}
	s.busy = false
	s.c.pollSmart(ctx, 0)
	s.restart()
	s.c.pollSmart(ctx, 0)
	if len(s.signals) != 3 || !slices.Contains(s.signals, s.labels[0]) || !slices.Contains(s.signals, s.labels[1]) {
		t.Fatal(s.signals)
	}
	if err := s.c.Finish(ctx, "host-a", first.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.c.reap(ctx); err != nil {
		t.Fatal(err)
	}
	s.now = s.now.Add(18 * time.Second)
	s.restart()
	if s.claim("host-c", "arm64") != nil || len(s.labels) != 2 {
		t.Fatal("lost slot consumption after cleanup/restart")
	}
}

func TestSmartTrustAndRouteWindow(t *testing.T) {
	for name, mutate := range map[string]func(s *smartTest){
		"disabled":                  func(s *smartTest) { s.c.settings.SmartFallback = false },
		"default branch only":       func(s *smartTest) { s.c.settings.TrustedBranches = false },
		"PR details missing":        func(s *smartTest) { s.run.PullRequests = nil },
		"fork":                      func(s *smartTest) { s.run.HeadRepository.ID++ },
		"actor lost permission":     func(s *smartTest) { s.denyAfterScan = true },
		"unconfigured default arch": func(s *smartTest) { s.c.settings.DefaultArch = "" },
		"requires docker":           func(s *smartTest) { s.c.settings.Docker = true },
		"undersized":                func(s *smartTest) { s.c.settings.CPUs = 6 },
		"stale":                     func(s *smartTest) { s.now = s.now.Add(120 * time.Second) },
		"future":                    func(s *smartTest) { s.job.StartedAt = s.now.Add(time.Second) },
		"wrong id":                  func(s *smartTest) { s.job.RunID++ },
		"wrong attempt":             func(s *smartTest) { s.job.Attempt++ },
		"too many":                  func(s *smartTest) { s.job.Name = "sparemill-route-v1-unit-17-120" },
		"invalid format":            func(s *smartTest) { s.job.Name = "xsparemill-route-v1-unit-1-120" },
		"invalid suffix":            func(s *smartTest) { s.job.Name += " (2)" },
		"not hosted":                func(s *smartTest) { s.job.Labels = []string{"other"} },
		"completed":                 func(s *smartTest) { s.job.Status = "completed" },
	} {
		t.Run(name, func(t *testing.T) {
			s := setupSmart(t)
			mutate(s)
			if s.claim("host", "arm64") != nil || len(s.labels) > 0 || s.c.Active() != 0 {
				t.Fatal("invalid routing request created work")
			}
			s.c.pollSmart(context.Background(), 0)
			if len(s.signals) > 0 {
				t.Fatal("acknowledged rejected route")
			}
		})
	}
}

func TestSmartDefaultPushAllowedWithoutPROptIn(t *testing.T) {
	s := setupSmart(t)
	s.c.settings.TrustedBranches = false
	s.run.Event = "push"
	s.run.HeadBranch = "main"
	s.run.PullRequests = nil
	s.job.Name = "sparemill-route-v1-unit-1-120"
	if s.claim("host", "x64") == nil || s.permissionReads != 2 {
		t.Fatal("trusted default push was denied or not rechecked")
	}
}

func TestSmartLateRunnerAndBusyCleanup(t *testing.T) {
	ctx := context.Background()
	s := setupSmart(t)
	first := s.claim("host-a", "arm64")
	second := s.claim("host-b", "x64")
	if first == nil || second == nil {
		t.Fatal("no lease")
	}
	s.c.pollSmart(ctx, 0)
	s.online = true
	s.lateProbe = true
	s.c.pollSmart(ctx, 0)
	if !slices.Equal(s.signals, []string{"preparing"}) {
		t.Fatal("late signal", s.signals)
	}
	s.lateProbe = false
	// Keep leases alive through the scheduler's idle grace just as workers do.
	if err := s.c.Renew(ctx, "host-a", first.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.c.Renew(ctx, "host-b", second.ID); err != nil {
		t.Fatal(err)
	}
	s.now = s.job.StartedAt.Add(120*time.Second + smartIdleGrace)
	s.busy = true
	if err := s.c.expireIdle(ctx); err != nil || s.c.Active() != 2 {
		t.Fatal("busy job cut short", err)
	}
	s.busy = false
	if err := s.c.expireIdle(ctx); err != nil || s.c.Active() != 2 {
		t.Fatal("reaped already running VM", err)
	}
}

func TestSmartTimeoutRetiresUnusedAndAmbiguousAcknowledgement(t *testing.T) {
	ctx := context.Background()
	s := setupSmart(t)
	l := s.claim("host", "arm64")
	if l == nil {
		t.Fatal("no lease")
	}
	s.online = true
	s.failSignal = true
	s.c.pollSmart(ctx, 0)
	s.restart()
	s.c.pollSmart(ctx, 0)
	if !slices.Equal(s.signals, []string{"preparing", s.labels[0]}) {
		t.Fatal("duplicate uncertain status", s.signals)
	}
	s.now = s.now.Add(110 * time.Second)
	if err := s.c.Renew(ctx, "host", l.ID); err != nil {
		t.Fatal(err)
	}
	s.now = s.job.StartedAt.Add(120 * time.Second)
	if s.claim("second", "x64") != nil {
		t.Fatal("unexpected lease after deadline")
	}
	s.now = s.now.Add(smartIdleGrace)
	if err := s.c.expireIdle(ctx); err != nil || s.c.Active() != 0 {
		t.Fatal("late idle runner left alive", err)
	}
	if err := s.c.reap(ctx); err != nil || s.deleted != 1 {
		t.Fatal("late registration not removed", err)
	}
}

func TestSmartRequirePendingGateAndConfirmedIdle(t *testing.T) {
	s := setupSmart(t)
	if s.claim("host", "arm64") == nil {
		t.Fatal("no lease")
	}
	s.online = true
	s.missingBusy = true
	s.c.pollSmart(context.Background(), 0)
	s.missingBusy = false
	s.job.Status = "completed"
	s.c.pollSmart(context.Background(), 0)
	if !slices.Equal(s.signals, []string{"preparing"}) {
		t.Fatal("advertised after gate closed or with missing busy", s.signals)
	}
	if _, _, local := queueLabels(s.labels); local {
		t.Fatal("one-shot labels must never create pool demand or retries")
	}
}

func TestSmartAppIsolationAndRotation(t *testing.T) {
	s := setupSmart(t)
	c := s.c
	ctx := context.Background()
	if err := c.CheckSmartFallback(ctx); err != nil {
		t.Fatal("PAT unexpectedly required a separate token")
	}
	c.settings.AuthMode = "app"
	if err := c.CheckSmartFallback(ctx); !errors.Is(err, errStatusAccess) {
		t.Fatal("missing App credentials fell back to PAT")
	}
	c.api.app = &githubapp.Source{}
	status, branch, err := c.smartAPIs()
	if err != nil || status == branch || status.app == branch.app || status.app == c.api.app || branch.app == c.api.app {
		t.Fatal("smart scopes are not isolated")
	}
	// Validate each missing permission and the change of signing identity
	// without needing a real GitHub installation.
	status.app = &testInstallation{err: githubapp.ErrAccessDenied}
	branch.app = &testInstallation{err: githubapp.ErrAccessDenied}
	if err := c.CheckSmartFallback(ctx); !errors.Is(err, errStatusAccess) {
		t.Fatal("failed status scope check")
	}
	status.app = &testInstallation{}
	if err := c.CheckSmartFallback(ctx); err == nil || err.Error() != missingBranchAccess {
		t.Fatal("failed branch scope check")
	}
	branch.app = &testInstallation{}
	if err := c.CheckSmartFallback(ctx); err != nil {
		t.Fatal(err)
	}
	c.api.app = &githubapp.Source{}
	status2, branch2, err := c.smartAPIs()
	if err != nil || status2 == status || branch2 == branch {
		t.Fatal("reused old caches after key rotation")
	}
}

func TestSmartStatusWarningAndRecovery(t *testing.T) {
	for _, failure := range []string{"forbidden PAT", "ambiguous response"} {
		t.Run(failure, func(t *testing.T) {
			ctx := context.Background()
			s := setupSmart(t)
			s.forbidSignal = failure == "forbidden PAT"
			s.failSignal = !s.forbidSignal
			s.online = true
			if s.claim("host-a", "arm64") == nil {
				t.Fatal("no initial lease")
			}
			s.c.queue.PolicyWarning = "existing warning"
			check := func(want string) {
				t.Helper()
				snapshot, err := s.c.Queue(ctx)
				if err != nil || snapshot.PolicyWarning != want {
					t.Fatalf("unexpected warning %q or scheduling error %v", snapshot.PolicyWarning, err)
				}
			}
			s.c.pollSmart(ctx, 0)
			check("existing warning " + smartSignalWarning)
			s.failSignal, s.forbidSignal = false, false
			s.c.pollSmart(ctx, 0)
			check("existing warning " + smartSignalWarning)
			if !slices.Equal(s.signals, []string{"preparing", s.labels[0]}) {
				t.Fatal("failed POST replayed", s.signals)
			}
			if s.claim("host-b", "x64") == nil {
				t.Fatal("advisory blocked scheduling")
			}
			s.c.pollSmart(ctx, 0)
			check("existing warning")
			if !slices.Equal(s.signals, []string{"preparing", s.labels[0], s.labels[1]}) {
				t.Fatal("successful recovery replayed a consumed signal", s.signals)
			}
		})
	}
}

func TestSmartRerunsDoNotReserveUnusedVMs(t *testing.T) {
	s := setupSmart(t)
	s.job.Attempt = 2
	if s.c.matchSmartRoute(s.run, s.job, AutoArch) != nil {
		t.Fatal("caller uses hosted for reruns")
	}
}
