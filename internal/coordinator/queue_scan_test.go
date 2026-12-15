package coordinator

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func trustedTestRun(id int64) workflowRun {
	run := workflowRun{ID: id, Event: "push", HeadBranch: "main"}
	run.HeadRepository.FullName = "owner/repo"
	return run
}

func TestClaimResumesSlowScanAfterPollDisconnects(t *testing.T) {
	f, c := newFixture(t)
	started, release := make(chan struct{}), make(chan struct{})
	var pages []string
	c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/actions/runs"):
			if r.URL.Query().Get("status") == "queued" {
				return queueReply(200, map[string]any{"workflow_runs": []workflowRun{trustedTestRun(1), trustedTestRun(2), trustedTestRun(3)}}), nil
			}
			return queueReply(200, map[string]any{"workflow_runs": []workflowRun{}}), nil
		case strings.HasSuffix(r.URL.Path, "/jobs"):
			pages = append(pages, r.URL.Path)
			if strings.HasSuffix(r.URL.Path, "/3/jobs") {
				close(started)
				select {
				case <-r.Context().Done():
					return nil, r.Context().Err()
				case <-release:
				}
				return queueReply(503, nil), nil
			}
			return queueReply(200, map[string]any{"jobs": []githubWorkflowJob{{ID: int64(len(pages)), Status: "queued", Labels: []string{"sparemill-arm64"}}}}), nil
		default:
			return f.reply(r)
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := c.Claim(ctx, "first", 4, 4096, "arm64"); done <- err }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("slow REST page was not reached")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("disconnected claim: %v", err)
	}
	ctx2, stop := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer stop()
	if lease, err := c.Claim(ctx2, "another-poll", 4, 4096, "arm64"); !errors.Is(err, context.DeadlineExceeded) || lease != nil {
		t.Fatalf("poll deadline: lease=%v err=%v", lease, err)
	}
	close(release)
	// Two confirmed queued jobs must supply exactly two registrations, even
	// after repeated waits, a slow failing run and concurrent claiming devices.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := c.Claim(context.Background(), fmt.Sprint(i), 4, 4096, "arm64"); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	for i := 8; i < 12; i++ {
		if _, err := c.Claim(context.Background(), fmt.Sprint(i), 4, 4096, "arm64"); err != nil {
			t.Fatal(err)
		}
	}
	if f.registrations != 2 || len(pages) != 3 || c.Active() != 2 {
		t.Fatalf("registrations=%d active=%d job-page reads=%v", f.registrations, c.Active(), pages)
	}
	if !c.queue.Truncated || c.queue.PolicyWarning == "" {
		t.Fatalf("missing partial scan indication: %+v", c.queue)
	}
}

func TestPagedScanKeepsBusyOneJobRegistrationsAcrossBatches(t *testing.T) {
	f, c := newFixture(t)
	c.state.Reservations["active"] = reservation{Device: "occupied", Arch: "arm64", RunnerID: 81, Expires: f.now.Add(time.Hour)}
	read := map[int64]int{}
	c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/actions/runs"):
			var runs []workflowRun
			if r.URL.Query().Get("status") == "queued" {
				for i := int64(1); i <= 85; i++ {
					runs = append(runs, trustedTestRun(i))
				}
			}
			return queueReply(200, map[string]any{"workflow_runs": runs}), nil
		case strings.HasSuffix(r.URL.Path, "/jobs"):
			parts := strings.Split(r.URL.Path, "/")
			id, _ := strconv.ParseInt(parts[len(parts)-2], 10, 64)
			read[id]++
			var jobs []githubWorkflowJob
			switch id {
			case 1:
				jobs = []githubWorkflowJob{{ID: 81, Status: "in_progress", RunnerID: 81}}
			case 85:
				jobs = []githubWorkflowJob{{ID: 85, Status: "queued", Labels: []string{"sparemill-arm64"}}}
			}
			return queueReply(200, map[string]any{"jobs": jobs}), nil
		default:
			return f.reply(r)
		}
	})
	ctx := context.Background()
	if l, err := c.Claim(ctx, "available", 4, 4096, "arm64"); err != nil || l != nil || !c.queue.Truncated {
		t.Fatalf("first batch: lease=%v err=%v", l, err)
	}
	if l, err := c.Claim(ctx, "available", 4, 4096, "arm64"); err != nil || l == nil || f.registrations != 1 {
		t.Fatalf("second batch lost demand: lease=%v registrations=%d err=%v", l, f.registrations, err)
	}
	if l, err := c.Claim(ctx, "extra", 4, 4096, "arm64"); err != nil || l != nil {
		t.Fatalf("extra registration: %v %v", l, err)
	}
	if len(read) != 85 {
		t.Fatal("incomplete sweep", read)
	}
	for id, n := range read {
		if n != 1 {
			t.Errorf("run %d read %d times", id, n)
		}
	}
}

func TestLaterRunListErrorsRetainOnlyAuthorizedDemand(t *testing.T) {
	for _, code := range []int{503, 403, 429} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			f, c := newFixture(t)
			c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/actions/runs") {
					if r.URL.Query().Get("status") == "queued" {
						return queueReply(200, map[string]any{"workflow_runs": []workflowRun{trustedTestRun(5)}}), nil
					}
					return queueReply(code, nil), nil
				}
				return f.reply(r)
			})
			l, err := c.Claim(context.Background(), "device", 4, 4096, "arm64")
			if code == 503 {
				if l == nil || err != nil || !c.queue.Truncated {
					t.Fatal("lost verified work", l, err)
				}
			} else if err == nil || l != nil || f.registrations != 0 {
				t.Fatal("registered on authorization failure or backoff", l, err)
			}
		})
	}
}

func TestClaimDropsDemandWhenDefaultBranchChangesDuringScan(t *testing.T) {
	f, c := newFixture(t)
	repoReads := 0
	c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/repos/owner/repo" {
			repoReads++
			if repoReads > 1 {
				return queueReply(200, map[string]any{"private": true, "visibility": "private", "full_name": "owner/repo", "default_branch": "release"}), nil
			}
		}
		return f.reply(r)
	})
	lease, err := c.Claim(context.Background(), "available", 4, 4096, "arm64")
	if err != nil || lease != nil || f.registrations != 0 {
		t.Fatalf("registered from old default branch: lease=%v err=%v", lease, err)
	}
}
