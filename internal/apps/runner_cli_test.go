package apps

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/worker"
)

func runnerCommand(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func runnerResult(t *testing.T, w *httptest.ResponseRecorder) runnerSnapshot {
	t.Helper()
	var status runnerSnapshot
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &status) != nil || status.State == "" {
		t.Fatalf("unexpected runner response: %d %s", w.Code, w.Body)
	}
	return status
}

func TestRunnerCommandPairRetryAndSharedSettings(t *testing.T) {
	const token = "sensitive-device-bearer"
	const invitation = "single-use-invitation"
	var pairCount atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/pair":
			var p protocol.PairRequest
			if json.NewDecoder(r.Body).Decode(&p) != nil || p.Name != "Design Mac" || p.Code != invitation || pairCount.Add(1) != 1 {
				http.Error(w, "bad invitation", http.StatusForbidden)
				return
			}
			_ = json.NewEncoder(w).Encode(protocol.Credential{Token: token})
		case "/v1/heartbeat":
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected outbound request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)
	dir := t.TempDir()
	// Deterministically simulate an unavailable hypervisor, even on machines
	// with Multipass installed. Pairing and configuration require no probes.
	probes := filepath.Join(dir, "multipass-probes")
	t.Setenv("MULTIPASS_TEST_LOG", probes)
	if err := os.WriteFile(filepath.Join(dir, "multipass"), []byte("#!/bin/sh\necho probe >> \"$MULTIPASS_TEST_LOG\"\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	h, stop, err := Runner(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	if s := runnerResult(t, runnerCommand(h, "GET", "/cli/status", "")); s.Paired || s.State != "paused" {
		t.Fatalf("unexpected new device state: %+v", s)
	}
	body := fmt.Sprintf(`{"url":%q,"name":"Design Mac","code":%q}`, api.URL, invitation)
	for range 2 {
		w := runnerCommand(h, "POST", "/cli/pair", body)
		s := runnerResult(t, w)
		if !s.Paired || s.State != "paused" || s.Name != "Design Mac" || s.CoordinatorURL != api.URL {
			t.Fatalf("unexpected paired status: %+v", s)
		}
		if strings.Contains(w.Body.String(), token) || strings.Contains(w.Body.String(), invitation) {
			t.Fatal("pairing response contains credentials")
		}
	}
	content, err := os.ReadFile(filepath.Join(dir, "runner.json"))
	if err != nil || strings.Contains(string(content), invitation) || pairCount.Load() != 1 {
		t.Fatal("a retry consumed a second invitation or persisted its cleartext")
	}
	s := runnerResult(t, runnerCommand(h, "POST", "/cli/reserve", `{"cpu":1,"memory_mib":512}`))
	if s.State != "paused" || !s.CapacityKnown || s.ReserveCPU != 1 || s.ReserveMemoryMiB != 512 || s.ShareableCPU != s.TotalCPU-1 || s.ShareableMemoryMiB > s.AvailableMemoryMiB {
		t.Fatalf("unexpected reservation: %+v", s)
	}
	page := runnerRequest(h, "GET", "/", nil).Body.String()
	if !strings.Contains(page, "Design Mac") || !strings.Contains(page, `value="0.5"`) {
		t.Fatal("panel did not show CLI settings")
	}
	form := url.Values{"cpus": {"0"}, "memoryGiB": {"0.25"}}
	if w := runnerRequest(h, "POST", "/settings", form); w.Code != http.StatusSeeOther {
		t.Fatalf("panel settings returned %d", w.Code)
	}
	s = runnerResult(t, runnerCommand(h, "GET", "/cli/status", ""))
	if s.ReserveCPU != 0 || s.ReserveMemoryMiB != 256 {
		t.Fatal("CLI did not show panel settings")
	}
	if _, err := os.Stat(probes); !os.IsNotExist(err) {
		t.Fatal("pairing or saving settings invoked Multipass")
	}
	w := runnerCommand(h, "POST", "/cli/start", "{}")
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "Multipass") {
		t.Fatalf("missing Multipass: %d %s", w.Code, w.Body)
	}
	if s := runnerResult(t, runnerCommand(h, "GET", "/cli/status", "")); s.State != "paused" || !s.Paired {
		t.Fatal("failed start changed sharing or pairing state")
	}
}

func TestRunnerCommandRejectsInvalidInput(t *testing.T) {
	a := &runnerApp{ctx: context.Background(), dir: t.TempDir(), prefs: runnerPrefs{Resources: worker.Resources{ReserveCPUs: 1, ReserveMemoryMiB: 512}}}
	for _, tc := range []struct {
		method, path, body string
		want               int
	}{
		{"POST", "/cli/reserve", `{"memory_mib":0}`, 400},
		{"POST", "/cli/reserve", `{"cpu":0,"memory_mib":-1}`, 400},
		{"POST", "/cli/reserve", `{"cpu":0.5,"memory_mib":512}`, 400},
		{"POST", "/cli/reserve", `null`, 400},
		{"POST", "/cli/reserve", `{"cpu":0,"memory_mib":512}{}`, 400},
		{"POST", "/cli/pause", `{"sensitive-test-input":true}`, 400},
		{"POST", "/cli/start", strings.Repeat("x", 16<<10+1), 400},
		{"GET", "/cli/start", "", 405},
		{"POST", "/cli/status", "", 405},
		{"POST", "/cli/typo", "", 404},
	} {
		w := runnerCommand(http.HandlerFunc(a.cli), tc.method, tc.path, tc.body)
		var problem struct{ Error string }
		if w.Code != tc.want || json.Unmarshal(w.Body.Bytes(), &problem) != nil || problem.Error == "" || strings.Contains(w.Body.String(), "sensitive-test-input") {
			t.Errorf("%s %s: %d %s", tc.method, tc.path, w.Code, w.Body)
		}
	}
	if a.prefs.ReserveCPUs != 1 || a.prefs.ReserveMemoryMiB != 512 || a.phase != "" {
		t.Fatal("invalid inputs changed settings or started sharing")
	}
}

func TestRunnerCommandRetriesAndPauseDuringWork(t *testing.T) {
	drain := make(chan struct{})
	a := &runnerApp{ctx: context.Background(), dir: t.TempDir(), phase: "share", drain: drain, status: worker.Status{State: "working"}}
	h := http.HandlerFunc(a.cli)

	for range 2 {
		s := runnerResult(t, runnerCommand(h, "POST", "/cli/start", ""))
		if s.State != "working" || a.drain != drain {
			t.Fatal("repeated start replaced the worker")
		}
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		w := runnerCommand(h, "POST", "/cli/pause", "{}")
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"state":"draining"`) {
			t.Errorf("CLI pause: %d %s", w.Code, w.Body)
		}
	}()
	go func() {
		defer wg.Done()
		w := runnerRequest(a.action(a.pause), "POST", "/pause", nil)
		if w.Code != http.StatusSeeOther {
			t.Errorf("panel pause returned %d", w.Code)
		}
	}()
	wg.Wait()
	for _, op := range []struct{ path, body string }{
		{"/cli/start", ""},
		{"/cli/pair", `{"url":"http://localhost","name":"new","code":"new"}`},
	} {
		if w := runnerCommand(h, "POST", op.path, op.body); w.Code != http.StatusBadRequest {
			t.Fatalf("%s was accepted while draining", op.path)
		}
	}
	select {
	case <-drain:
	default:
		t.Fatal("pause did not signal the active worker")
	}
	if a.ctx.Err() != nil || a.phase != "drain" || a.drain != drain {
		t.Fatal("pause cancelled or replaced current work")
	}
}

func TestRunnerCommandActivity(t *testing.T) {
	for _, tc := range []struct {
		phase, worker, state, activity string
	}{
		{"share", "connecting", "accepting", "connecting"},
		{"share", "waiting_for_capacity", "accepting", "waiting_for_capacity"},
		{"share", "waiting", "accepting", "waiting_for_job"},
		{"share", "working", "working", "working"},
		{"share", "error", "error", "error"},
		{"share", "cleanup", "cleaning", "cleaning"},
		{"drain", "working", "draining", "draining"},
		{"recover", "", "recovering", "recovering"},
		{"", "", "paused", "paused"},
	} {
		t.Run(tc.activity, func(t *testing.T) {
			a := &runnerApp{phase: tc.phase, status: worker.Status{State: tc.worker}}
			s := runnerResult(t, runnerCommand(http.HandlerFunc(a.cli), "GET", "/cli/status", ""))
			if s.State != tc.state || s.Activity != tc.activity {
				t.Errorf("got state=%s activity=%s", s.State, s.Activity)
			}
		})
	}
}

func TestScheduledResumeRespectsCancellationAndNewPair(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/pair" {
			t.Errorf("unexpected device request %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(protocol.Credential{Token: "new-team"})
	}))
	t.Cleanup(api.Close)
	for _, change := range []string{"cancel", "pair"} {
		t.Run(change, func(t *testing.T) {
			dir := t.TempDir()
			probe := filepath.Join(dir, "probed")
			t.Setenv("PROBE", probe)
			t.Setenv("PATH", dir)
			if err := os.WriteFile(filepath.Join(dir, "multipass"), []byte("#!/bin/sh\n: > \"$PROBE\"\nexit 1\n"), 0700); err != nil {
				t.Fatal(err)
			}
			ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
			overdue := time.Now().Add(-time.Hour)
			a := &runnerApp{ctx: ctx, dir: dir, pauseChanged: make(chan struct{}),
				prefs: runnerPrefs{Token: "old-team", CoordinatorURL: api.URL, ResumeAt: &overdue}}
			// A manual action owns the control lock as the timer wakes on an
			// overdue deadline. Let it finish before the timer can start a worker.
			a.actions.Lock()
			a.wg.Add(1)
			go a.resumeWhenDue()
			defer func() { stop(); a.wg.Wait() }()
			var err error
			if change == "pair" {
				err = a.pairDevice(ctx, api.URL, "Design Mac", "new-team-invite")
			} else {
				err = a.pauseSharing("", "")
			}
			a.actions.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			// Synchronize once the scheduler has completed its due check.
			select {
			case a.pauseChanged <- struct{}{}:
			case <-ctx.Done():
				t.Fatal("timer did not return to waiting")
			}
			a.mu.Lock()
			timer, phase := a.prefs.ResumeAt, a.phase
			a.mu.Unlock()
			if _, err := os.Stat(probe); !os.IsNotExist(err) || timer != nil || phase != "" {
				t.Fatal("the old timer tried to start sharing after the manual action")
			}
		})
	}
}
