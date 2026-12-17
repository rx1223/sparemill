package apps

import (
	"fmt"

	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/localui"
)

func (c *control) MenuState() localui.MenuState {
	c.mu.RLock()
	defer c.mu.RUnlock()
	state := localui.MenuState{Role: "coordinator", Label: "等待连接仓库"}
	if c.engine == nil {
		return state
	}
	arch := c.settings.DefaultArch
	switch arch {
	case "":
		arch = "等待设备报告"
	case coordinator.AutoArch:
		arch = "自动选择架构"
	}
	state.Label = fmt.Sprintf("仓库 %s · %v", c.settings.Repository, arch)
	active := c.engine.Active()
	devices := len(c.reg.List())
	state.ActiveWork = active
	state.Detail = fmt.Sprintf("已配对 %d 台设备 · %d 项活动任务", devices, active)
	if c.hub != nil {
		repos, total := c.connections()
		state.ActiveWork = total
		if len(repos) > 1 {
			for _, repo := range repos {
				if repo.Selected {
					active = repo.Active
				}
			}
			state.Detail = fmt.Sprintf("已配对 %d 台设备 · 当前仓库 %d 项 · 所有仓库 %d 项", devices, active, total)
		}
	}
	return state
}
