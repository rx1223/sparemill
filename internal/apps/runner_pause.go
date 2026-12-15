package apps

import (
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
	if at != nil || p.ResumeAt != nil {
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
	a.resumeOnUpdate = false
	a.resumeRetryAt = time.Time{}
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

// The caller holds mu. Keep the deadline on disk while the worker is unable to start.
func (a *runnerApp) delayResume(err error) {
	a.status = worker.Status{Message: "暂未能恢复共享，将在 30 秒后重试。" + err.Error()}
	a.resumeRetryAt = time.Now().Add(30 * time.Second)
}

// Caller holds mu. A pending update resume has no on-disk deadline and never
// supersedes a real timer. Both paths wait for recovery and any host retry.
func (a *runnerApp) nextResumeLocked() (time.Time, bool) {
	if a.closed || a.updating || a.recoveryFailed || a.phase != "" || a.prefs.Token == "" {
		return time.Time{}, false
	}
	at := a.resumeRetryAt
	if a.prefs.ResumeAt != nil {
		if at.Before(*a.prefs.ResumeAt) {
			at = *a.prefs.ResumeAt
		}
	} else if !a.resumeOnUpdate {
		return time.Time{}, false
	}
	return at, true
}

func (a *runnerApp) resumeWhenDue() {
	defer a.wg.Done()
	for {
		a.mu.Lock()
		at, ready := a.nextResumeLocked()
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
