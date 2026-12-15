package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type fixture struct {
	t              *testing.T
	dir            string
	now            time.Time
	private        bool
	busy           bool
	includeTrusted bool
	registrations  int64
	lastName       string
	deleted        int
	failResponse   bool
	jobsQueries    int
}

func newFixture(t *testing.T) (*fixture, *Coordinator) {
	t.Helper()
	f := &fixture{t: t, dir: t.TempDir(), now: time.Now(), private: true, includeTrusted: true}
	return f, f.open()
}
func (f *fixture) open() *Coordinator {
	f.t.Helper()
	c, err := New(Settings{Repository: "owner/repo", GitHubToken: "controller-secret", CPUs: 2, MemoryMiB: 3072}, f.dir)
	if err != nil {
		f.t.Fatal(err)
	}
	c.api.client.Transport = transport(f.reply)
	c.clock = func() time.Time { return f.now }
	return c
}
func (f *fixture) reply(r *http.Request) (*http.Response, error) {
	if r.Header.Get("Authorization") != "Bearer controller-secret" {
		f.t.Fatal("wrong API identity")
	}
	var v any
	code := 200
	switch path := strings.TrimPrefix(r.URL.Path, "/repos/owner/repo"); path {
	case "":
		visibility := "private"
		if !f.private {
			visibility = "public"
		}
		v = map[string]any{"private": f.private, "visibility": visibility, "full_name": "owner/repo", "default_branch": "main"}
	case "/actions/runs":
		runs := []map[string]any{}
		if r.URL.Query().Get("status") == "in_progress" {
			for i, caseDef := range []struct{ event, branch, repo string }{
				{"pull_request", "main", "owner/repo"}, {"workflow_dispatch", "main", "fork/repo"},
				{"push", "feature", "owner/repo"}, {"pull_request_target", "main", "owner/repo"},
				{"push", "main", "owner/repo"},
			} {
				if i == 4 && !f.includeTrusted {
					continue
				}
				runs = append(runs, map[string]any{"id": i + 1, "head_branch": caseDef.branch, "event": caseDef.event, "head_repository": map[string]string{"full_name": caseDef.repo}})
			}
		}
		v = map[string]any{"workflow_runs": runs}
	case "/actions/runs/1/jobs", "/actions/runs/2/jobs", "/actions/runs/3/jobs", "/actions/runs/4/jobs":
		f.jobsQueries++
		v = map[string]any{"jobs": []githubWorkflowJob{}}
	case "/actions/runs/5/jobs":
		f.jobsQueries++
		jobs := []map[string]any{
			{"status": "queued", "labels": []string{"LOCAL-CI-ARM64"}},
			{"status": "queued", "labels": []string{"local-ci-arm64", "another-feature"}},
			{"status": "queued", "labels": []string{"self-hosted"}},
			{"status": "completed", "labels": []string{"local-ci-x64"}},
		}
		if f.busy {
			jobs = append(jobs, map[string]any{"status": "in_progress", "runner_id": 1})
		}
		v = map[string]any{"jobs": jobs}
	case "/actions/runners/generate-jitconfig":
		var input struct {
			Name   string
			Labels []string
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			f.t.Fatal(err)
		}
		if !slices.Equal(input.Labels, []string{"sparemill-arm64", "local-ci-arm64"}) || !strings.HasPrefix(input.Name, "local-ci-") {
			f.t.Fatalf("invalid registration: %+v", input)
		}
		f.registrations++
		f.lastName = input.Name
		if f.failResponse {
			return nil, errors.New("connection lost after registration")
		}
		code = 201
		v = map[string]any{"runner": map[string]any{"id": f.registrations}, "encoded_jit_config": "single-use-secret"}
	case "/actions/runners":
		v = map[string]any{"runners": []map[string]any{{"id": 999, "name": "someone-elses-runner"}, {"id": f.registrations, "name": f.lastName}}}
	case "/actions/runners/1":
		if r.Method == "GET" {
			v = map[string]bool{"busy": f.busy}
			break
		}
		if r.Method != "DELETE" {
			f.t.Fatalf("unexpected %s", r.Method)
		}
		f.deleted++
		code = 204
	default:
		f.t.Fatalf("unexpected GitHub request: %s", r.URL)
	}
	data, err := json.Marshal(v)
	if err != nil {
		f.t.Fatal(err)
	}
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(string(data))), Header: make(http.Header)}, nil
}

func TestDemandAndRestart(t *testing.T) {
	ctx := context.Background()
	f, c := newFixture(t)
	for _, offer := range []struct {
		cpu, mem int
		arch     string
	}{{1, 9999, "arm64"}, {8, 2048, "arm64"}, {8, 4000, "x64"}} {
		if lease, err := c.Claim(ctx, "device", offer.cpu, offer.mem, offer.arch); lease != nil || err != nil {
			t.Fatalf("offer %+v: %v %v", offer, lease, err)
		}
	}
	lease, err := c.Claim(ctx, "first", 4, 4096, "arm64")
	if err != nil || lease == nil || lease.CPUs != 2 || lease.MemoryMiB != 3072 || lease.RunnerSHA256 != runnerHashes["arm64"] {
		t.Fatalf("invalid first lease: %v", err)
	}
	if f.jobsQueries != 1 {
		t.Fatalf("shared scan cache queried jobs %d times", f.jobsQueries)
	}
	journal, err := os.ReadFile(c.file)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(journal), "secret") {
		t.Fatal("credential persisted to lease journal")
	}
	c = f.open()
	if next, err := c.Claim(ctx, "another", 8, 4096, "arm64"); next != nil || err != nil {
		t.Fatalf("booting capacity counted twice: %v", err)
	}
	f.busy = true
	f.now = f.now.Add(scanInterval + time.Second)
	if next, err := c.Claim(ctx, "another", 8, 4096, "arm64"); next == nil || err != nil {
		t.Fatalf("busy runner blocked queued work: %v", err)
	}
	if err := c.Renew(ctx, "another", lease.ID); !errors.Is(err, ErrLeaseInvalid) {
		t.Fatal("cross-device renewal allowed")
	}
	if err := c.Renew(ctx, "first", lease.ID); err != nil {
		t.Fatal(err)
	}
	if err := c.Finish(ctx, "another", lease.ID); !errors.Is(err, ErrLeaseInvalid) {
		t.Fatal("cross-device finish allowed")
	}
	if err := c.Finish(ctx, "first", lease.ID); err != nil {
		t.Fatal(err)
	}
	if err := c.reap(ctx); err != nil {
		t.Fatal(err)
	}
	if f.deleted != 1 || c.Active() != 1 {
		t.Fatalf("cleanup deleted %d runners, %d still active", f.deleted, c.Active())
	}
}

func TestExpiredUnacknowledgedCreation(t *testing.T) {
	ctx := context.Background()
	f, c := newFixture(t)
	f.failResponse = true
	if l, err := c.Claim(ctx, "worker", 4, 4096, "arm64"); err == nil || l != nil {
		t.Fatal("expected ambiguous POST")
	}
	c = f.open()
	if l, err := c.Claim(ctx, "worker", 4, 4096, "arm64"); l != nil || err != nil || f.registrations != 1 {
		t.Fatal("retried ambiguous creation")
	}
	f.now = f.now.Add(leaseTTL + time.Second)
	if err := c.reap(ctx); err != nil {
		t.Fatal(err)
	}
	if f.deleted != 1 || len(c.state.Reservations) != 0 {
		t.Fatal("abandoned registration was not reconciled")
	}
}

func TestTrustAndConcurrentClaims(t *testing.T) {
	ctx := context.Background()
	f, c := newFixture(t)
	f.includeTrusted = false
	if l, err := c.Claim(ctx, "worker", 4, 4096, "arm64"); l != nil || err != nil || f.jobsQueries != 0 {
		t.Fatal("untrusted workflow supplied demand")
	}
	f.includeTrusted = true
	f.now = f.now.Add(scanInterval + time.Second)
	var wg sync.WaitGroup
	for n := 0; n < 16; n++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			if _, err := c.Claim(ctx, fmt.Sprint(index), 4, 4096, "arm64"); err != nil {
				t.Error(err)
			}
		}(n)
	}
	wg.Wait()
	if f.registrations != 1 || c.Active() != 1 {
		t.Fatalf("registered %d runners for one job", f.registrations)
	}
	f.private = false
	f.now = f.now.Add(scanInterval + time.Second)
	for id, r := range c.state.Reservations {
		if err := c.Renew(ctx, r.Device, id); !errors.Is(err, ErrLeaseInvalid) {
			t.Fatalf("renewed a public repository lease: %v", err)
		}
	}
	if c.Active() != 0 {
		t.Fatal("old lease remained active")
	}
	if l, err := c.Claim(ctx, "new", 4, 4096, "arm64"); l != nil || !errors.Is(err, errNotPrivate) {
		t.Fatal("accepted public repository")
	}
}

func TestUnusedJITReleasedAfterBootWindow(t *testing.T) {
	for _, busy := range []bool{false, true} {
		t.Run(fmt.Sprint("busy=", busy), func(t *testing.T) {
			f, c := newFixture(t)
			ctx := context.Background()
			lease, err := c.Claim(ctx, "host", 4, 4000, "arm64")
			if err != nil || lease == nil {
				t.Fatalf("claim: %v", err)
			}
			f.busy = busy
			for elapsed := time.Duration(0); elapsed < idleStartupGrace; elapsed += time.Minute {
				f.now = f.now.Add(time.Minute)
				if err := c.Renew(ctx, "host", lease.ID); err != nil {
					t.Fatal(err)
				}
			}
			if err := c.expireIdle(ctx); err != nil {
				t.Fatal(err)
			}
			if busy != (c.Active() == 1) {
				t.Fatalf("busy=%t active=%d", busy, c.Active())
			}
		})
	}
}

func TestLeasePrivacyGrace(t *testing.T) {
	for _, status := range []int{429, 502} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			f, c := newFixture(t)
			ctx := context.Background()
			lease, err := c.Claim(ctx, "first", 4, 4096, "arm64")
			if err != nil || lease == nil {
				t.Fatalf("claim: %v", err)
			}
			denyCheck := func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == "/repos/owner/repo" {
					return queueReply(status, nil), nil
				}
				return f.reply(req)
			}
			c.api.client.Transport = transport(denyCheck)
			verified := f.now
			for elapsed := scanInterval; elapsed < leasePrivacyGrace; elapsed += 12 * time.Second {
				f.now = verified.Add(elapsed)
				if elapsed == scanInterval+60*time.Second {
					c = f.open()
					c.api.client.Transport = transport(denyCheck)
				}
				if err := c.Renew(ctx, "first", lease.ID); err != nil {
					t.Fatalf("authorized heartbeat at %v: %v", elapsed, err)
				}
			}
			if newLease, _ := c.Claim(ctx, "second", 4, 4096, "arm64"); newLease != nil || f.registrations != 1 {
				t.Fatal("issued a credential during a repository outage")
			}
			f.now = verified.Add(leasePrivacyGrace)
			if err := c.Renew(ctx, "first", lease.ID); !errors.Is(err, ErrLeaseInvalid) || c.Active() != 0 {
				t.Fatalf("grace outlived positive verification: %v", err)
			}
		})
	}
}

func TestRepositoryAccessRevocationDuringLeasePrivacyGrace(t *testing.T) {
	for _, status := range []int{401, 403, 404} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			f, c := newFixture(t)
			lease, err := c.Claim(context.Background(), "first", 4, 4096, "arm64")
			if err != nil || lease == nil {
				t.Fatalf("claim: %v", err)
			}
			response := 503
			c.api.client.Transport = transport(func(req *http.Request) (*http.Response, error) {
				return queueReply(response, nil), nil
			})
			f.now = f.now.Add(scanInterval)
			if err := c.Renew(context.Background(), "first", lease.ID); err != nil {
				t.Fatal(err)
			}
			response = status
			f.now = f.now.Add(scanInterval)
			if err := c.Renew(context.Background(), "first", lease.ID); !errors.Is(err, ErrLeaseInvalid) || c.Active() != 0 {
				t.Fatalf("revoked access kept lease active: %v", err)
			}
			if c = f.open(); c.Active() != 0 {
				t.Fatal("restart reopened revoked lease")
			}
		})
	}
}

func TestExistingLeaseJournalGetsConservativePrivacyDeadline(t *testing.T) {
	f, c := newFixture(t)
	lease, err := c.Claim(context.Background(), "first", 4, 4096, "arm64")
	if err != nil || lease == nil {
		t.Fatalf("claim: %v", err)
	}
	err = c.update(func(rs map[string]reservation) {
		r := rs[lease.ID]
		r.VerifiedAt = time.Time{} // earlier versions did not write this field
		rs[lease.ID] = r
	})
	if err != nil {
		t.Fatal(err)
	}
	c = f.open()
	oldest := f.now.Add(-scanInterval)
	if !c.state.Reservations[lease.ID].VerifiedAt.Equal(oldest) {
		t.Fatal("legacy deadline was not anchored to the preceding lease")
	}
	c.api.client.Transport = transport(func(*http.Request) (*http.Response, error) { return queueReply(502, nil), nil })
	if err := c.Renew(context.Background(), "first", lease.ID); err != nil {
		t.Fatal(err)
	}
	c = f.open()
	if !c.state.Reservations[lease.ID].VerifiedAt.Equal(oldest) {
		t.Fatal("restart extended the legacy deadline")
	}
}
