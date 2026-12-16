package apps

import "errors"

// UpdateDrain closes admission across all teams without stopping the worker.
// Unlike a normal pause, an update must allow even a just-accepted lease to
// finish launching, running and cleaning up. The router takes the same mutex
// when accepting a returning claim, so ready cannot race a new lease.
func (p *runnerPanel) UpdateDrain(enable bool) (active int, ready bool) {
	a := p.app
	// A pairing change, settings write or timer transition can take some time.
	// Block new offers immediately, but don't wait for these in a UI poll.
	stable := a.actions.TryLock()
	if stable {
		defer a.actions.Unlock()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if enable != a.updating {
		a.updating = enable
		a.updateReady = false
		a.changed()
		select {
		case a.resourcesChanged <- struct{}{}:
		default:
		}
	}
	active = max(len(a.activeLeases), a.status.ActiveVMs-a.status.WarmVMs, a.status.RunningCount)
	// A worker may be finishing its last cleanup even after the lease count
	// reaches zero. Keep waiting without inventing another running job.
	busy := a.status.WarmVMs > 0 || a.status.State == "working" || a.status.State == "cleanup"
	ready = enable && stable && !busy && !a.closed && !a.claiming && active == 0 && !a.recoveryFailed &&
		(a.phase == "" || a.phase == "share" && a.prefs.ResumeAt == nil)
	if ready {
		a.updateReady = true
	}
	return active, ready
}

// UpdateWasSharing is sampled only after UpdateDrain reports readiness.
// An explicit pause (including a timed pause) while draining always wins.
func (p *runnerPanel) UpdateWasSharing() bool {
	a := p.app
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.updateReady && (a.phase == "share" || a.resumeOnUpdate) && a.prefs.ResumeAt == nil && a.prefs.enabled()
}

// ResumeAfterUpdate is called only by the fresh service after localui has
// consumed a matching restart handoff. No persistent auto-start flag is set.
func (p *runnerPanel) ResumeAfterUpdate() error {
	a := p.app
	a.actions.Lock()
	defer a.actions.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed || a.ctx.Err() != nil {
		return errors.New("程序正在退出")
	}
	if a.prefs.ResumeAt == nil && a.prefs.enabled() && (a.phase == "" || a.phase == "recover") {
		a.resumeOnUpdate = true
		a.changed()
	}
	return nil
}
