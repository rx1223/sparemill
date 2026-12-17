package apps

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/rx1223/sparemill/internal/worker"
)

// Relative pauses use elapsed time; "tomorrow" uses the employee's local
// calendar so it stays at 09:00 across daylight-saving changes.
func pauseDeadline(now time.Time, duration, until string) (*time.Time, error) {
	var at time.Time
	switch {
	case duration != "" && until != "":
		return nil, errors.New("请选择暂停时长或恢复时间中的一项")
	case duration != "":
		d, err := time.ParseDuration(duration)
		if err != nil || d <= 0 {
			return nil, errors.New("暂停时长必须为正值，例如 1h")
		}
		at = now.Add(d)
	case until == "tomorrow":
		y, m, day := now.Date()
		at = time.Date(y, m, day+1, 9, 0, 0, 0, now.Location())
	case until != "":
		var err error
		at, err = time.Parse(time.RFC3339, until)
		if err != nil || !at.After(now) {
			return nil, errors.New("恢复时间需为 tomorrow 或带时区的未来 RFC3339 时间")
		}
	default:
		return nil, nil
	}
	at = at.UTC()
	return &at, nil
}

func resumeLabel(at *time.Time) string {
	if at == nil {
		return ""
	}
	return at.Local().Format("01-02 15:04")
}

func (a *runnerApp) pause(r *http.Request) error {
	if r == nil {
		return a.pauseSharing("", "")
	}
	return a.pauseSharing(r.PostForm.Get("for"), r.PostForm.Get("until"))
}

// The panel, menu, CLI and resume timer hold actions during this transition.
func (a *runnerApp) pauseSharing(duration, until string) error {
	at, err := pauseDeadline(time.Now(), duration, until)
	if err != nil {
		return err
	}
	a.mu.Lock()
	p, phase, closed := a.prefs, a.phase, a.closed || a.updateReady
	a.mu.Unlock()
	if closed {
		return errors.New("程序正在退出")
	}
	if at != nil && (!p.enabled() || phase != "share" && p.ResumeAt == nil) {
		return errors.New("请先开启共享，再设置定时暂停")
	}
	if at != nil || p.ResumeAt != nil || p.ShareAtLogin {
		if at == nil {
			p.ShareAtLogin = false // An indefinite pause revokes future automatic starts.
		}
		p.ResumeAt = at
		if err := a.save(p); err != nil {
			return err
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.phase == "share" {
		close(a.drain)
		a.phase = "drain"
	}
	if a.phase == "" && !a.recoveryFailed {
		a.status = worker.Status{}
	}
	a.clearResumeLocked()
	a.changed()
	return nil
}

func (a *runnerApp) consumeTimedPause(at *time.Time) error {
	a.actions.Lock()
	defer a.actions.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.phase != "share" || a.closed || a.prefs.ResumeAt != at {
		return nil
	}
	// A resource edit or a new pause can arrive while the host lock is
	// being acquired. Consume only this timer and keep the newest settings.
	p := a.prefs
	p.ResumeAt = nil
	return a.saveLocked(p)
}

const resumeRetryNotice = "暂未能恢复共享，将在 30 秒后重试。"

// The caller holds mu. Keep the deadline on disk while the worker is unable to start.
func (a *runnerApp) delayResume(err error) {
	a.status = worker.Status{Message: resumeRetryNotice + err.Error()}
	a.resumeRetryAt = time.Now().Add(30 * time.Second)
}

// Show the one-shot controls only before a worker has started. A normal
// timed pause uses the independent ResumeAt controls.
func (a *runnerApp) resumeWaitingLocked() bool {
	return a.resumePendingLocked() && a.prefs.ResumeAt == nil && (a.phase == "" || a.phase == "recover")
}

// actions serializes these one-shot controls with the scheduled attempt. A
// stale click must not start a manually paused worker or change a later timer.
func (a *runnerApp) controlResume(ctx context.Context, retry bool) error {
	a.mu.Lock()
	if a.closed || a.updateReady || a.ctx.Err() != nil {
		a.mu.Unlock()
		return errors.New("程序正在退出")
	}
	if !a.resumeWaitingLocked() || retry && (a.phase != "" || a.recoveryFailed || a.updating || !canStartWith(a.connectionViews())) {
		a.mu.Unlock()
		return errors.New("自动恢复已结束，请刷新后重试")
	}
	if !retry {
		// Unlike an indefinite pause, leave the next login's consent intact.
		a.clearResumeLocked()
		if a.phase == "" && !a.recoveryFailed {
			a.status = worker.Status{}
		}
		a.changed()
		a.mu.Unlock()
		return nil
	}
	a.mu.Unlock()
	if err := a.startSharing(ctx); err != nil {
		a.mu.Lock()
		a.delayResume(err)
		a.mu.Unlock()
		return err
	}
	return nil
}

// Caller holds actions. Changing the next login's policy never starts a
// worker or interrupts one already running.
func (a *runnerApp) setShareAtLogin(enabled bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed || a.updateReady || a.ctx.Err() != nil {
		return errors.New("程序正在退出")
	}
	p := a.prefs
	if enabled && !p.hasPairing() {
		return errors.New("请先将这台电脑与协调端配对")
	}
	if p.ShareAtLogin == enabled {
		return nil
	}
	p.ShareAtLogin = enabled
	if err := a.saveLocked(p); err != nil {
		return err
	}
	if !enabled && a.resumeOnLogin {
		a.resumeOnLogin = false
		if !a.resumeOnUpdate {
			a.resumeRetryAt = time.Time{}
			if a.phase == "" && !a.recoveryFailed {
				a.status.Message = ""
			}
		}
	}
	return nil
}

// Caller holds actions. Queue the request behind startup recovery, leaving
// runtime checks and retries to the single resume loop.
func (a *runnerApp) queueResume(login bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed || a.updateReady || a.ctx.Err() != nil {
		return errors.New("程序正在退出")
	}
	if login && !a.prefs.ShareAtLogin {
		return nil
	}
	if a.prefs.ResumeAt != nil || !a.prefs.enabled() || (a.phase != "" && a.phase != "recover") {
		return nil
	}
	if login {
		a.resumeOnLogin = true
	} else {
		a.resumeOnUpdate = true
	}
	a.changed()
	return nil
}

// Caller holds mu. Login and update requests share the timer's retry path,
// but neither may start earlier than an explicit timed pause.
func (a *runnerApp) resumePendingLocked() bool {
	return a.resumeOnUpdate || a.resumeOnLogin
}

func (a *runnerApp) clearResumeLocked() {
	a.resumeOnUpdate, a.resumeOnLogin = false, false
	a.resumeRetryAt = time.Time{}
}

func (a *runnerApp) nextResumeLocked() (time.Time, bool) {
	if a.closed || a.updating || a.recoveryFailed || a.phase != "" || a.prefs.Token == "" {
		return time.Time{}, false
	}
	at := a.resumeRetryAt
	if a.prefs.ResumeAt != nil {
		if at.Before(*a.prefs.ResumeAt) {
			at = *a.prefs.ResumeAt
		}
	} else if !a.resumePendingLocked() {
		return time.Time{}, false
	}
	return at, true
}

func (a *runnerApp) resumeWhenDue() {
	defer a.wg.Done()
	for {
		a.mu.Lock()
		at, ready := a.nextWakeLocked()
		a.mu.Unlock()
		var wake <-chan time.Time
		if ready {
			delay := time.Until(at)
			if delay <= 0 {
				// Recheck after a competing menu/CLI action and after VM
				// recovery. Never start on a timer that has been cancelled.
				a.actions.Lock()
				a.mu.Lock()
				next, pending := a.nextResumeLocked()
				if a.cleanupDueLocked(time.Now()) {
					a.beginRecoveryLocked(true)
					pending = false
				}
				a.mu.Unlock()
				if pending && !next.After(time.Now()) {
					if err := a.startSharing(a.ctx); err != nil && a.ctx.Err() == nil {
						a.mu.Lock()
						a.delayResume(err)
						a.mu.Unlock()
					}
				}
				a.actions.Unlock()
				delay = 30 * time.Second
			}
			// Short wall-clock rechecks also handle a sleeping laptop or a
			// changed system clock. Idle devices with no deadline have no timer.
			wake = time.After(min(delay, 30*time.Second))
		}
		select {
		case <-a.ctx.Done():
			return
		case <-a.pauseChanged:
		case <-wake:
		}
	}
}
