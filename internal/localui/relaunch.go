package localui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/rx1223/sparemill/internal/store"
)

const resumeEnvironment = "SPAREMILL_UPDATE_HANDOFF"
const resumeFile = "update-handoff.json"

// The bridge is already a separate process. Closing its output lets AppKit
// terminate normally while the bridge waits for Sparkle to replace the bundle.
// No general-purpose login item, launch daemon or automatic startup is needed.
func restartForUpdate(ctx context.Context, client *http.Client, role, dir, app string, hidden bool) (bool, error) {
	parent := os.Getppid()
	if parent <= 1 {
		return false, nil
	}
	// Confirm and quit on a single socket. A stale UI poll cannot stop a
	// service that has just restarted or one which has deferred this update.
	pinned := handoffClient(client)
	defer pinned.CloseIdleConnections()
	data, code, err := desktopPost(ctx, pinned, desktopRequest{Command: "update-restart"})
	var plan updatePlan
	if err != nil || code != http.StatusOK || json.Unmarshal(data, &plan) != nil || !newerRelease(plan.Target, Version) {
		return false, nil
	}
	data, code, err = desktopPost(ctx, pinned, desktopRequest{Command: "quit"})
	var ack struct{ Stopping bool }
	if err != nil || code != http.StatusOK || json.Unmarshal(data, &ack) != nil || !ack.Stopping {
		return false, nil
	}
	// A simultaneous CLI launch can take over the same directory lock.
	// Keep the menu active in that case. It can reconnect on its next poll.
	shutdown, stop := context.WithTimeout(ctx, 30*time.Second)
	defer stop()
	waitForServiceExit(shutdown, dir, role)
	if running, err := desktopServiceRunning(dir, role); running || err != nil || shutdown.Err() != nil {
		client.CloseIdleConnections()
		return false, nil
	}
	if err := os.Stdout.Close(); err != nil {
		return true, err
	}
	wait, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	return true, waitAndReopen(wait, 500*time.Millisecond, plan,
		func() bool { return os.Getppid() != parent && installedUpdate(wait, app, role, plan.Target) },
		func() error { return openUpdatedApp(app, dir, role, plan, hidden) })
}

func waitAndReopen(ctx context.Context, every time.Duration, plan updatePlan, installed func() bool, open func() error) error {
	if !newerRelease(plan.Target, Version) {
		return errors.New("invalid update target")
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
			if installed() && ctx.Err() == nil {
				return open()
			}
		}
	}
}

// Read the on-disk plist each time, independently of Launch Services' cache.
// Never relaunch the old executable in a loop if an installation is delayed.
func installedUpdate(ctx context.Context, app, role, target string) bool {
	plist := filepath.Join(app, "Contents", "Info.plist")
	value := func(key string) string {
		b, e := exec.CommandContext(ctx, "/usr/bin/plutil", "-extract", key, "raw", "-o", "-", plist).Output()
		if e != nil {
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	return value("CFBundleVersion") == target && value("CFBundleIdentifier") == "dev.local-ci."+role &&
		exec.CommandContext(ctx, "/usr/bin/codesign", "--verify", "--deep", "--strict", "--all-architectures", app).Run() == nil
}

type resumeTicket struct {
	Token, Target, App string
	Until              time.Time
}

func openUpdatedApp(app, dir, role string, plan updatePlan, hidden bool) error {
	args := []string{"-a", app, "--args", "--data-dir", dir}
	if hidden {
		args = append(args, "--no-browser")
	}
	if role == "runner" && plan.Token != "" {
		args = append(args, "--resume-update", plan.Token)
	}
	return exec.Command("/usr/bin/open", args...).Run()
}

// Cover service shutdown and bundle replacement with a bounded startup margin.
const ticketLifetime = 5 * time.Minute

func prepareResume(dir, app, target string) (string, error) {
	if app == "" {
		return "", errors.New("missing app bundle")
	}
	ticket := resumeTicket{store.Secret(24), target, app, time.Now().Add(ticketLifetime)}
	if err := store.Save(filepath.Join(dir, resumeFile), ticket); err != nil {
		return "", err
	}
	return ticket.Token, nil
}

// Consume before restoring, under the existing per-directory service lock.
// Neither an ordinary launch nor another copy of this app can reuse a ticket.
func resumeUpdatedRunner(handler any, dir, role, app, token, version string, now time.Time) error {
	if role != "runner" || app == "" {
		return nil
	}
	file := filepath.Join(dir, resumeFile)
	var ticket resumeTicket
	err := store.Load(file, &ticket)
	if err != nil {
		return err
	}
	if ticket.Token == "" {
		return nil
	}
	if err := os.Remove(file); err != nil {
		return err
	}
	if token == "" || ticket.Token != token || ticket.Target != version || ticket.App != app || !now.Before(ticket.Until) || ticket.Until.Sub(now) > ticketLifetime {
		return nil
	}
	if sharing, ok := handler.(updateSharing); ok {
		return sharing.ResumeAfterUpdate()
	}
	return errors.New("runner startup unavailable")
}
