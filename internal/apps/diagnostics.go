package apps

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/localui"
	"github.com/rx1223/sparemill/internal/protocol"
)

type deviceRow struct {
	ID, Name, Arch, Status, Capacity, LastSeen string
	SharingLimit, SharingReason                string
}
type jobRow struct {
	Arch                                         string
	CPUs, MemoryMiB                              int
	ActionLabel, ActionURL                       string
	Branch, Event                                string
	ID                                           int64
	Name, Workflow, URL, Labels, Created, Reason string
}
type activityView struct {
	DeviceArch                               string
	Repo                                     string
	PolicyWarning                            string
	Jobs                                     []jobRow
	Devices                                  []deviceRow
	Observed, Branch, QueueError, SmokeError string
	CPU, Memory, Active                      int
	Truncated                                bool
	Smoke                                    *smokeView
}

func (p runnerPool) queueGuidance(j coordinator.QueueJob, eligible []deviceapi.DeviceSnapshot, leases map[string]coordinator.LeaseState, cpu, mem int) (reason, label, target string) {
	if p.ID != allDevices && len(eligible) == 0 && (j.PolicyReason == "" || j.NeedsDefaultArch()) {
		return errPoolEmpty.Error(), "管理 Runner 池", "/#runner-pools"
	}
	reason = queueReason(j, eligible, leases, cpu, mem)
	label, target = queueAction(j, eligible, leases, cpu, mem)
	if p.ID != allDevices && strings.HasSuffix(target, "#invite-devices") {
		label, target = "管理 Runner 池", "/#runner-pools"
	}
	return
}

// The Runner reports CPU and memory remaining after all local VMs, including
// those from other Coordinators. Only check the lease count here. Older
// reports have no MaxRunners and describe a single slot.
func fullHost(h deviceapi.DeviceSnapshot, leases map[string]coordinator.LeaseState) (coordinator.LeaseState, bool) {
	l, ok := leases[h.ID]
	return l, ok && max(1, l.Occupied) >= max(1, h.MaxRunners)
}

func archLabel(arch string) string {
	if arch == coordinator.AutoArch {
		return "ARM64/x64"
	}
	return arch
}

// Report only facts about local capacity. GitHub routes jobs, so a preparing VM
// cannot be attributed to a queued job until GitHub reports its actual runner.
func queueReason(job coordinator.QueueJob, hosts []deviceapi.DeviceSnapshot, leases map[string]coordinator.LeaseState, cpus, memory int) string {
	if job.CPUs > 0 {
		cpus, memory = job.CPUs, job.MemoryMiB
	}
	if job.PolicyReason != "" {
		return job.PolicyReason
	}
	if len(hosts) == 0 {
		return "还没有配对设备。"
	}
	var ready, preparing, busy, small, wrongArch, noDocker, paused, unknown, other int
	blocked := make(map[string]int)
	var shortfalls []string
	for _, h := range hosts {
		matches := coordinator.MatchesArch(job.Arch, h.Arch)
		if l, full := fullHost(h, leases); full && (matches || coordinator.MatchesArch(job.Arch, l.Arch)) {
			if l.Busy {
				busy++
			} else if l.Retiring {
				other++
			} else {
				preparing++
			}
			continue
		}
		switch h.State {
		case "unknown", "":
			unknown++
			continue
		case "paused":
			paused++
			continue
		case protocol.WaitingForPower, protocol.WaitingForDisk, protocol.WaitingForIdle, protocol.WaitingForSchedule, protocol.WaitingForLoad:
			if !matches {
				wrongArch++
			} else {
				blocked[h.State]++
			}
			continue
		case "available":
		default:
			other++
			continue
		}
		if !matches {
			if h.Arch == "" {
				unknown++
			} else {
				wrongArch++
			}
			continue
		}
		if job.Docker && !h.Docker {
			noDocker++
			continue
		}
		if !h.CapacityKnown {
			unknown++
			continue
		}
		if h.CPUs >= cpus && h.MemoryMiB >= memory {
			ready++
			continue
		}
		small++
		if len(shortfalls) < 2 {
			shortfalls = append(shortfalls, fmt.Sprintf("%s 可提供 %d vCPU、%d MiB", h.Name, h.CPUs, h.MemoryMiB))
		}
	}
	if ready > 0 {
		return fmt.Sprintf("有 %d 台 %s 设备报告的余量满足规格。GitHub 仍显示排队，等待下一次领取和分派。", ready, archLabel(job.Arch))
	}
	var reasons []string
	if preparing > 0 {
		reasons = append(reasons, fmt.Sprintf("%d 台架构匹配的设备已取得租约，尚未观测到 GitHub job 开始", preparing))
	}
	if busy > 0 {
		reasons = append(reasons, fmt.Sprintf("%d 台架构匹配的设备正在执行其他任务", busy))
	}
	if small > 0 {
		reasons = append(reasons, fmt.Sprintf("需要 %d vCPU、%d MiB，%d 台架构匹配的设备余量不足（%s）", cpus, memory, small, strings.Join(shortfalls, "，")))
	}
	if wrongArch > 0 {
		reasons = append(reasons, fmt.Sprintf("需要 %s，%d 台设备的架构不匹配", archLabel(job.Arch), wrongArch))
	}
	if noDocker > 0 {
		reasons = append(reasons, fmt.Sprintf("%d 台架构匹配的设备不支持 Docker，请升级 Runner", noDocker))
	}
	for _, state := range []string{protocol.WaitingForPower, protocol.WaitingForDisk, protocol.WaitingForIdle, protocol.WaitingForSchedule, protocol.WaitingForLoad} {
		if blocked[state] > 0 {
			reasons = append(reasons, fmt.Sprintf("%d 台架构匹配的设备正在%s", blocked[state], deviceStateNames[state]))
		}
	}
	if paused > 0 {
		reasons = append(reasons, fmt.Sprintf("%d 台设备已暂停共享", paused))
	}
	if other > 0 {
		reasons = append(reasons, fmt.Sprintf("%d 台设备正在处理任务、回收或暂不可接单", other))
	}
	if unknown > 0 {
		reasons = append(reasons, fmt.Sprintf("%d 台设备缺少近期可用容量报告", unknown))
	}
	return strings.Join(reasons, "；") + "。"
}

var deviceStateNames = map[string]string{
	"available": "可接单", "paused": "已暂停", "busy": "处理中",
	"draining": "停止接新单", "recovering": "正在回收", "error": "需要检查",
	protocol.WaitingForPower: "等待外接电源", protocol.WaitingForDisk: "等待可用磁盘空间",
	protocol.WaitingForIdle: "等待电脑空闲", protocol.WaitingForSchedule: "等待接单时段",
	protocol.WaitingForLoad: "等待设备负载恢复",
}

func deviceRows(hosts []deviceapi.DeviceSnapshot) []deviceRow {
	rows := make([]deviceRow, 0, len(hosts))
	for _, h := range hosts {
		status := deviceStateNames[h.State]
		if status == "" {
			status = "状态未知"
		}
		capacity := "—"
		if h.State == "available" && h.CapacityKnown {
			capacity = fmt.Sprintf("%d vCPU · %d MiB", h.CPUs, h.MemoryMiB)
		}
		arch := h.Arch
		if arch == "" {
			arch = "—"
		}
		row := deviceRow{ID: h.ID, Name: h.Name, Arch: arch, Status: status, Capacity: capacity, LastSeen: stamp(h.LastSeen)}
		if s := h.Sharing; s != nil {
			row.SharingLimit = fmt.Sprintf("%d vCPU · %d MiB", s.MaxCPUs, s.MaxMemoryMiB)
			row.SharingReason = localui.SharingReason(s.Reason)
			if h.State == protocol.WaitingForLoad {
				row.Capacity = "0 vCPU · 0 MiB"
			}
		}
		rows = append(rows, row)
	}
	slices.SortStableFunc(rows, func(a, b deviceRow) int { return strings.Compare(a.Name, b.Name) })
	return rows
}
func stamp(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.Local().Format("01-02 15:04:05 MST")
}
func smokePool(choice string, hosts []deviceapi.DeviceSnapshot, s coordinator.Settings) (string, error) {
	if choice == "arm64" || choice == "x64" {
		return "local-ci-" + choice, nil
	}
	if choice != "auto" {
		return "", fmt.Errorf("请选择可用的设备架构")
	}
	for _, h := range hosts {
		if canAcceptVM(h, coordinator.AutoArch, s.MinimumCPUs(), s.MemoryMiB, s.Docker) {
			// Exercise the repository policy without pinning the first reporting host.
			if s.DefaultArch == coordinator.AutoArch {
				return "sparemill", nil
			}
			return "local-ci-" + h.Arch, nil
		}
	}
	return "", fmt.Errorf("尚无报告可用且满足规格的设备。请先打开共享，或选定架构提交测试并观察排队原因")
}
