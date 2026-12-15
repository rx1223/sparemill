package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rx1223/sparemill/internal/protocol"
)

func TestMacPower(t *testing.T) {
	for summary, want := range map[string]powerSource{
		"Now drawing from 'AC Power'\n":                                          externalPower,
		"Now drawing from 'Battery Power'\n -InternalBattery-0 90%; discharging": batteryPower,
		"Now drawing from 'UPS Power'\n":                                         batteryPower,
		"\n":                                                                     unknownPower,
	} {
		if got := pmsetPower(summary); got != want {
			t.Errorf("%q: got %v, want %v", summary, got, want)
		}
	}
}

func TestLinuxPower(t *testing.T) {
	for _, tc := range []struct {
		name    string
		devices []map[string]string
		want    powerSource
	}{
		{"desktop", nil, externalPower},
		{"peripheral", []map[string]string{{"type": "Battery", "scope": "Device", "status": "Discharging"}}, externalPower},
		{"unplugged", []map[string]string{{"type": "Battery", "status": "Discharging"}, {"type": "Mains", "online": "0"}}, batteryPower},
		{"USB power", []map[string]string{{"type": "Battery", "status": "Full"}, {"type": "USB_PD", "online": "1"}}, externalPower},
		{"charging without online flag", []map[string]string{{"type": "Battery", "status": "Charging"}}, externalPower},
		{"unreported", []map[string]string{{"type": "Battery", "status": "Unknown"}}, unknownPower},
		{"unreadable supply", []map[string]string{{}}, unknownPower},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, supply := range tc.devices {
				device, err := os.MkdirTemp(dir, "supply")
				if err != nil {
					t.Fatal(err)
				}
				for attr, value := range supply {
					if err := os.WriteFile(filepath.Join(device, attr), []byte(value+"\n"), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			if got := linuxPower(dir); got != tc.want {
				t.Fatalf("power = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMultipassStorageAdmission(t *testing.T) {
	for _, tc := range []struct {
		data string
		want string
	}{
		{`{"type":"as","data":[]}`, "/var/snap/multipass/common/data/multipassd"},
		{`{"type":"as","data":["MULTIPASS_STORAGE=/mnt/CI SSD","OTHER=value"]}`, "/mnt/CI SSD/data"},
		{`{"type":"as","data":["MULTIPASS_STORAGE=relative"]}`, ""},
		{`{}`, ""},
	} {
		got, err := snapStorageDirectory([]byte(tc.data))
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Fatalf("storage = %q, err %v", got, err)
		}
	}
	if s := diskAdmission(admissionDiskGiB * gib); s.State != "" {
		t.Fatalf("sufficient space rejected: %+v", s)
	}
	if s := diskAdmission(admissionDiskGiB*gib - 1); s.State != protocol.WaitingForDisk || !strings.Contains(s.Message, "24.9") {
		t.Fatalf("insufficient space allowed: %+v", s)
	}
	// Inaccessible storage must not fall back to the Runner config volume.
	t.Setenv("LOCAL_CI_MULTIPASS_STORAGE", filepath.Join(t.TempDir(), "absent"))
	if s := hostAdmission(context.Background(), Resources{}); s.State != protocol.WaitingForDisk {
		t.Fatalf("unknown storage allowed: %+v", s)
	}
}

type admissionClient struct {
	claims   int
	finished int
	onRenew  func()
	onStage  func(string)
	stages   []string
}

func (c *admissionClient) Claim(context.Context, int, int, string) (*protocol.Lease, error) {
	c.claims++
	l := testLease()
	l.CPUs, l.MemoryMiB = 1, 512
	return l, nil
}

func (c *admissionClient) Renew(context.Context, string) error {
	c.onRenew()
	return nil
}

func (c *admissionClient) Finish(context.Context, string) error {
	c.finished++
	return nil
}

func (c *admissionClient) ReportProgress(_ context.Context, _ string, stage string) error {
	c.stages = append(c.stages, stage)
	if c.onStage != nil {
		c.onStage(stage)
	}
	return nil
}

func TestAdmissionRecheckedAtLaunchAndResumesOnNextPoll(t *testing.T) {
	_, _, mem, err := Capacity()
	if err != nil || mem < 1024 {
		t.Skip("host lacks capacity for a claim")
	}
	ctx := context.Background()
	m, dir := fakeMultipass(t)
	drain := make(chan struct{})
	cfg := Config{StateDir: dir, Resources: func() Resources { return Resources{OnlyOnAC: true} }, Drain: drain}
	var block, status Status
	report := func(s Status) { status = s }
	checks := 0
	check := func(_ context.Context, resources Resources) Status {
		if !resources.OnlyOnAC {
			t.Fatal("lost explicit AC preference")
		}
		checks++
		return block
	}
	c := &admissionClient{onRenew: func() { block = Status{State: protocol.WaitingForPower} }}
	block = Status{State: protocol.WaitingForDisk}
	if err := poll(ctx, cfg, c, m, "arm64", report, check); err != nil || c.claims != 0 || status.State != protocol.WaitingForDisk {
		t.Fatalf("disk block: %v, claims %d, status %+v", err, c.claims, status)
	}
	// Disk recovered, but power changes while the first renewal is in flight.
	block = Status{}
	if err := poll(ctx, cfg, c, m, "arm64", report, check); err != nil || c.claims != 1 || c.finished != 1 || status.State != protocol.WaitingForPower {
		t.Fatalf("post-claim block: %v, claims %d, finishes %d, status %+v", err, c.claims, c.finished, status)
	}
	args, err := os.ReadFile(filepath.Join(dir, "argv"))
	if err != nil || strings.Contains(string(args), "launch") {
		t.Fatalf("unexpected launch: %s %v", args, err)
	}
	if _, err = os.Stat(m.journal()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unlaunched guest left a journal: %v", err)
	}
	if !slices.Equal(c.stages, []string{protocol.Accepted}) {
		t.Fatalf("unlaunched lease recorded VM evidence: %v", c.stages)
	}
	block = Status{}
	c.onRenew = func() {}
	c.onStage = func(stage string) {
		if stage == protocol.VMCreated {
			// The employee unplugs the host and pauses after launch.
			// Both changes must allow the active job to drain.
			block = Status{State: protocol.WaitingForPower}
			close(drain)
		}
	}
	checks = 0
	if err = poll(ctx, cfg, c, m, "arm64", report, check); err != nil || c.claims != 2 || c.finished != 2 || checks != 2 {
		t.Fatalf("resume: %v, claims %d, finishes %d, eligibility checks %d", err, c.claims, c.finished, checks)
	}
	if _, err := os.Stat(filepath.Join(dir, "jit-stdin")); err != nil {
		t.Fatal("restored eligibility did not run the guest", err)
	}
	if !slices.Contains(c.stages, protocol.VMDeleted) {
		t.Fatalf("running guest failed to drain: %v", c.stages)
	}
	block = Status{}
	if err := poll(ctx, cfg, c, m, "arm64", report, check); err != nil || c.claims != 2 {
		t.Fatalf("restoring power overrode manual pause: %v, claims %d", err, c.claims)
	}
}
