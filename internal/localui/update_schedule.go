package localui

import (
	"math/rand/v2"
	"time"

	"github.com/rx1223/sparemill/internal/store"
	"github.com/rx1223/sparemill/internal/updatefeed"
)

// Use the same per-role file as the opt-in flag. A relaunch or toggling the
// flag must not turn a server-specified pause into an immediate request.
type updateBackoff struct {
	RetryAt  int64 `json:"retry_at,omitempty"` // Unix seconds
	Attempts uint8 `json:"rate_limits,omitempty"`
}

func startupDelay() time.Duration  { return 15*time.Second + rand.N(105*time.Second) }
func periodicDelay() time.Duration { return 6*time.Hour + rand.N(30*time.Minute) }

func (b updateBackoff) next(now, reset time.Time) updateBackoff {
	if !reset.After(now) {
		delay := min(time.Hour, time.Minute<<min(b.Attempts, 6))
		reset = now.Add(delay)
	}
	// Preserve the server's lower bound even when many clients see the
	// same reset time. Round up so the UI never advertises an early retry.
	reset = reset.Add(5*time.Second + rand.N(55*time.Second))
	return updateBackoff{RetryAt: reset.Unix() + 1, Attempts: min(b.Attempts, 6) + 1}
}

func (u *desktopUpdates) stopScheduleLocked() {
	if u.next != nil {
		u.next.Stop()
		u.next = nil
	}
	u.view.NextCheck = ""
	u.nextAt = time.Time{}
	if u.view.RateLimited {
		u.view.RateLimited = false
		u.view.Message = ""
	}
}

// Only one wake-up is armed per app. With automatic checks off, a rate
// limit's wake-up merely makes the manual button available again.
func (u *desktopUpdates) scheduleLocked(delay time.Duration) {
	u.stopScheduleLocked()
	if u.ctx.Err() != nil || !u.view.Available || u.view.Staged || u.view.Busy {
		return
	}
	now := time.Now()
	at := now.Add(delay)
	if u.backoff.RetryAt > now.Unix() {
		at = time.Unix(u.backoff.RetryAt, 0)
		u.view.RateLimited = true
		u.view.Message = "更新检查暂时受限。"
	} else if !u.view.Automatic {
		return
	}
	u.nextAt = at
	u.view.NextCheck = at.Local().Format(time.DateTime)
	var timer *time.Timer
	timer = time.AfterFunc(at.Sub(now), func() {
		u.mu.Lock()
		defer u.mu.Unlock()
		// Stop cannot recall a callback already waiting for this lock.
		if u.next != timer {
			return
		}
		u.stopScheduleLocked()
		u.startLocked(false)
	})
	u.next = timer
}

func (u *desktopUpdates) finishScheduleLocked(limited *updatefeed.RateLimitError, canceled bool, resumeAt time.Time) {
	prev := u.backoff
	if limited != nil {
		u.backoff = prev.next(time.Now(), limited.RetryAt)
	} else if !canceled {
		u.backoff = updateBackoff{}
	}
	if !resumeAt.IsZero() && limited == nil {
		u.scheduleLocked(time.Until(resumeAt))
	} else {
		u.scheduleLocked(periodicDelay())
	}
	if u.backoff != prev {
		p := updatePreferences{Automatic: u.view.Automatic, updateBackoff: u.backoff}
		if err := store.Save(u.prefsPath, p); err != nil && limited != nil {
			u.view.Message = "无法保存重试时间，退出应用后可能需要再次等待。"
		}
	}
}

// Timers can pause during Mac sleep. Never leave the manual check button
// disabled after its wall-clock deadline, even if the timer has not fired.
func (u *desktopUpdates) snapshot() updateView {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.view.RateLimited && u.backoff.RetryAt <= time.Now().Unix() {
		u.stopScheduleLocked()
		u.startLocked(false)
	}
	return u.view
}
