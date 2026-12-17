package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
	"github.com/rx1223/sparemill/internal/worker"
)

// Two unrelated teams deliberately return the same lease ID. No credentials,
// lease prefixes or JIT responses may cross the wire to the other one.
type runnerTeamFixture struct {
	*httptest.Server
	pairs, claims, renewals, progress, finished, heartbeats atomic.Int32
	fail                                                    atomic.Bool
	token                                                   string
}

func newTeamFixture(t *testing.T, name string) *runnerTeamFixture {
	t.Helper()
	f := &runnerTeamFixture{token: "device-private-" + name}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/pair" {
			var req protocol.PairRequest
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.Code != "invitation-"+name || r.Header.Get("Authorization") != "" {
				t.Error("wrong invite or unexpected credentials")
			}
			f.pairs.Add(1)
			_ = json.NewEncoder(w).Encode(protocol.Credential{Token: f.token})
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+f.token {
			t.Error("wrong device token")
			w.WriteHeader(403)
			return
		}
		if f.fail.Load() {
			w.WriteHeader(503)
			return
		}
		switch r.URL.Path {
		case "/v1/heartbeat":
			f.heartbeats.Add(1)
		case "/v1/claim":
			var offer protocol.Offer
			if json.NewDecoder(r.Body).Decode(&offer) != nil || offer.CPUs != 2 || offer.MemoryMiB != 4096 {
				t.Error("host offer did not preserve the VM budget")
			}
			f.claims.Add(1)
			_ = json.NewEncoder(w).Encode(protocol.Lease{ID: "same-id", CPUs: 2, MemoryMiB: 4096, JITConfig: "private-jit-" + name})
			return
		case "/v1/renew", "/v1/finish":
			var input struct{ ID string }
			if json.NewDecoder(r.Body).Decode(&input) != nil || input.ID != "same-id" {
				t.Error("lease routed incorrectly")
			}
			if r.URL.Path == "/v1/finish" {
				f.finished.Add(1)
			} else {
				f.renewals.Add(1)
			}
		case "/v1/progress":
			var input protocol.Progress
			if json.NewDecoder(r.Body).Decode(&input) != nil || input.LeaseID != "same-id" {
				t.Error("progress routed incorrectly")
			}
			f.progress.Add(1)
		default:
			t.Error("unexpected device endpoint")
		}
		w.WriteHeader(204)
	}))
	t.Cleanup(f.Close)
	return f
}

func TestRunnerMultipleConnectionsShareOneSlotAndDrain(t *testing.T) {
	a, b := newTeamFixture(t, "alpha"), newTeamFixture(t, "beta")
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if err := os.WriteFile(filepath.Join(dir, "multipass"), []byte("#!/bin/sh\necho '{\"list\":[]}'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	starts := atomic.Int32{}
	type session struct {
		client worker.Client
		cfg    worker.Config
	}
	started := make(chan session, 1)
	host := runnerHost{
		run: func(ctx context.Context, cfg worker.Config, client worker.Client, report func(worker.Status)) error {
			starts.Add(1)
			report(worker.Status{State: "waiting"})
			started <- session{client, cfg}
			select {
			case <-ctx.Done():
			case <-cfg.Drain:
			}
			return nil
		},
		recover: worker.Recover,
	}
	h, stop, err := newRunner(context.Background(), dir, host)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	panel := h.(*runnerPanel)
	ctx := context.Background()
	call := func(command string, fields map[string]string) runnerSnapshot {
		t.Helper()
		if _, err := panel.DesktopAction(ctx, command, fields, "en"); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
		return panel.app.snapshot()
	}
	s := call("pair", map[string]string{"add": "true", "code": a.URL + " invitation-alpha", "share": "start", "name": "Test A"})
	if len(s.Connections) != 1 {
		t.Fatal("expected first pairing")
	}
	var hostSession session
	select {
	case hostSession = <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("worker was not started")
	}
	idA := s.Connections[0].ID
	for range 2 {
		s = call("pair", map[string]string{"add": "true", "code": b.URL + " invitation-beta", "name": "Test B"})
	}
	if len(s.Connections) != 2 || s.CoordinatorURL != a.URL || starts.Load() != 1 || b.pairs.Load() != 1 {
		t.Fatal("new team replaced the worker, primary or a pairing")
	}
	idB := s.Connections[1].ID
	readyBy := time.Now().Add(4 * time.Second)
	for a.heartbeats.Load() == 0 || b.heartbeats.Load() == 0 {
		if time.Now().After(readyBy) {
			t.Fatal("a team did not receive its heartbeat")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if w := runnerCommand(h, "POST", "/cli/pair", fmt.Sprintf(`{"url":%q,"name":"Other","code":"invitation-beta","add":true}`, b.URL+"/")); w.Code != 400 || b.pairs.Load() != 1 {
		t.Fatal("duplicate endpoint consumed an invitation")
	}
	s = call("reserve", map[string]string{"cpu": "1", "memory_mib": "512"})
	if res := hostSession.cfg.Resources(); res.ReserveCPUs != 1 || res.ReserveMemoryMiB != 512 {
		t.Fatal("worker missed global reserve update")
	}
	change := func(action, id string) runnerSnapshot {
		t.Helper()
		return runnerResult(t, runnerCommand(h, "POST", "/cli/connection", fmt.Sprintf(`{"id":%q,"action":%q}`, id, action)))
	}
	claim := func(expect string) *protocol.Lease {
		t.Helper()
		lease, err := hostSession.client.Claim(ctx, 2, 4096, "arm64")
		if err != nil || lease == nil || lease.JITConfig != "private-jit-"+expect {
			t.Fatalf("expected %s claim, got error %v", expect, err)
		}
		return lease
	}
	finish := func(l *protocol.Lease) {
		t.Helper()
		if err := hostSession.client.Renew(ctx, l.ID); err != nil {
			t.Fatal(err)
		}
		if err := hostSession.client.(interface {
			ReportProgress(context.Context, string, string) error
		}).ReportProgress(ctx, l.ID, protocol.VMDeleted); err != nil {
			t.Fatal(err)
		}
		if err := hostSession.client.Finish(ctx, l.ID); err != nil {
			t.Fatal(err)
		}
	}
	first := claim("alpha")
	if lease, err := hostSession.client.Claim(ctx, 2, 4096, "arm64"); err != nil || lease != nil || b.claims.Load() != 0 {
		t.Fatal("second job allocated while host busy")
	}
	finish(first)
	second := claim("beta")
	if first.ID == second.ID {
		t.Fatal("unrelated leases collided")
	}
	s = change("switch", idB)
	if s.CoordinatorURL != b.URL || !s.Connections[0].Busy {
		t.Fatal("switch failed")
	}
	s = change("pause", idB)
	if !s.Connections[0].Paused || !s.Connections[0].Busy {
		t.Fatal("pause interrupted active work")
	}
	finish(second)
	finish(claim("alpha"))
	s = change("pause", idA)
	if s.Activity != "waiting_for_connection" {
		t.Fatalf("paused teams reported availability: %s", s.Activity)
	}
	if l, e := hostSession.client.Claim(ctx, 2, 4096, "arm64"); e != nil || l != nil {
		t.Fatal("all teams paused yet work claimed")
	}
	change("resume", idA)
	change("resume", idB)
	change("switch", idB)
	b.fail.Store(true)
	finish(claim("alpha"))
	b.fail.Store(false)
	change("switch", idB)
	last := claim("beta")
	s = change("switch", idA)
	s = change("disconnect", idB)
	if len(s.Connections) != 2 || !s.Connections[1].Draining || !s.Connections[1].Busy {
		t.Fatal("active pairing dropped too early")
	}
	finish(last)
	s = panel.app.snapshot()
	if len(s.Connections) != 1 || s.CoordinatorURL != a.URL || s.State != "accepting" || starts.Load() != 1 {
		t.Fatal("other team did not continue after a graceful disconnect")
	}
	for _, f := range []*runnerTeamFixture{a, b} {
		if f.progress.Load() != f.claims.Load() || f.renewals.Load() != f.claims.Load() || f.finished.Load() != f.claims.Load() || f.heartbeats.Load() == 0 {
			t.Fatalf("routing mismatch: claim=%d progress=%d renew=%d finish=%d heartbeat=%d", f.claims.Load(), f.progress.Load(), f.renewals.Load(), f.finished.Load(), f.heartbeats.Load())
		}
	}
	if w := runnerRequest(h, "POST", "/connection", url.Values{"id": {idA}, "action": {"disconnect"}}); w.Code != 303 {
		t.Fatalf("panel disconnect failed: %d", w.Code)
	}
	s = panel.app.snapshot()
	if len(s.Connections) != 0 || s.Paired || s.ReserveCPU != 1 || s.ReserveMemoryMiB != 512 {
		t.Fatal("last disconnect lost reserve policy")
	}
	select {
	case <-hostSession.cfg.Drain:
	default:
		t.Fatal("last disconnect did not stop host")
	}
}

func TestRunnerConnectionMigrationAndCrashReceipt(t *testing.T) {
	a, b := newTeamFixture(t, "alpha"), newTeamFixture(t, "beta")
	dir := t.TempDir()
	path := filepath.Join(dir, "runner.json")
	prefs := runnerPrefs{Name: "Original name", CoordinatorURL: a.URL, Token: a.token, PairingDigest: invitationDigest("invitation-alpha"), Resources: worker.Resources{ReserveCPUs: 3, ReserveMemoryMiB: 3123, IdleOnly: true, OnlyOnAC: true}}
	if err := store.Save(path, prefs); err != nil {
		t.Fatal(err)
	}
	original, _ := os.ReadFile(path)
	var closeRunner func()
	launch := func() *runnerPanel {
		t.Helper()
		h, stop, err := newRunner(context.Background(), dir, runnerHost{recover: func(ctx context.Context, dir string, client worker.Client) error {
			// Retry the same receipt as Recover without taking the Mac's live host lock.
			return worker.RetryReceipt(ctx, client, dir)
		}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stop)
		closeRunner = stop
		p := h.(*runnerPanel)
		until := time.Now().Add(3 * time.Second)
		for p.app.snapshot().State != "paused" {
			if time.Now().After(until) {
				t.Fatal("recovery did not settle")
			}
			time.Sleep(time.Millisecond)
		}
		return p
	}
	p := launch()
	now, _ := os.ReadFile(path)
	if !bytes.Equal(original, now) {
		t.Fatal("migration rewrote legacy profile")
	}
	w := runnerCommand(p, "POST", "/cli/pair", fmt.Sprintf(`{"url":%q,"name":"Additional","code":"invitation-beta","add":true}`, b.URL))
	s := runnerResult(t, w)
	idA, idB := s.Connections[0].ID, s.Connections[1].ID
	for _, item := range []string{a.token, b.token, "invitation-beta", prefs.PairingDigest} {
		if strings.Contains(w.Body.String(), item) {
			t.Fatal("status leaked credentials")
		}
	}
	action := func(action, id string) {
		t.Helper()
		if _, err := p.DesktopAction(context.Background(), "connection", map[string]string{"id": id, "action": action}, "en"); err != nil {
			t.Fatal(err)
		}
	}
	action("pause", idA)
	action("switch", idB)
	if _, err := p.DesktopAction(context.Background(), "pair", map[string]string{"connection_id": idA, "code": a.URL + " invitation-alpha"}, "en"); err == nil || a.pairs.Load() != 0 {
		t.Fatal("stale repair applied to wrong primary")
	}
	// Simulate a fresh process after a crash, without writing to a live profile.
	closeRunner()
	if err := store.Save(filepath.Join(dir, "purged-vm.json"), "same-id"); err != nil {
		t.Fatal(err)
	}
	p = launch()
	s = p.app.snapshot()
	if s.CoordinatorURL != b.URL || len(s.Connections) != 2 || s.Connections[1].ID != idA || !s.Connections[1].Paused || !s.IdleOnly || !s.OnlyOnAC || s.ReserveCPU != 3 || s.ReserveMemoryMiB != 3123 {
		t.Fatal("lost selected team, pause state or local settings on restart")
	}
	if a.progress.Load() != 1 || b.progress.Load() != 0 {
		t.Fatal("legacy receipt went to the new primary")
	}
	action("switch", idA)
	action("disconnect", idB)
	if err := store.Load(path, &prefs); err != nil || prefs.Token != a.token || prefs.Name != "Original name" || prefs.PairingDigest != invitationDigest("invitation-alpha") {
		t.Fatal("original credential lost")
	}
	data, _ := os.ReadFile(path)
	if bytes.Contains(data, []byte(b.token)) {
		t.Fatal("disconnected credential remained on disk")
	}
}

func TestRunnerRepairPausedTeamDuringOtherTeamCleanup(t *testing.T) {
	first, second := newTeamFixture(t, "alpha"), newTeamFixture(t, "beta")
	a := &runnerApp{ctx: context.Background(), dir: t.TempDir(), phase: "share",
		status:       worker.Status{State: "cleanup", ActiveVMs: 1},
		activeLeases: map[string]string{"team/first/one": "first"},
		connection:   "connected", presence: map[string]runnerPresence{"second": {result: "access_denied"}}}
	primary := runnerTeam{ID: "first", Name: "Alpha Mac", Token: first.token, CoordinatorURL: first.URL}
	other := runnerTeam{ID: "second", Name: "Beta Mac", Token: "revoked", CoordinatorURL: second.URL, PairingDigest: invitationDigest("used")}
	a.prefs.setTeams([]runnerTeam{primary, other})
	a.prefs.ShareAtLogin = true
	panel := &runnerPanel{app: a}
	fields := map[string]string{"connection_id": other.ID, "repair_primary": "false", "url": second.URL, "code": "invitation-beta"}
	pair := func() error {
		_, err := panel.DesktopAction(a.ctx, "pair", fields, "en")
		return err
	}
	blocked := func() {
		t.Helper()
		if err := pair(); err == nil || second.pairs.Load() != 0 || first.pairs.Load() != 0 {
			t.Fatal("unsafe repair consumed an invitation or reported success")
		}
	}
	blocked() // Not paused.
	loginAction(t, panel, "connection", map[string]string{"action": "pause", "id": other.ID})
	a.activeLeases["team/second/two"] = other.ID
	blocked() // Paused but still working or cleaning up.
	delete(a.activeLeases, "team/second/two")
	fields["repair_primary"] = "true"
	blocked() // Selection changed since the form was opened.
	fields["repair_primary"] = "false"
	fields["url"] = first.URL
	blocked() // The address is already paired with another team.
	fields["url"] = second.URL
	fields["code"] = "used"
	if err := pair(); err == nil || !strings.Contains(err.Error(), "新邀请") || a.pairResult != "invitation_rejected" ||
		a.prefs.OtherTeams[0].Token != other.Token || second.pairs.Load() != 0 {
		t.Fatal("revoked secondary pairing accepted the previously consumed invitation", err)
	}
	fields["code"] = "invitation-beta"
	requireOK(t, pair())
	var saved runnerPrefs
	requireOK(t, store.Load(filepath.Join(a.dir, "runner.json"), &saved))
	teams := saved.teams()
	if len(teams) != 2 || teams[0] != primary || teams[1].ID == other.ID || teams[1].Name != other.Name ||
		teams[1].Token != second.token || !teams[1].Paused || !saved.ShareAtLogin || a.connection != "connected" ||
		a.activeFor(primary.ID) != 1 || a.phase != "share" || a.status.State != "cleanup" || second.pairs.Load() != 1 {
		t.Fatal("repair changed the primary, another job, or the target's pause policy")
	}
	if err := pair(); err == nil || second.pairs.Load() != 1 {
		t.Fatal("a stale repair form replaced the new pairing")
	}
	router := runnerRouter{app: a}
	if _, _, err := router.route("team/second/old"); err == nil {
		t.Fatal("the retired team's cleanup was routed to the new pairing")
	}
}

func TestRunnerRepairRevokedPrimaryRequiresNewInvitation(t *testing.T) {
	server := newTeamFixture(t, "new")
	a := &runnerApp{ctx: context.Background(), dir: t.TempDir(), connection: "access_denied",
		prefs: runnerPrefs{Name: "Mac", Token: "revoked", CoordinatorURL: server.URL, PairingDigest: invitationDigest("old")}}
	p := &runnerPanel{app: a}
	for _, fields := range []map[string]string{
		{"url": server.URL, "code": "old", "connection_id": legacyTeamID},
		{"url": server.URL, "code": "old", "add": "true"},
		{"url": server.URL, "code": "old", "name": "renamed"},
	} {
		_, err := p.DesktopAction(a.ctx, "pair", fields, "en")
		if err == nil || !strings.Contains(err.Error(), "新邀请") || a.prefs.Token != "revoked" ||
			a.pairResult != "invitation_rejected" || server.pairs.Load() != 0 {
			t.Fatal("revoked primary pairing was treated as a successful duplicate")
		}
	}
	loginAction(t, p, "pair", map[string]string{"url": server.URL, "code": "invitation-new", "connection_id": legacyTeamID})
	loginAction(t, p, "pair", map[string]string{"url": server.URL, "code": "invitation-new", "add": "true"})
	if server.pairs.Load() != 1 || a.connection != "" || a.prefs.Token != server.token || a.pairResult != "paired" {
		t.Fatal("new invitation did not restore normal idempotent pairing")
	}
}

func TestRunnerConnectionOfflineReceiptOnlyBlocksOwner(t *testing.T) {
	a, b := newTeamFixture(t, "alpha"), newTeamFixture(t, "beta")
	dir := t.TempDir()
	app := &runnerApp{dir: dir, ctx: context.Background(), phase: "share"}
	app.prefs.setTeams([]runnerTeam{{ID: "alpha", Token: a.token, CoordinatorURL: a.URL}, {ID: "beta", Token: b.token, CoordinatorURL: b.URL}})
	r := &runnerRouter{app: app}
	if err := store.Save(filepath.Join(dir, "purged-vm.json"), "team/alpha/same-id"); err != nil {
		t.Fatal(err)
	}
	a.fail.Store(true)
	if err := worker.RetryReceipt(app.ctx, r, dir); err != nil || worker.HasPendingReceipt(dir) || !worker.HasPendingReceipt(r.receiptDir("alpha")) {
		t.Fatal("failed to defer offline team's deletion evidence", err)
	}
	lease, err := r.Claim(app.ctx, 2, 4096, "arm64")
	if err != nil || lease == nil || lease.JITConfig != "private-jit-beta" {
		t.Fatal("offline receipt blocked another team")
	}
	a.fail.Store(false)
	app.updatePresence()
	if worker.HasPendingReceipt(r.receiptDir("alpha")) || a.progress.Load() != 1 || b.progress.Load() != 0 {
		t.Fatal("orphaned or misrouted receipt after reconnect")
	}
}

func TestRunnerConnectionsPauseWinsInflightClaim(t *testing.T) {
	for _, action := range []string{"pause", "disconnect", "repair"} {
		t.Run(action, func(t *testing.T) {
			started, respond := make(chan struct{}), make(chan struct{})
			var n atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/claim":
					close(started)
					<-respond
					_ = json.NewEncoder(w).Encode(protocol.Lease{ID: "late"})
				case "/v1/finish":
					n.Add(1)
					w.WriteHeader(204)
				default:
					t.Error("unexpected call on late lease")
				}
			}))
			defer server.Close()
			other := newTeamFixture(t, "other")
			app := &runnerApp{phase: "share", ctx: context.Background(), dir: t.TempDir()}
			app.prefs.setTeams([]runnerTeam{{ID: "late", Token: "test", CoordinatorURL: server.URL}, {ID: "next", Token: other.token, CoordinatorURL: other.URL}})
			router := &runnerRouter{app: app}
			result := make(chan *protocol.Lease, 1)
			go func() { l, _ := router.Claim(app.ctx, 2, 4096, "arm64"); result <- l }()
			<-started
			if l, e := router.Claim(app.ctx, 2, 4096, "arm64"); e != nil || l != nil {
				t.Error("concurrent claim acquired the same host slot")
			}
			p := &runnerPanel{app: app}
			var err error
			if action == "repair" {
				replacement := newTeamFixture(t, "replacement")
				_, err = p.DesktopAction(app.ctx, "connection", map[string]string{"id": "late", "action": "pause"}, "en")
				if err == nil {
					_, err = p.DesktopAction(app.ctx, "pair", map[string]string{
						"connection_id": "late", "repair_primary": "true", "name": "Mac",
						"url": replacement.URL, "code": "invitation-replacement",
					}, "en")
				}
				if app.prefs.Token != replacement.token || !app.prefs.Paused {
					t.Error("replacement changed admission policy or lost credentials")
				}
			} else {
				_, err = p.DesktopAction(app.ctx, "connection", map[string]string{"id": "late", "action": action}, "en")
			}
			close(respond)
			if err != nil || <-result != nil || n.Load() != 1 {
				t.Fatal("late registration was not retired")
			}
			if l, e := router.Claim(app.ctx, 2, 4096, "arm64"); e != nil || l == nil || l.JITConfig != "private-jit-other" {
				t.Fatal("next team did not receive idle slot")
			}
		})
	}
}

func TestRunnerConnectionsInterruptedDisconnectRecoversBeforeRemoval(t *testing.T) {
	a, b := newTeamFixture(t, "alpha"), newTeamFixture(t, "beta")
	dir := t.TempDir()
	var prefs runnerPrefs
	prefs.setTeams([]runnerTeam{{ID: "other", Token: b.token, CoordinatorURL: b.URL}, {ID: "owner", Token: a.token, CoordinatorURL: a.URL, Paused: true, Draining: true}})
	if err := store.Save(filepath.Join(dir, "runner.json"), prefs); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(filepath.Join(dir, "purged-vm.json"), "team/owner/same-id"); err != nil {
		t.Fatal(err)
	}
	var recovered atomic.Bool
	host := runnerHost{recover: func(ctx context.Context, dir string, client worker.Client) error {
		if !recovered.Load() {
			return fmt.Errorf("cleanup incomplete")
		}
		if err := worker.RetryReceipt(ctx, client, dir); err != nil {
			return err
		}
		return client.Finish(ctx, "team/owner/same-id")
	}}
	h, stop, err := newRunner(context.Background(), dir, host)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	p := h.(*runnerPanel)
	wait := func(state string) runnerSnapshot {
		t.Helper()
		until := time.Now().Add(4 * time.Second)
		for {
			s := p.app.snapshot()
			if s.State == state {
				return s
			}
			if time.Now().After(until) {
				t.Fatalf("timed out in %s", s.State)
			}
			time.Sleep(time.Millisecond)
		}
	}
	if s := wait("error"); len(s.Connections) != 2 || !s.Connections[1].Draining {
		t.Fatal("failed cleanup discarded the original pairing")
	}
	if _, err := p.DesktopAction(context.Background(), "connection", map[string]string{"id": "owner", "action": "disconnect"}, "en"); err == nil {
		t.Fatal("removed pairing before cleanup")
	}
	recovered.Store(true)
	if _, err := p.DesktopAction(context.Background(), "recover", nil, "en"); err != nil {
		t.Fatal(err)
	}
	s := wait("paused")
	if len(s.Connections) != 1 || s.CoordinatorURL != b.URL || a.progress.Load() != 1 || a.finished.Load() != 1 || b.progress.Load() != 0 || b.finished.Load() != 0 {
		t.Fatal("post-crash cleanup routed to wrong team or failed to disconnect")
	}
}

func TestRunnerConnectionSlowCoordinatorDoesNotStarveNextTeam(t *testing.T) {
	// Exhaust the first poll deterministically, without sleeping on a real
	// network timeout. The second poll must begin with the next team.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var slowCalls atomic.Int32
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slowCalls.Add(1)
		cancel()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer slow.Close()
	b := newTeamFixture(t, "beta")
	app := &runnerApp{phase: "share", ctx: context.Background(), dir: t.TempDir()}
	app.prefs.setTeams([]runnerTeam{{ID: "slow", Token: "test", CoordinatorURL: slow.URL}, {ID: "next", Token: b.token, CoordinatorURL: b.URL}})
	router := &runnerRouter{app: app}
	if l, _ := router.Claim(ctx, 2, 4096, "arm64"); l != nil {
		t.Fatal("expired sweep accepted work")
	}
	if lease, err := router.Claim(app.ctx, 2, 4096, "arm64"); err != nil || lease == nil || lease.JITConfig != "private-jit-beta" || slowCalls.Load() != 1 {
		t.Fatal("slow team starved later offers", err)
	}
}
