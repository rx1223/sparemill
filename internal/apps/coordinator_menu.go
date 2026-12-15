package apps

import (
	"fmt"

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
	if arch == "" {
		arch = "等待设备报告"
	}
	state.Label = fmt.Sprintf("仓库 %s · %v", c.settings.Repository, arch)
	active := c.engine.Active()
	if c.hub != nil {
		_, active = c.connections()
	}
	state.Detail = fmt.Sprintf("已配对 %d 台设备 · %d 个运行中租约", len(c.reg.List()), active)
	return state
}
