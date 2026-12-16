package localui

// SharingReason maps a coarse, validated reason to the same label on both
// devices. Never echo a device-supplied description to a Coordinator.
func SharingReason(reason string) string {
	switch reason {
	case "cpu":
		return "CPU 负载较高"
	case "memory":
		return "内存压力较大"
	case "swap":
		return "交换空间用量上升"
	case "thermal":
		return "设备温度较高"
	case "activity":
		return "用户近期有操作"
	case "recovery":
		return "等待系统负载稳定"
	case "sampling":
		return "正在测量设备负载"
	case "unavailable":
		return "暂时无法读取设备负载"
	}
	return ""
}
