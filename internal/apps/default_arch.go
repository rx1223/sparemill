package apps

import (
	"path/filepath"
	"time"

	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/store"
)

func canAcceptVM(h deviceapi.DeviceSnapshot, arch string, cpu, mem int, docker bool) bool {
	return coordinator.MatchesArch(arch, h.Arch) && (!docker || h.Docker) &&
		h.State == "available" && h.CapacityKnown && h.CPUs >= cpu && h.MemoryMiB >= mem
}

// Prefer the pool with the most devices ready for this VM size, then the
// most devices reporting. When both pools are equally represented, use x64.
func recommendedArch(devices []deviceapi.DeviceSnapshot, cpus, memoryMiB int) string {
	return preferredArch(devices, cpus, memoryMiB, false)
}

func preferredArch(devices []deviceapi.DeviceSnapshot, cpus, memoryMiB int, docker bool) string {
	ready, online := map[string]int{}, map[string]int{}
	for _, d := range devices {
		if docker && !d.Docker || d.State == "unknown" || (d.Arch != "arm64" && d.Arch != "x64") {
			continue
		}
		online[d.Arch]++
		if d.State == "available" && d.CapacityKnown && d.CPUs >= cpus && d.MemoryMiB >= memoryMiB {
			ready[d.Arch]++
		}
	}
	best := ""
	for _, arch := range []string{"x64", "arm64"} {
		if ready[arch] > ready[best] || (ready[arch] == ready[best] && online[arch] > online[best]) {
			best = arch
		}
	}
	return best
}

func (c *control) saveSettings(s coordinator.Settings) error {
	if c.hub != nil {
		return c.hub.save(c, s)
	}
	return store.Save(filepath.Join(c.dir, "settings.json"), savedConfiguration{Settings: s, SchemaVersion: 1})
}

// DeviceReported runs after an authenticated heartbeat or claim. Remember
// the initial pool before generic jobs can be released to its runners.
func (c *control) DeviceReported() error {
	if !c.mu.TryRLock() {
		return nil
	}
	pending := c.engine != nil && c.settings.DefaultArch == ""
	c.mu.RUnlock()
	if !pending {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.suspended() || c.engine == nil || c.settings.DefaultArch != "" {
		return nil
	}
	if c.hub != nil {
		c.hub.poolGate.RLock()
		defer c.hub.poolGate.RUnlock()
	}
	s := c.settings
	s.DefaultArch = preferredArch(c.eligibleDevices(time.Now()), s.MinimumCPUs(), s.MemoryMiB, s.Docker)
	if s.DefaultArch == "" {
		return nil
	}
	if err := c.saveSettings(s); err != nil {
		c.record(err)
		return err
	}
	c.engine.SetDefaultArch(s.DefaultArch)
	c.settings = s
	return nil
}
