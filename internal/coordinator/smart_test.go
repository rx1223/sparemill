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

	"github.com/rx1223/sparemill/internal/deviceapi"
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
	permissionReads, triggerReads            int
	denyTriggerAfterScan                     bool
	changeLiveRun                            func(*retryRun)
	changeLiveJob                            func(*githubWorkflowJob)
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
		live := retryRun{workflowRun: s.run, Status: "in_progress", Attempt: s.job.Attempt}
		if s.changeLiveRun != nil {
			s.changeLiveRun(&live)
		}
		return queueReply(200, live), nil
	case fmt.Sprintf("/actions/jobs/%d", s.job.ID):
		job := s.job
		if s.changeLiveJob != nil {
			s.changeLiveJob(&job)
		}
		return queueReply(200, job), nil
	case "/collaborators/other/permission":
		s.triggerReads++
		permission := "write"
		if s.denyTriggerAfterScan && s.triggerReads > 1 {
			permission = "read"
		}
		return queueReply(200, map[string]any{"permission": permission, "user": s.run.TriggeringActor}), nil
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
		want := regexp.MustCompile(fmt.Sprintf(`^sparemill-jit-82-%d-%d-[0-9a-f]{16}$`, s.job.Attempt, s.job.ID))
		if len(reg.Labels) != 1 || !want.MatchString(reg.Labels[0]) || slices.Contains(s.labels, reg.Labels[0]) {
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
		if req.Method != "POST" || signal.Context != fmt.Sprintf("sparemill/route/82/%d/%d", s.job.Attempt, s.job.ID) || signal.State != "success" || (signal.Description != "preparing" && !slices.Contains(s.labels, signal.Description)) {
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

func (s *smartTest) rerun() {
	s.run.TriggeringActor = runActor{ID: 9, Login: "other", Type: "User"}
	s.job.ID, s.job.Attempt = 92, 2
	s.job.StartedAt = s.now
	s.job.Name = "route / sparemill-route-v2-unit-1-120"
}

func TestSmartFullRerunUsesFreshGrantAndLabel(t *testing.T) {
	s := setupSmart(t)
	ctx := context.Background()
	s.job.Name = "route / sparemill-route-v1-unit-1-120"
	s.online = true
	first := s.claim("host", "arm64")
	if first == nil {
		t.Fatal("missing first lease")
	}
	s.c.pollSmart(ctx, 0)
	if err := s.c.Finish(ctx, "host", first.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.c.reap(ctx); err != nil {
		t.Fatal(err)
	}

	// Retry before the first grant expires. The old grant stays consumed, but
	// the new routing job gets its own budget, statuses and one-shot label.
	s.now = s.now.Add(15 * time.Second)
	s.rerun()
	s.restart()
	if l := s.claim("host", "x64"); l == nil || l.ID == first.ID || s.permissionReads != 4 || s.triggerReads != 2 {
		t.Fatal("missing independent rerun or fresh permission checks")
	}
	s.c.pollSmart(ctx, 0)
	s.restart()
	if s.claim("other-host", "arm64") != nil || len(s.labels) != 2 ||
		!slices.Equal(s.signals, []string{"preparing", s.labels[0], "preparing", s.labels[1]}) {
		t.Fatal("reused, duplicated or missing rerun slots", s.signals)
	}
}

func TestSmartRerunRefusesUntrustedOrStaleRoute(t *testing.T) {
	for name, change := range map[string]func(*smartTest){
		"legacy marker":         func(s *smartTest) { s.job.Name = "route / sparemill-route-v1-unit-1-120" },
		"first attempt":         func(s *smartTest) { s.job.Attempt = 1 },
		"no attempt":            func(s *smartTest) { s.job.Attempt = 0 },
		"expired":               func(s *smartTest) { s.now = s.now.Add(121 * time.Second) },
		"missing trigger":       func(s *smartTest) { s.run.TriggeringActor = runActor{} },
		"bot":                   func(s *smartTest) { s.run.TriggeringActor.Type = "Bot" },
		"original lost access":  func(s *smartTest) { s.denyAfterScan = true },
		"trigger lost access":   func(s *smartTest) { s.denyTriggerAfterScan = true },
		"trigger changed":       func(s *smartTest) { s.changeLiveRun = func(r *retryRun) { r.TriggeringActor = r.Actor } },
		"old attempt":           func(s *smartTest) { s.changeLiveRun = func(r *retryRun) { r.Attempt++ } },
		"wrong job":             func(s *smartTest) { s.changeLiveJob = func(j *githubWorkflowJob) { j.ID-- } },
		"different job attempt": func(s *smartTest) { s.changeLiveJob = func(j *githubWorkflowJob) { j.Attempt++ } },
	} {
		t.Run(name, func(t *testing.T) {
			s := setupSmart(t)
			s.rerun()
			change(s)
			if s.claim("host", "arm64") != nil || len(s.labels) != 0 || s.c.Active() != 0 {
				t.Fatal("invalid rerun created a local lease")
			}
		})
	}
}

func TestSmartRerunSameActorRechecksOncePerPhase(t *testing.T) {
	s := setupSmart(t)
	s.rerun()
	s.job.Attempt = 3
	s.run.TriggeringActor = s.run.Actor
	if s.claim("host", "arm64") == nil || s.permissionReads != 2 {
		t.Fatal("expected exactly one permission lookup during scan and one at claim")
	}
}

func TestSmartShortGrantChecksReadyBeforePreparing(t *testing.T) {
	for _, mode := range []string{"ready", "offline", "restarted", "long grant nearly over"} {
		t.Run(mode, func(t *testing.T) {
			s := setupSmart(t)
			normal := mode == "long grant nearly over"
			if !normal {
				s.job.Name = "route / sparemill-route-v1-unit-2-15"
			}
			if s.claim("host", "arm64") == nil {
				t.Fatal("no lease")
			}
			if normal {
				s.now = s.now.Add(109 * time.Second)
			}
			if mode == "restarted" {
				s.restart()
			}
			var order []string
			s.c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/actions/runners/1") {
					order = append(order, "probe")
				} else if r.Method == http.MethodPost {
					order = append(order, "post")
				}
				return s.handle(r)
			})
			s.online = mode != "offline"
			s.c.pollSmart(context.Background(), 0)
			if len(order) == 0 || !normal && order[0] != "probe" {
				t.Fatalf("first short check blocked by advisory: %v", order)
			}
			want := []string{s.labels[0]}
			if !s.online || normal {
				want = append([]string{"preparing"}, want...)
			}
			s.online = true
			s.c.pollSmart(context.Background(), 0)
			s.c.pollSmart(context.Background(), 0)
			if !slices.Equal(want, s.signals) {
				t.Fatalf("signals %v, want %v", s.signals, want)
			}
		})
	}
}

func TestSmartShortGrantGuards(t *testing.T) {
	for _, mode := range []string{"busy", "unknown", "wrong label", "closed", "expired", "late", "backoff"} {
		t.Run(mode, func(t *testing.T) {
			s := setupSmart(t)
			s.job.Name = "route / sparemill-route-v1-unit-2-15"
			if s.claim("host", "arm64") == nil {
				t.Fatal("no lease")
			}
			s.online = true
			switch mode {
			case "busy":
				s.busy = true
			case "unknown":
				s.missingBusy = true
			case "wrong label":
				s.badLabel = true
			case "closed":
				s.job.Status = "completed"
			case "expired":
				s.now = s.now.Add(15 * time.Second)
			case "late":
				s.lateProbe = true
			case "backoff":
				s.c.api.retryAfter = time.Now().Add(time.Minute)
			}
			var requests int
			s.c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
				requests++
				return s.handle(r)
			})
			s.c.pollSmart(context.Background(), 0)
			if len(s.signals) != 0 || ((mode == "backoff" || mode == "expired") && requests > 0) {
				t.Fatal(mode, s.signals, requests)
			}
			if mode == "closed" {
				before := requests
				s.c.pollSmart(context.Background(), 0)
				if requests != before {
					t.Fatal("closed grant probed again")
				}
			}
		})
	}
}

func TestSmartShortExtraTicksRequireFreshHandoff(t *testing.T) {
	for _, short := range []bool{true, false} {
		s := setupSmart(t)
		if short {
			s.job.Name = "route / sparemill-route-v1-unit-2-15"
		}
		l := s.claim("host", "arm64")
		if l == nil {
			t.Fatal("no lease")
		}
		reads := 0
		s.c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Path, "/actions/runners/1") {
				reads++
			}
			return s.handle(r)
		})
		receipt := deviceapi.LeaseEvidence{LeaseID: l.ID, DeviceID: "host", RunnerID: l.RunnerID,
			ClaimedAt: s.now, RunnerStartingAt: s.now.Add(time.Second)}
		poll := func(ev deviceapi.LeaseEvidence) {
			s.c.pollRecentStarts(context.Background(), func(id string) (deviceapi.LeaseEvidence, bool) {
				return ev, id == l.ID
			}, true)
		}
		s.now = receipt.RunnerStartingAt.Add(time.Second)
		mismatch := receipt
		mismatch.RunnerID++
		poll(mismatch)
		mismatch = receipt
		mismatch.RunnerInterruptedAt = s.now
		poll(mismatch)
		if reads != 0 {
			t.Fatal("unverified handoff was accelerated")
		}
		for age := 0; age < 9; age++ {
			s.now = receipt.RunnerStartingAt.Add(time.Duration(age) * time.Second)
			poll(receipt)
		}
		if short && (reads != 3 || !slices.Equal(s.signals, []string{"preparing"})) || !short && reads != 0 {
			t.Fatal(short, reads, s.signals)
		}
	}
}

func TestSmartFastProbeNeedsFreshMatchingEvidenceAndGitHub(t *testing.T) {
	s := setupSmart(t)
	l := s.claim("host", "arm64")
	if l == nil {
		t.Fatal("missing lease")
	}
	s.online = true
	e := deviceapi.LeaseEvidence{LeaseID: l.ID, RunnerID: l.RunnerID, DeviceID: "host", ClaimedAt: s.now.Add(-4 * time.Second), RunnerStartingAt: s.now.Add(-3 * time.Second)}
	probe := func(ev deviceapi.LeaseEvidence) {
		s.c.pollRecentStarts(context.Background(), func(id string) (deviceapi.LeaseEvidence, bool) { return ev, id == l.ID }, false)
	}
	for _, mutate := range []func(*deviceapi.LeaseEvidence){
		func(v *deviceapi.LeaseEvidence) { v.RunnerID++ },
		func(v *deviceapi.LeaseEvidence) { v.DeviceID = "other" },
		func(v *deviceapi.LeaseEvidence) { v.ClaimedAt = s.now.Add(-time.Minute) },
		func(v *deviceapi.LeaseEvidence) { v.VMDeletedAt = s.now },
		func(v *deviceapi.LeaseEvidence) { v.RunnerStartingAt = s.now },
		func(v *deviceapi.LeaseEvidence) {
			v.RunnerStartingAt = s.now.Add(-9 * time.Second)
			v.ClaimedAt = v.RunnerStartingAt
		},
	} {
		invalid := e
		mutate(&invalid)
		probe(invalid)
	}
	if len(s.signals) != 0 {
		t.Fatal("unrelated traffic accelerated", s.signals)
	}
	s.online = false
	probe(e)
	if !slices.Equal(s.signals, []string{"preparing"}) {
		t.Fatal("local evidence alone published readiness")
	}
	s.online = true
	probe(e)
	s.c.pollSmart(context.Background(), 0)
	if !slices.Equal(s.signals, []string{"preparing", s.labels[0]}) {
		t.Fatal("duplicate or missing signal", s.signals)
	}
}
