package localui

import (
	"context"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/store"
	"github.com/rx1223/sparemill/internal/updatefeed"
)

func TestCheckDelayAndRateLimitBounds(t *testing.T) {
	now := time.Unix(1700000000, 0)
	for range 128 {
		if d := startupDelay(); d < 15*time.Second || d > 2*time.Minute {
			t.Fatal(d)
		}
		if d := periodicDelay(); d < 6*time.Hour || d > 6*time.Hour+30*time.Minute {
			t.Fatal(d)
		}
		var b updateBackoff
		for _, minutes := range []int{1, 2, 4, 8, 16, 32, 60, 60, 60} {
			b = b.next(now, time.Time{})
			d := time.Unix(b.RetryAt, 0).Sub(now) - time.Duration(minutes)*time.Minute
			if d < 5*time.Second || d > time.Minute {
				t.Fatal(minutes, b)
			}
		}
		reset := now.Add(2 * time.Hour)
		if retry := time.Unix(b.next(now, reset).RetryAt, 0); retry.Before(reset.Add(5*time.Second)) || retry.After(reset.Add(time.Minute)) {
			t.Fatal("server reset not honored", retry)
		}
	}
}

// Advance only the deadline and timer. This still exercises the production
// wake-up path, including the automatic-check authorization rules.
func expireUpdateLimit(t *testing.T, u *desktopUpdates) {
	t.Helper()
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.next == nil || !u.view.RateLimited {
		t.Fatal("missing rate-limit timer")
	}
	u.backoff.RetryAt = time.Now().Unix() - 1
	u.next.Reset(time.Millisecond)
}

func TestRateLimitSurvivesRestartAndRetriesInBackground(t *testing.T) {
	for _, role := range []string{"runner", "coordinator"} {
		t.Run(role, func(t *testing.T) {
			dir := t.TempDir()
			reset := time.Now().Add(5 * time.Minute)
			var requests atomic.Int32
			open := func(ctx context.Context, r string) (*updatefeed.Feed, error) {
				if requests.Add(1) == 1 {
					return nil, fmt.Errorf("fetch: %w", &updatefeed.RateLimitError{RetryAt: reset})
				}
				return testFeed(ctx, r)
			}
			var stages atomic.Int32
			run := func(_ context.Context, _ string, a updateAction) int {
				switch a {
				case stageWithAuthorization:
					t.Error("automatic retry asked user for authorization")
				case stageInBackground:
					stages.Add(1)
				}
				return 0
			}
			first := newDesktopUpdates(context.Background(), role, dir, open, run)
			updateForm(t, first, "enable")
			v := completedCheck(t, first)
			first.close()
			if !v.RateLimited || v.Staged || v.NextCheck == "" || requests.Load() != 1 {
				t.Fatal(v, requests.Load())
			}
			next := time.Unix(first.backoff.RetryAt, 0)
			if v.NextCheck != next.Local().Format(time.DateTime) || !next.After(reset) || next.After(reset.Add(61*time.Second)) {
				t.Fatal(v.NextCheck, reset)
			}

			u := newDesktopUpdates(context.Background(), role, dir, open, run)
			defer u.close()
			for _, action := range []string{"check", "disable", "check", "enable"} {
				updateForm(t, u, action)
				view := u.nativeView("en")
				if view["rate_limited"] != true || view["next_check"] != v.NextCheck || view["busy"] != false || requests.Load() != 1 {
					t.Fatal("cooldown changed", action, view, requests.Load())
				}
			}
			expireUpdateLimit(t, u)
			retry := completedCheck(t, u)
			if retry.RateLimited || !retry.Staged || retry.NextCheck != "" || stages.Load() != 1 || requests.Load() != 2 {
				t.Fatal("bad retry", retry, stages.Load(), requests.Load())
			}
			var prefs updatePreferences
			if err := store.Load(filepath.Join(dir, "updates.json"), &prefs); err != nil || !prefs.Automatic || prefs.RetryAt != 0 || prefs.Attempts != 0 {
				t.Fatal("stale cooldown on disk", err, prefs)
			}
		})
	}
}

func TestManualCheckRateLimitDoesNotEnableBackgroundChecks(t *testing.T) {
	var requests atomic.Int32
	open := func(ctx context.Context, role string) (*updatefeed.Feed, error) {
		if requests.Add(1) == 1 {
			return nil, &updatefeed.RateLimitError{}
		}
		return testFeed(ctx, role)
	}
	u := newDesktopUpdates(context.Background(), "runner", t.TempDir(), open, func(context.Context, string, updateAction) int { return 4 })
	defer u.close()
	updateForm(t, u, "check")
	if v := completedCheck(t, u); !v.RateLimited || v.Automatic || v.NextCheck == "" {
		t.Fatal(v)
	}
	updateForm(t, u, "check")
	// The Mac slept past the deadline. A UI refresh must work even if
	// the timer did not run, and must never implicitly authorize a retry.
	u.mu.Lock()
	u.next.Stop()
	u.backoff.RetryAt = time.Now().Unix() - 1
	u.mu.Unlock()
	if v := u.nativeView("en"); v["next_check"] != "" || v["rate_limited"] != false || v["busy"] != false || requests.Load() != 1 {
		t.Fatal("background retry while disabled", v)
	}
	updateForm(t, u, "check")
	if v := completedCheck(t, u); v.RateLimited || v.Automatic || v.NextCheck != "" || requests.Load() != 2 {
		t.Fatal(v)
	}
}

func TestScheduledUpdateDismissesObsoleteTimers(t *testing.T) {
	dir := t.TempDir()
	if err := store.Save(filepath.Join(dir, "updates.json"), updatePreferences{Automatic: true}); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	u := newDesktopUpdates(context.Background(), "runner", dir, testFeed, func(context.Context, string, updateAction) int {
		requests.Add(1)
		return 4
	})
	defer u.close()
	u.mu.Lock()
	startup := u.next
	u.mu.Unlock()
	if startup == nil || requests.Load() != 0 {
		t.Fatal("missing startup delay")
	}
	before := u.snapshot().NextCheck
	if err := u.nativeCheck(false, ""); err != nil {
		t.Fatal(err)
	}
	if v := completedCheck(t, u); v.NextCheck != before || v.Staged || requests.Load() != 1 {
		t.Fatal("a check-only probe changed the automatic schedule", v)
	}
	requests.Store(0)
	updateForm(t, u, "check")
	v := completedCheck(t, u)
	if v.NextCheck == "" || v.RateLimited || !v.Automatic {
		t.Fatal("bad periodic schedule", v)
	}
	u.mu.Lock()
	periodic := u.next
	u.mu.Unlock()
	updateForm(t, u, "disable")
	if periodic == nil || startup == periodic || periodic.Stop() || startup.Stop() || u.nativeView("en")["next_check"] != "" || requests.Load() != 1 {
		t.Fatal("stale automatic check after opt-out")
	}
}
