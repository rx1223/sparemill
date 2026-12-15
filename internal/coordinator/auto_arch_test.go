package coordinator

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/protocol"
)

// Only GitHub is simulated. Return the registered labels as the fake JIT config
// so each lease can be checked against the exact pool GitHub would see.
func autoQueue(t *testing.T, labels ...string) (*Coordinator, *fixture, *atomic.Int64) {
	t.Helper()
	f, base := newFixture(t)
	settings := base.settings
	settings.DefaultArch = AutoArch
	c, err := New(settings, f.dir)
	if err != nil {
		t.Fatal(err)
	}
	c.clock = base.clock
	var jobs []githubWorkflowJob
	for i, label := range labels {
		jobs = append(jobs, githubWorkflowJob{ID: int64(i + 1), Status: "queued", Labels: []string{label}})
	}
	var registrations atomic.Int64
	c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/repos/owner/repo/actions/runs/5/jobs":
			return queueReply(200, map[string]any{"jobs": jobs}), nil
		case "/repos/owner/repo/actions/runners/generate-jitconfig":
			var in struct{ Labels []string }
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				return nil, err
			}
			return queueReply(201, map[string]any{"runner": map[string]int64{"id": registrations.Add(1)}, "encoded_jit_config": strings.Join(in.Labels, ",")}), nil
		default:
			return f.reply(r)
		}
	})
	return c, f, &registrations
}

func TestAutoArchitectureMixedDevices(t *testing.T) {
	ctx := context.Background()
	for _, order := range [][2]string{{"arm64", "x64"}, {"x64", "arm64"}} {
		t.Run(order[0]+"-first", func(t *testing.T) {
			c, f, count := autoQueue(t, "sparemill", "sparemill")
			reg, err := deviceapi.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(deviceapi.Handler(reg, pairedDeviceScheduler{c}, ErrLeaseInvalid))
			defer srv.Close()
			_, invites, err := reg.IssueInvitations(order[:], "", "", false)
			if err != nil {
				t.Fatal(err)
			}
			join, err := deviceapi.NewClient(srv.URL, "")
			if err != nil {
				t.Fatal(err)
			}
			for i, arch := range order {
				token, err := join.Pair(ctx, arch, invites[i].Code)
				if err != nil {
					t.Fatal(err)
				}
				device, err := deviceapi.NewClient(srv.URL, token)
				if err != nil {
					t.Fatal(err)
				}
				lease, err := device.Claim(ctx, 4, 8192, arch)
				if err != nil || lease == nil || lease.RunnerSHA256 != runnerHashes[arch] || lease.JITConfig != "sparemill" {
					t.Fatalf("%s did not get the right generic registration: %v", arch, err)
				}
				ev, ok := reg.Evidence(lease.ID)
				if !ok || ev.Arch != arch || ev.DeviceName != arch || ev.RunnerID != lease.RunnerID {
					t.Fatalf("wrong host for %s", arch)
				}
				if extra, err := device.Claim(ctx, 4, 8192, arch); err != nil || extra != nil {
					t.Fatalf("occupied slot took another job: %v", err)
				}
			}

			// Both JIT runners are still starting. A restart must debit their
			// shared generic queue even though their binaries are different.
			reopened, err := New(c.settings, f.dir)
			if err != nil {
				t.Fatal(err)
			}
			reopened.clock, reopened.api.client.Transport = c.clock, c.api.client.Transport
			if extra, err := reopened.Claim(ctx, "third", 4, 8192, order[0]); err != nil || extra != nil || count.Load() != 2 || reopened.Active() != 2 {
				t.Fatalf("restart duplicated or lost demand: registrations=%d active=%d err=%v", count.Load(), reopened.Active(), err)
			}
		})
	}
}

func TestAutoArchitecturePinsAndResources(t *testing.T) {
	ctx := context.Background()
	for _, arch := range []string{"arm64", "x64"} {
		other := "arm64"
		if arch == "arm64" {
			other = "x64"
		}
		pins := "sparemill-" + arch + ",local-ci-" + arch
		for _, label := range []string{"sparemill-" + arch, "local-ci-" + arch, "sparemill-" + arch + "-4cpu-8gib", "sparemill-4cpu-8gib"} {
			t.Run(arch+"/"+label, func(t *testing.T) {
				c, _, count := autoQueue(t, label)
				deny := func(host string, cpu, mem int) {
					t.Helper()
					if l, err := c.Claim(ctx, host, cpu, mem, host); err != nil || l != nil || count.Load() != 0 {
						t.Fatalf("ineligible %s registered for %s: %v", host, label, err)
					}
				}
				if label != "sparemill-4cpu-8gib" {
					deny(other, 8, 16384)
				}
				cpus, mem, want := 2, 3072, pins
				if strings.HasSuffix(label, "-4cpu-8gib") {
					cpus, mem, want = 4, 8192, label
					deny(arch, 3, 8192)
					deny(arch, 4, 8191)
				}
				l, err := c.Claim(ctx, arch, 8, 16384, arch)
				if err != nil || l == nil || l.CPUs != cpus || l.MemoryMiB != mem || l.RunnerSHA256 != runnerHashes[arch] || l.JITConfig != want {
					t.Fatalf("wrong lease for %s on %s: %v", label, arch, err)
				}
			})
		}
	}
}

func TestAutoArchitectureOneJobConcurrentClaims(t *testing.T) {
	c, _, count := autoQueue(t, "sparemill")
	type result struct {
		arch  string
		lease *protocol.Lease
		err   error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for _, arch := range []string{"arm64", "x64"} {
		go func() {
			<-start
			l, err := c.Claim(context.Background(), arch, 4, 8192, arch)
			results <- result{arch, l, err}
		}()
	}
	close(start)
	got := 0
	for range 2 {
		r := <-results
		if r.err != nil {
			t.Error(r.err)
		}
		if r.lease != nil {
			got++
			if r.lease.RunnerSHA256 != runnerHashes[r.arch] {
				t.Error("wrong runner binary")
			}
		}
	}
	// The losing device may have yielded to a concurrent claim. Even on
	// its next uncontended poll there must not be a second permit.
	for _, arch := range []string{"arm64", "x64"} {
		if l, err := c.Claim(context.Background(), "next-"+arch, 4, 8192, arch); err != nil || l != nil {
			t.Fatalf("duplicate %s permit: %v", arch, err)
		}
	}
	if got != 1 || c.Active() != 1 || count.Load() != 1 {
		t.Fatalf("one job: leases=%d active=%d registrations=%d", got, c.Active(), count.Load())
	}
}

func TestAutoArchitectureMixedQueue(t *testing.T) {
	ctx := context.Background()
	c, f, count := autoQueue(t, "sparemill-x64", "sparemill")
	// With x64 offline, only the unpinned job can make progress.
	arm, err := c.Claim(ctx, "arm", 4, 8192, "arm64")
	if err != nil || arm == nil || arm.JITConfig != "sparemill" {
		t.Fatalf("generic job blocked by x64-only demand: %v", err)
	}
	// A pending Auto registration must retain its original policy even if its
	// actual device architecture happens to match the requested new default.
	fixed := c.settings
	fixed.DefaultArch = "arm64"
	if _, err := New(fixed, f.dir); err == nil {
		t.Fatal("changed policy with an Auto registration outstanding")
	}
	if l, err := c.Claim(ctx, "second-arm", 8, 16384, "arm64"); err != nil || l != nil {
		t.Fatalf("second ARM host took pinned work: %v", err)
	}
	x64, err := c.Claim(ctx, "intel", 4, 8192, "x64")
	if err != nil || x64 == nil || x64.JITConfig != "sparemill-x64,local-ci-x64" || count.Load() != 2 {
		t.Fatalf("x64 registration missing when device returned: %v", err)
	}
}

func TestAutoArchitectureSimultaneousPinnedAndGenericJobs(t *testing.T) {
	// Both jobs have the same creation time. Even when x64 polls first,
	// both devices can be put to work in a single round.
	ctx := context.Background()
	c, f, count := autoQueue(t, "sparemill", "sparemill-x64")
	x64, err := c.Claim(ctx, "intel", 4, 8192, "x64")
	if err != nil || x64 == nil || x64.JITConfig != "sparemill-x64,local-ci-x64" {
		t.Fatalf("x64 device left its pinned job waiting: %v", err)
	}
	arm, err := c.Claim(ctx, "arm", 4, 8192, "arm64")
	if err != nil || arm == nil || arm.JITConfig != "sparemill" || count.Load() != 2 {
		t.Fatalf("ARM64 device could not take the flexible job: %v", err)
	}
	// A newer pinned request must not jump ahead of older generic work.
	generic := poolDemand{arch: AutoArch}
	pinned := poolDemand{arch: "x64", oldest: f.now}
	if !generic.precedes(&pinned) || pinned.precedes(&generic) {
		t.Fatal("pinned work bypassed an older generic job")
	}
}
