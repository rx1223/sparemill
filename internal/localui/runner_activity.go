package localui

import "fmt"

// RunnerActivity is the same local, per-host summary on the menu, CLI and
// panels. It never includes a team, repository, job or credential.
type RunnerActivity struct {
	Stage              string `json:"stage"`
	RunningCount       int    `json:"running_count"`
	MaxRunners         int    `json:"max_runners"`
	WarmVMs            int    `json:"warm_vms"`
	WarmReady          int    `json:"warm_ready"`
	WarmError          string `json:"warm_error,omitempty"`
	StartedAt          string `json:"started_at,omitempty"`
	ElapsedSeconds     int64  `json:"elapsed_seconds"`
	AllocatedCPU       int    `json:"allocated_cpu"`
	AllocatedMemoryMiB int    `json:"allocated_memory_mib"`
}

func (r RunnerActivity) Warming() int { return max(0, r.WarmVMs-r.WarmReady) }

func (r RunnerActivity) ElapsedLabel() string {
	s := r.ElapsedSeconds
	return fmt.Sprintf("%02d:%02d:%02d", s/3600, s/60%60, s%60)
}

func (r RunnerActivity) AllocatedMemoryLabel() string {
	if r.AllocatedMemoryMiB%1024 == 0 {
		return fmt.Sprintf("%d GiB", r.AllocatedMemoryMiB/1024)
	}
	return fmt.Sprintf("%d MiB", r.AllocatedMemoryMiB)
}
