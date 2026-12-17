package apps

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
	"github.com/rx1223/sparemill/internal/worker"
)

func TestConcurrentSettingsSurfaces(t *testing.T) {
	a := &runnerApp{ctx: context.Background(), dir: t.TempDir(), phase: "share", status: worker.Status{State: "working", RunningCount: 1, ActiveVMs: 1, RunnerStartedAt: time.Now()}}
	panel := &runnerPanel{app: a}
	cli := http.HandlerFunc(a.cli)
	if s := a.snapshot(); s.MaxRunners != 1 || s.LocalActivity.MaxRunners != 1 {
		t.Fatal("legacy default")
	}
	for _, n := range []int{-1, 0, protocol.MaxSlots + 1} {
		if w := runnerCommand(cli, "POST", "/cli/reserve", fmt.Sprintf(`{"cpu":0,"memory_mib":0,"max_runners":%d}`, n)); w.Code != 400 {
			t.Fatalf("invalid limit %d", n)
		}
	}
	s := runnerResult(t, runnerCommand(cli, "POST", "/cli/reserve", `{"cpu":0,"memory_mib":0,"max_runners":2}`))
	if s.MaxRunners != 2 || s.LocalActivity.MaxRunners != 2 || s.LocalActivity.RunningCount != 1 {
		t.Fatal("CLI changed running work")
	}
	if w := runnerRequest(a.action(a.settings), "POST", "/settings", url.Values{"cpus": {"0"}, "memoryGiB": {"0"}, "max_runners": {"3"}}); w.Code != 303 || a.currentResources().Limit() != 3 {
		t.Fatal("browser change")
	}
	for _, fields := range []map[string]string{{"cpu": "0", "memory_mib": "0", "max_runners": "4"}, {"cpu": "0", "memory_mib": "0"}} {
		if _, err := panel.DesktopAction(a.ctx, "reserve", fields, "en"); err != nil {
			t.Fatal(err)
		}
	}
	var p runnerPrefs
	requireOK(t, store.Load(filepath.Join(a.dir, "runner.json"), &p))
	if p.MaxRunners != 4 || panel.MenuState().LocalActivity.MaxRunners != 4 || a.currentResources().Limit() != 4 {
		t.Fatal("native changes or partial edits lost")
	}
	a.status = worker.Status{State: "working", ActiveVMs: 3, RunningCount: 2, AllocatedCPUs: 5, AllocatedMemoryMiB: 7100, RunnerStartedAt: time.Now().Add(-2 * time.Minute)}
	if got := panel.MenuState().LocalActivity; got.RunningCount != 2 || got.MaxRunners != 4 || got.AllocatedCPU != 5 || got.AllocatedMemoryMiB != 7100 || got.ElapsedSeconds < 120 {
		t.Fatalf("wrong host totals: %+v", got)
	}
	s = runnerResult(t, runnerCommand(cli, "POST", "/cli/reserve", `{"cpu":0,"memory_mib":0,"max_runners":1}`))
	if s.LocalActivity.RunningCount != 2 || s.MaxRunners != 1 || s.ShareableCPU != 0 || s.ShareableMemoryMiB != 0 {
		t.Fatal("lowering cap should allow current jobs to finish and withhold offers")
	}
}

func TestReadyVMHintDoesNotChangeLegacyClaimBody(t *testing.T) {
	requests := make(chan string, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var legacy struct {
			CPUs       int    `json:"cpus"`
			MemoryMiB  int    `json:"memory_mib"`
			Arch       string `json:"arch"`
			MaxRunners int    `json:"max_runners"`
			Docker     bool   `json:"docker"`
		}
		d := json.NewDecoder(r.Body)
		d.DisallowUnknownFields()
		if err := d.Decode(&legacy); err != nil || legacy.CPUs != 2 || legacy.MemoryMiB != 3072 || !legacy.Docker {
			t.Errorf("legacy claim body changed: %v", err)
		}
		requests <- r.Header.Get("X-SpareMill-Warm-Ready")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	a := &runnerApp{ctx: context.Background(), dir: t.TempDir(), phase: "share", drain: make(chan struct{})}
	a.prefs.setTeams([]runnerTeam{{ID: "alpha", CoordinatorURL: server.URL, Token: "test"}})
	router := &runnerRouter{app: a}
	for _, tc := range []struct {
		pool, ready int
		want        string
	}{{1, 0, ""}, {1, 1, "1"}, {0, 1, ""}} {
		a.prefs.WarmPool = tc.pool
		a.status.WarmReady = tc.ready
		if l, err := router.Claim(a.ctx, 2, 3072, "arm64"); err != nil || l != nil {
			t.Fatal(l, err)
		}
		select {
		case value := <-requests:
			if value != tc.want {
				t.Fatalf("warm hint %q, want %q", value, tc.want)
			}
		default:
			t.Fatal("claim missing")
		}
	}
}

func TestMultipleLeasesOnOneTeamDrainIndependently(t *testing.T) {
	var count atomic.Int32
	done := make(chan string, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/claim":
			var offer protocol.Offer
			if json.NewDecoder(r.Body).Decode(&offer) != nil || offer.MaxRunners != 2 || !offer.Docker {
				t.Error("invalid runner capabilities")
			}
			n := count.Add(1)
			fmt.Fprintf(w, `{"id":"lease%d","cpus":1,"memory_mib":1024}`, n)
		case "/v1/finish":
			var in struct{ ID string }
			if json.NewDecoder(r.Body).Decode(&in) != nil {
				t.Error("invalid finish")
			}
			done <- in.ID
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	}))
	defer server.Close()
	a := &runnerApp{ctx: context.Background(), dir: t.TempDir(), phase: "share", drain: make(chan struct{})}
	a.prefs.setTeams([]runnerTeam{{ID: "alpha", CoordinatorURL: server.URL, Token: "private-token"}})
	a.prefs.MaxRunners = 2
	router := &runnerRouter{app: a}
	first, err := router.Claim(a.ctx, 2, 2048, "arm64")
	requireOK(t, err)
	second, err := router.Claim(a.ctx, 1, 1024, "arm64")
	requireOK(t, err)
	if first == nil || second == nil || first.ID == second.ID || a.connectionViews()[0].ActiveLeases != 2 {
		t.Fatal("same-team jobs did not coexist")
	}
	if lease, err := router.Claim(a.ctx, 1, 1024, "arm64"); err != nil || lease != nil || count.Load() != 2 {
		t.Fatal("ignored host cap")
	}
	requireOK(t, a.connectionAction("alpha", "disconnect"))
	requireOK(t, router.Finish(a.ctx, second.ID))
	if <-done != "lease2" || len(a.connectionViews()) != 1 || !a.connectionViews()[0].Draining || a.connectionViews()[0].ActiveLeases != 1 {
		t.Fatal("early disconnect")
	}
	requireOK(t, router.Finish(a.ctx, first.ID))
	if <-done != "lease1" || len(a.connectionViews()) != 0 || a.phase != "drain" {
		t.Fatal("did not retire pairing")
	}
}

func TestConcurrentTeamsAndDuplicateClaim(t *testing.T) {
	first, second := newTeamFixture(t, "first"), newTeamFixture(t, "second")
	a := &runnerApp{ctx: context.Background(), dir: t.TempDir(), phase: "share"}
	a.prefs.setTeams([]runnerTeam{{ID: "first", CoordinatorURL: first.URL, Token: first.token}, {ID: "second", CoordinatorURL: second.URL, Token: second.token}})
	a.prefs.MaxRunners = 3
	r := &runnerRouter{app: a}
	l1, e := r.Claim(a.ctx, 2, 4096, "x64")
	requireOK(t, e)
	l2, e := r.Claim(a.ctx, 2, 4096, "x64")
	requireOK(t, e)
	if l1 == nil || l2 == nil || l1.ID == l2.ID || !a.connectionViews()[0].Busy || !a.connectionViews()[1].Busy {
		t.Fatal("missed rotation or mixed leases")
	}
	if l, e := r.Claim(a.ctx, 2, 4096, "x64"); l != nil || e == nil || first.finished.Load() != 0 {
		t.Fatal("reused or retired a running lease")
	}
	requireOK(t, a.connectionAction("first", "disconnect"))
	requireOK(t, r.Finish(a.ctx, l1.ID))
	if len(a.connectionViews()) != 1 || !a.connectionViews()[0].Busy || a.connectionViews()[0].ID != "second" {
		t.Fatal("wrong team removed")
	}
	requireOK(t, r.Finish(a.ctx, l2.ID))
}

func TestConcurrentPresenceWithholdsStaleAndPausedCapacity(t *testing.T) {
	samples := make(chan protocol.Heartbeat, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var h protocol.Heartbeat
		if r.URL.Path != "/v1/heartbeat" || json.NewDecoder(r.Body).Decode(&h) != nil {
			t.Error("invalid heartbeat")
		}
		samples <- h
		w.WriteHeader(204)
	}))
	defer srv.Close()
	a := &runnerApp{ctx: context.Background(), dir: t.TempDir(), phase: "share", activeLeases: map[string]string{"team/test/one": "test"}}
	a.prefs.setTeams([]runnerTeam{{ID: "test", CoordinatorURL: srv.URL, Token: "fixture"}})
	a.prefs.MaxRunners = 2
	a.status = worker.Status{State: "working", OfferState: "waiting", ActiveVMs: 1, RunningCount: 1, AllocatedCPUs: 1, AllocatedMemoryMiB: 512, RunnerStartedAt: time.Now()}
	a.updatePresence()
	h := <-samples
	if h.MaxRunners != 2 || !h.Docker {
		t.Fatal("missing capabilities")
	}
	if h.State == "available" {
		if !h.CapacityKnown || h.CPUs != a.snapshot().TotalCPU-1 || h.MemoryMiB > a.snapshot().TotalMemoryMiB-1536 {
			t.Fatal("oversubscribed the host")
		}
	} else if h.State != "busy" {
		t.Fatalf("unexpected state %s", h.State)
	}
	a.activeLeases["team/test/two"] = "test"
	a.updatePresence()
	if h = <-samples; h.State != "busy" || h.CPUs != 0 || h.MemoryMiB != 0 || h.CapacityKnown {
		t.Fatal("advertised stale slot")
	}
	delete(a.activeLeases, "team/test/two")
	a.status.OfferState = protocol.WaitingForPower
	a.updatePresence()
	if h = <-samples; h.State != protocol.WaitingForPower || h.CapacityKnown {
		t.Fatal("advertised on battery")
	}
	// A fresh smart sampler has no baseline yet. Even while the first
	// lease is live, it cannot advertise unverified CPU or memory.
	a.prefs.SmartSharing = true
	a.status.OfferState = "waiting"
	a.updatePresence()
	if h = <-samples; h.State != protocol.WaitingForLoad || h.Sharing == nil || h.Sharing.Reason != "sampling" || h.CapacityKnown || h.CPUs != 0 || h.MemoryMiB != 0 {
		t.Fatalf("no sampling hold: %+v", h)
	}
	if a.activeFor("test") != 1 || a.status.RunningCount != 1 {
		t.Fatal("load hold altered running work")
	}
	requireOK(t, a.connectionAction("test", "pause"))
	a.updatePresence()
	if h = <-samples; h.State != "draining" || h.CapacityKnown || h.Sharing != nil {
		t.Fatal("ignored paused team")
	}
}

func TestLoweringRunnerLimitDuringClaimRetiresOnlyNewLease(t *testing.T) {
	claimed := make(chan struct{})
	reply := make(chan struct{})
	var retired atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/claim":
			close(claimed)
			<-reply
			fmt.Fprint(w, `{"id":"late"}`)
		case "/v1/finish":
			var in struct{ ID string }
			if json.NewDecoder(r.Body).Decode(&in) != nil || in.ID != "late" {
				t.Error("wrong registration retired")
			}
			retired.Add(1)
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	a := &runnerApp{ctx: context.Background(), dir: t.TempDir(), phase: "share", activeLeases: map[string]string{"team/first/active": "first"}}
	a.prefs.setTeams([]runnerTeam{{ID: "first", CoordinatorURL: srv.URL, Token: "fixture"}})
	a.prefs.MaxRunners = 2
	result := make(chan *protocol.Lease, 1)
	go func() {
		l, _ := (&runnerRouter{app: a}).Claim(a.ctx, 1, 512, "arm64")
		result <- l
	}()
	select {
	case <-claimed:
	case <-time.After(4 * time.Second):
		close(reply)
		t.Fatal("claim did not start")
	}
	limit := 1
	err := a.reserve(0, 0, admissionEdits{MaxRunners: &limit})
	close(reply)
	requireOK(t, err)
	if <-result != nil || retired.Load() != 1 || a.activeFor("first") != 1 || a.activeLeases["team/first/active"] != "first" {
		t.Fatal("late registration was not retired independently")
	}
}
