package coordinator

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/githubapp"
)

// The variable is only a signal. Never evaluate its value as an arbitrary
// runner label, array or runner group. Missing and unknown signals stay local.
const hostedChoice = "vars.SPAREMILL_HOSTED == 'arm64' && 'ubuntu-24.04-arm' || vars.SPAREMILL_HOSTED == 'x64' && 'ubuntu-24.04' || 'sparemill'"
const HostedRunsOn = "runs-on: ${{ " + hostedChoice + " }}"
const hostedVariable = "SPAREMILL_HOSTED"
const hostedPath = "/actions/variables/" + hostedVariable

var (
	errHostedScope    = errors.New("无法同步 SPAREMILL_HOSTED。请检查网络和 GitHub App 或 PAT 的 Variables 读写权限。同步失败时 GitHub 保留上次的值。")
	errHostedConflict = errors.New("SPAREMILL_HOSTED 已有其他用途，余力未覆盖该变量")
)

type HostedStatus struct {
	Enabled   bool      `json:"enabled"`
	RunsOn    string    `json:"runs_on"`
	Target    string    `json:"target"`
	Error     string    `json:"error"`
	CheckedAt time.Time `json:"checked_at,omitempty"`
}

type hostedWriter struct {
	mu     sync.Mutex
	source *githubapp.Source
	client *githubAPI
	status atomic.Pointer[HostedStatus]
}

func (c *Coordinator) HostedStatus() HostedStatus {
	if v := c.hosted.status.Load(); v != nil {
		return *v
	}
	return HostedStatus{Enabled: c.settings.HostedFallback, RunsOn: HostedRunsOn}
}

func (c *Coordinator) hostedTarget(devices []deviceapi.DeviceSnapshot) string {
	c.claimMu.Lock()
	arch := c.settings.DefaultArch
	c.claimMu.Unlock()
	if !ValidArchPolicy(arch) || c.settings.CPUs > 2 || c.settings.MemoryMiB > 8192 {
		return "local"
	}
	for _, d := range devices {
		if d.State != "available" || !d.CapacityKnown || d.CPUs < c.settings.MinimumCPUs() || d.MemoryMiB < c.settings.MemoryMiB || (c.settings.Docker && !d.Docker) {
			continue
		}
		if MatchesArch(arch, d.Arch) {
			return "local"
		}
	}
	if arch == "arm64" {
		return "arm64"
	}
	// Auto accepts either native architecture. Use the standard GitHub x64
	// target only when the repository opted in and neither is available.
	return "x64"
}

// Rotate the scoped variable token with the installation key, independent of
// the scheduler's own narrowly scoped Actions token and its rate-limit state.
func (c *Coordinator) variableAPI() (*githubAPI, error) {
	g := &c.api
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.appErr != nil {
		return nil, g.appErr
	}
	if g.app == nil {
		return g, nil
	}
	s, ok := g.app.(*githubapp.Source)
	if !ok {
		return nil, errHostedScope
	}
	if c.hosted.source != s {
		c.hosted.source = s
		c.hosted.client = &githubAPI{base: g.base, client: g.client, app: s.VariableSource()}
	}
	return c.hosted.client, nil
}

type hostedValue struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

func (c *Coordinator) writeRoute(ctx context.Context, value string, verifyWrite bool) (err error) {
	c.hosted.mu.Lock()
	defer c.hosted.mu.Unlock()
	status := c.HostedStatus()
	defer func() {
		status.CheckedAt = c.clock().UTC()
		status.Error = ""
		if err != nil {
			if !errors.Is(err, errHostedConflict) {
				err = errHostedScope
			}
			status.Error = err.Error()
		} else {
			status.Target = value
		}
		c.hosted.status.Store(&status)
	}()
	if _, err = c.privateBranch(ctx, true); err != nil {
		return err
	}
	api, err := c.variableAPI()
	if err != nil {
		return err
	}
	var current hostedValue
	err = api.request(ctx, "GET", hostedPath, nil, &current)
	next := hostedValue{hostedVariable, value}
	if errors.Is(err, apiStatus(404)) {
		return api.request(ctx, "POST", "/actions/variables", next, nil)
	}
	if err != nil {
		return err
	}
	if current.Name != hostedVariable || (current.Value != "local" && current.Value != "arm64" && current.Value != "x64") {
		return errHostedConflict
	}
	if current.Value == value && !verifyWrite {
		return nil
	}
	return api.request(ctx, "PATCH", hostedPath, next, nil)
}

// Validate write access before saving the opt-in. Never publish a paid route
// until the settings save succeeds. Turning off must reset GitHub first.
func (c *Coordinator) ResetHosted(ctx context.Context) error {
	return c.writeRoute(ctx, "local", true)
}

// Wait for two consecutive observations before publishing a paid route. A
// restart also gets a grace period for the first employee heartbeats.
func (c *Coordinator) MaintainHosted(ctx context.Context, devices func(time.Time) []deviceapi.DeviceSnapshot) {
	if !c.settings.HostedFallback {
		return
	}
	defer func() {
		status := c.HostedStatus()
		if status.Target == "local" && status.Error == "" {
			return
		}
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = c.writeRoute(cleanup, "local", false)
	}()
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	c.monitorRoutes(ctx, devices, tick.C)
}

func (c *Coordinator) monitorRoutes(ctx context.Context, devices func(time.Time) []deviceapi.DeviceSnapshot, ticks <-chan time.Time) {
	previous := ""
	for ctx.Err() == nil {
		target := c.hostedTarget(devices(c.clock()))
		if target != "local" && previous != target {
			previous = target
			target = "local"
		} else {
			previous = target
		}
		status := c.HostedStatus()
		if status.Target != target || c.clock().Sub(status.CheckedAt) >= 5*time.Minute || status.Error != "" {
			call, cancel := context.WithTimeout(ctx, 12*time.Second)
			_ = c.writeRoute(call, target, false)
			cancel()
		}
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		}
	}
}
