package apps

import (
	"time"

	"github.com/rx1223/sparemill/internal/localui"
	"github.com/rx1223/sparemill/internal/worker"
)

func (p runnerPrefs) localActivity(phase string, status worker.Status, now time.Time) localui.RunnerActivity {
	v := localRunnerActivity(phase, status, now)
	v.MaxRunners = p.Resources.Limit()
	return v
}

// Count only live Runner listeners. Time starts at the oldest live listener;
// resource totals also account for guests in setup and cleanup.
func localRunnerActivity(phase string, status worker.Status, now time.Time) localui.RunnerActivity {
	v := localui.RunnerActivity{Stage: "idle", MaxRunners: 1}
	if phase == "share" || phase == "drain" {
		v.WarmVMs, v.WarmReady = status.WarmVMs, status.WarmReady
		if status.WarmVMs > 0 {
			v.AllocatedCPU, v.AllocatedMemoryMiB = status.AllocatedCPUs, status.AllocatedMemoryMiB
		}
		// Expose only stable reason codes, never host or VM diagnostics.
		switch status.WarmError {
		case "image", "capacity":
			v.WarmError = status.WarmError
		}
	}
	if phase == "drain" && status.WarmVMs > 0 && status.WarmVMs == status.ActiveVMs {
		v.Stage = "cleaning"
		return v
	}
	if phase == "recover" || (phase == "share" || phase == "drain") && status.State == "cleanup" {
		v.Stage = "cleaning"
		return v
	}
	if (phase != "share" && phase != "drain") || status.State != "working" {
		return v
	}
	v.AllocatedCPU, v.AllocatedMemoryMiB = status.AllocatedCPUs, status.AllocatedMemoryMiB
	v.Stage = "preparing"
	if start := status.RunnerStartedAt; !start.IsZero() {
		v.Stage, v.RunningCount = "running", max(1, status.RunningCount)
		v.StartedAt = start.UTC().Format(time.RFC3339Nano)
		v.ElapsedSeconds = max(0, int64(now.Sub(start)/time.Second))
	}
	return v
}
