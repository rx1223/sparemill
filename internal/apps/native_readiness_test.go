package apps

import (
	"testing"

	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/protocol"
)

func TestNativeReadinessCountsOnlyPoolDevicesMeetingDefaults(t *testing.T) {
	s := coordinator.Settings{DefaultArch: "arm64", CPUs: 2, MemoryMiB: 3072, Docker: true}
	ready := deviceapi.DeviceSnapshot{ID: "ready", State: "available", Arch: "arm64", CapacityKnown: true, CPUs: 2, MemoryMiB: 3072, Docker: true, MaxRunners: 4}
	small, idle, full, old, intel, stale, excluded := ready, ready, ready, ready, ready, ready, ready
	small.ID, small.MemoryMiB = "small", 3071
	idle.ID, idle.State = "idle", protocol.WaitingForIdle
	full.ID, full.State = "disk", protocol.WaitingForDisk
	old.ID, old.Docker = "old", false
	intel.ID, intel.Arch = "intel", "x64"
	stale.ID, stale.CapacityKnown = "stale", false
	excluded.ID = "outside"
	pool := runnerPool{ID: "design", Devices: []string{"ready", "small", "idle", "disk", "old", "intel", "stale"}}
	devices := pool.eligible([]deviceapi.DeviceSnapshot{ready, small, idle, full, old, intel, stale, excluded})
	v := nativeReadiness(devices, s)
	blockers := v["blockers"].(map[string]string)
	if v["members"] != 7 || v["ready"] != 1 || len(blockers) != 6 {
		t.Fatalf("unexpected device counts %v", v)
	}
	for id, want := range map[string]string{"small": "insufficient_resources", "idle": protocol.WaitingForIdle, "disk": protocol.WaitingForDisk, "old": "docker_required", "intel": "different_arch", "stale": "unknown"} {
		if blockers[id] != want {
			t.Errorf("%s = %q, want %q", id, blockers[id], want)
		}
	}
	s.DefaultArch = coordinator.AutoArch
	if nativeReadiness(devices, s)["ready"] != 2 {
		t.Error("Auto should include both architectures")
	}
	s.DefaultArch = ""
	if nativeReadiness(devices, s)["ready"] != 0 {
		t.Error("Do not count devices before selecting an architecture")
	}
}
