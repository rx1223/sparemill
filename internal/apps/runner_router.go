package apps

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/worker"
)

// A session has one worker, one host-wide VM lock and one resource policy.
// Claim never races two JIT registrations against each other. Rotate the
// first offer after acceptance, irrespective of the currently displayed team.
type runnerRouter struct{ app *runnerApp }

func (a *runnerApp) acceptsClaimsLocked() bool {
	return a.phase == "share" && !a.closed && !a.updating
}

func (r *runnerRouter) Claim(ctx context.Context, cpu, memory int, arch string) (*protocol.Lease, error) {
	a := r.app
	a.mu.Lock()
	limit := a.prefs.Resources.Limit()
	if a.claiming || len(a.activeLeases) >= limit || !a.acceptsClaimsLocked() {
		a.mu.Unlock()
		return nil, nil
	}
	a.claiming = true
	switchVersion := a.switchVersion
	teams := a.prefs.teams()
	first := slices.IndexFunc(teams, func(t runnerTeam) bool { return t.ID == a.nextTeam })
	if first > 0 {
		teams = append(teams[first:], teams[:first]...)
	}
	// Even an empty or timed-out sweep rotates. Several slow /claim endpoints
	// may otherwise consume every 45-second deadline before later teams run.
	if len(teams) > 1 {
		a.nextTeam = teams[1].ID
	}
	a.mu.Unlock()
	defer func() { a.mu.Lock(); a.claiming = false; a.mu.Unlock() }()

	var failure error
	answered := false
	for i, t := range teams {
		a.mu.Lock()
		current, ok := a.prefs.team(t.ID)
		resources, status := a.prefs.Resources, a.status
		ready := ok && !current.Paused && !current.Draining && a.acceptsClaimsLocked()
		offline := a.presence[t.ID].result == "unreachable"
		a.mu.Unlock()
		if !ready || ctx.Err() != nil || worker.HasPendingReceipt(r.receiptDir(t.ID)) {
			continue
		}
		// Heartbeats probe unavailable teams independently every 12 seconds.
		if offline && len(teams) > 1 {
			failure = errors.New("暂时无法连接管理端")
			continue
		}
		// A slow previous team can span several new host samples. Never
		// enlarge the original offer or send a stale one to another team.
		if resources.SmartSharing {
			logical, total, available, err := worker.Capacity()
			if err != nil {
				return nil, err
			}
			plan := a.load.Plan(logical, total, available, resources, status.ForClaim())
			cpu, memory = min(cpu, plan.CPUs), min(memory, plan.MemoryMiB)
			if cpu < 1 || memory < 512 {
				return nil, nil
			}
		}
		client, err := deviceapi.NewClient(t.CoordinatorURL, t.Token)
		if err != nil {
			return nil, err
		}
		request := ctx
		cancel := func() {}
		if i+1 < len(teams) {
			// Protect the following team against an unresponsive endpoint before
			// heartbeat has noticed. The outer worker deadline is 45 seconds.
			request, cancel = context.WithTimeout(ctx, 20*time.Second)
		}
		lease, err := client.ClaimOffer(request, protocol.Offer{
			CPUs: cpu, MemoryMiB: memory, Arch: arch, MaxRunners: max(1, limit), Docker: true,
			WarmReady: status.WarmReady > 0 && resources.WarmPool > 0,
		})
		cancel()
		if err != nil {
			// The worker exposes claim errors in the local status message.
			failure = errors.New(deviceapi.ConnectionHint(t.CoordinatorURL, err))
			continue
		}
		if lease == nil {
			answered = true
			continue
		}
		if lease.ID == "" {
			failure = errors.New("协调端提供的临时 Runner 配置无效")
			continue
		}

		localID := "team/" + t.ID + "/" + lease.ID
		a.mu.Lock()
		if _, duplicate := a.activeLeases[localID]; duplicate {
			// Finishing this response could invalidate the running lease.
			a.mu.Unlock()
			return nil, errors.New("协调端提供的临时 Runner 配置无效")
		}
		current, ok = a.prefs.team(t.ID)
		accept := ok && !current.Paused && !current.Draining && a.acceptsClaimsLocked() && ctx.Err() == nil && len(a.activeLeases) < a.prefs.Resources.Limit()
		if accept {
			if a.activeLeases == nil {
				a.activeLeases = make(map[string]string)
			}
			a.activeLeases[localID] = t.ID
			// Recompute from the current list: a team may have been added
			// while the HTTP request was running.
			if a.switchVersion == switchVersion {
				now := a.prefs.teams()
				index := slices.IndexFunc(now, func(v runnerTeam) bool { return v.ID == t.ID })
				a.nextTeam = now[(index+1)%len(now)].ID
			}
			a.changed()
		}
		a.mu.Unlock()
		if !accept {
			// A pause or disconnect won the race. No VM may start on this JIT.
			retire, stop := context.WithTimeout(context.Background(), 8*time.Second)
			_ = client.Finish(retire, lease.ID)
			stop()
			return nil, nil
		}
		// The qualified ID only appears in the local journal. The guest
		// receives JITConfig and the Coordinator receives its own opaque ID.
		lease.ID = localID
		return lease, nil
	}
	if answered {
		return nil, nil
	}
	return nil, failure
}

func leaseOwner(localID string) (string, string) {
	if qualified, ok := strings.CutPrefix(localID, "team/"); ok {
		owner, raw, _ := strings.Cut(qualified, "/")
		return owner, raw
	}
	return legacyTeamID, localID
}

// Like a revoked credential, an explicitly disconnected team must never have
// a stale receipt delivered to the user's next selected Coordinator.
type missingTeam struct{}

func (missingTeam) Error() string   { return "此团队已断开连接" }
func (missingTeam) StatusCode() int { return 409 }

func (r *runnerRouter) route(localID string) (*deviceapi.Client, string, error) {
	owner, id := leaseOwner(localID)
	a := r.app
	a.mu.Lock()
	t, ok := a.prefs.team(owner)
	a.mu.Unlock()
	if !ok || id == "" {
		return nil, "", missingTeam{}
	}
	c, err := deviceapi.NewClient(t.CoordinatorURL, t.Token)
	return c, id, err
}

func (r *runnerRouter) Renew(ctx context.Context, id string) error {
	c, raw, err := r.route(id)
	if err != nil {
		return err
	}
	return c.Renew(ctx, raw)
}

func (r *runnerRouter) ReportProgress(ctx context.Context, id, stage string) error {
	c, raw, err := r.route(id)
	if err != nil {
		return err
	}
	return c.ReportProgress(ctx, raw, stage)
}

func (r *runnerRouter) Finish(ctx context.Context, id string) error {
	c, raw, err := r.route(id)
	if err != nil {
		return err
	}
	err = c.Finish(ctx, raw)
	a := r.app
	a.actions.Lock()
	defer a.actions.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, active := a.activeLeases[id]; active {
		delete(a.activeLeases, id)
		a.changed()
		err = errors.Join(err, a.removeDrainedLocked())
	}
	return err
}

func (r *runnerRouter) receiptDir(owner string) string {
	return filepath.Join(r.app.dir, "receipts-"+owner)
}

// Only a known, validated local pairing ID is used in filesystem paths.
// Worker keeps the previous single-team retry behavior for existing installs.
func (r *runnerRouter) PendingReceiptDir(localID string) string {
	owner, _ := leaseOwner(localID)
	r.app.mu.Lock()
	defer r.app.mu.Unlock()
	if _, ok := r.app.prefs.team(owner); !ok || len(r.app.prefs.OtherTeams) == 0 {
		return ""
	}
	return r.receiptDir(owner)
}
