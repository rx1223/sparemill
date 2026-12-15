package worker

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
)

func TestSharingWindowUsesLocalStartDayAndExclusiveEnd(t *testing.T) {
	zone, err := time.LoadLocation("Australia/Adelaide")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ schedule, local, next string }{
		{"off", "2026-12-06 03:00", ""},
		{"weekdays@18:00-08:00", "2026-12-04 17:59", "12-04 18:00"},
		{"weekdays@18:00-08:00", "2026-12-04 18:00", ""},
		{"weekdays@18:00-08:00", "2026-12-05 07:59", ""},
		{"weekdays@18:00-08:00", "2026-12-05 08:00", "12-07 18:00"},
		{"weekdays@18:00-08:00", "2026-12-07 07:59", "12-07 18:00"},
		{"weekdays@08:00-18:00", "2026-12-04 18:00", "12-07 08:00"},
		{"daily@18:00-22:00", "2026-12-06 18:30", ""},
		{"daily@18:00-08:00", "2026-12-06 07:59", ""},
		{"daily@01:30-03:30", "2026-10-04 03:15", ""}, // DST spring forward
	} {
		w, err := ParseTimeWindow(tc.schedule)
		if err != nil || w.String() != tc.schedule {
			t.Fatalf("cannot round trip %s: %v", tc.schedule, err)
		}
		now, err := time.ParseInLocation("2006-01-02 15:04", tc.local, zone)
		if err != nil {
			t.Fatal(err)
		}
		got := w.admission(now)
		if tc.next == "" && got.State != "" || tc.next != "" && (got.State != protocol.WaitingForSchedule || !strings.Contains(got.Message, tc.next)) {
			t.Errorf("%s at %s: %+v, want next=%q", tc.schedule, tc.local, got, tc.next)
		}
	}
	for _, value := range []string{"", "weekends@09:00-10:00", "daily@18:00-18:00", "daily@7:00-18:00", "daily@23:59-25:00"} {
		if _, err := ParseTimeWindow(value); err == nil {
			t.Errorf("accepted %s", value)
		}
	}
}

func TestDesktopIdleSignals(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want time.Duration
		ok   bool
	}{
		{"      \"HIDIdleTime\" = 900000000000\n", 15 * time.Minute, true},
		{"\"HIDIdleTime\" = 0x3b9aca00", time.Second, true},
		{"\"HIDIdleTime\" = broken", 0, false},
		{"", 0, false},
	} {
		got, ok := macIdle(tc.raw)
		if ok != tc.ok || got != tc.want {
			t.Errorf("macIdle %+v: %v %v", tc, got, ok)
		}
	}
	now := time.Unix(2000, 0)
	for _, tc := range []struct {
		properties string
		want       time.Duration
		ok         bool
	}{
		{"b true\nb false\ns \"wayland\"\nb true\nt 1100000000", 15 * time.Minute, true},
		{"b true\nb false\ns \"x11\"\nb false\nt 1000000000", 0, true},
		{"b false\nb false\ns \"wayland\"\nb true\nt 1000000000", 0, false},
		{"b true\nb true\ns \"x11\"\nb true\nt 1000000000", 0, false},
		{"b true\nb false\ns \"tty\"\nb true\nt 1000000000", 0, false},
		{"b true\nb false\ns \"wayland\"\nb true\nt 0", 0, false},
		{"b true\nb false\ns \"wayland\"\nb true\nt 3000000000", 0, false},
	} {
		got, ok := linuxIdle(tc.properties, now)
		if got != tc.want || ok != tc.ok {
			t.Errorf("linuxIdle %+v: %v %v", tc, got, ok)
		}
	}
	if idleAdmission(15*time.Minute, true).State != "" || idleAdmission(15*time.Minute, false).State != protocol.WaitingForIdle || idleAdmission(15*time.Minute-time.Second, true).State != protocol.WaitingForIdle {
		t.Fatal("missing or insufficient idle time must keep sharing waiting")
	}
}

func TestNextJobRespectsLatestSettingsWhileCurrentJobFinishes(t *testing.T) {
	logical, _, free, err := Capacity()
	if err != nil || free < 1024 {
		t.Skip("host lacks measurable capacity")
	}
	m, dir := fakeMultipass(t)
	current := Resources{IdleOnly: true}
	cfg := Config{StateDir: dir, Resources: func() Resources { return current }}
	idle := 16 * time.Minute
	check := func(_ context.Context, r Resources) Status {
		if r.IdleOnly {
			return idleAdmission(idle, true)
		}
		return Status{}
	}
	var status Status
	c := &admissionClient{onRenew: func() {}}
	pollOnce := func() {
		t.Helper()
		if err := poll(context.Background(), cfg, c, m, "arm64", func(s Status) { status = s }, check); err != nil {
			t.Fatal(err)
		}
	}
	// User returns during allocation, before launch. Finish the unused lease.
	c.onRenew = func() { idle = 0 }
	pollOnce()
	if status.State != protocol.WaitingForIdle || c.claims != 1 || c.finished != 1 {
		t.Fatalf("new activity admitted a guest: %+v %+v", status, c)
	}
	c.onRenew = func() {}
	pollOnce()
	if c.claims != 1 {
		t.Fatal("claimed while user active")
	}

	// Change resources after the VM starts. It must finish normally, while
	// the next poll must see (and honor) the new all-CPU reservation.
	idle = 16 * time.Minute
	c.onStage = func(stage string) {
		if stage == protocol.VMCreated {
			current.ReserveCPUs = logical
			idle = 0
		}
	}
	pollOnce()
	if c.claims != 2 || c.finished != 2 || !slices.Contains(c.stages, protocol.VMDeleted) {
		t.Fatal("updating a running job disturbed cleanup", c.stages)
	}
	if _, err := os.Stat(filepath.Join(dir, "jit-stdin")); err != nil {
		t.Fatal("current VM did not execute the listener", err)
	}
	pollOnce()
	if c.claims != 2 || status.State != "waiting_for_capacity" {
		t.Fatal("old resources used on next poll", status)
	}
	// New resources can also arrive while Claim/Renew is in flight.
	current = Resources{}
	c.onRenew = func() { current.ReserveCPUs = logical }
	previousStages := len(c.stages)
	pollOnce()
	if c.claims != 3 || c.finished != 3 || !slices.Equal(c.stages[previousStages:], []string{protocol.Accepted}) {
		t.Fatal("created a VM despite reduced capacity before launch", c.stages)
	}
	// A user can save during a slow OS/runtime probe itself. Discard the
	// older result even if it allowed the pending offer or launch.
	for _, changedOn := range []int{1, 2} {
		current = Resources{}
		c.onRenew = func() {}
		probes := 0
		check = func(context.Context, Resources) Status {
			probes++
			if probes == changedOn {
				current.ReserveCPUs = logical
			}
			return Status{}
		}
		before, stagesBefore := c.claims, len(c.stages)
		pollOnce()
		if c.claims != before+changedOn-1 || c.finished != c.claims || slices.Contains(c.stages[stagesBefore:], protocol.VMCreated) {
			t.Fatalf("stale admission result after settings changed during probe %d", changedOn)
		}
	}
}
