package apps

import (
	"strings"
	"testing"

	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/deviceapi"
)

func TestQueueGuidanceChecksRemainingSlotsCapacityAndDocker(t *testing.T) {
	job := coordinator.QueueJob{Arch: "arm64", CPUs: 4, MemoryMiB: 8192, Docker: true, URL: "https://github.com/example/project/actions/runs/1/job/2"}
	h := deviceapi.DeviceSnapshot{ID: "mac", Name: "Mac", Arch: "arm64", State: "available", Docker: true, MaxRunners: 2, CapacityKnown: true, CPUs: 4, MemoryMiB: 8192}
	l := coordinator.LeaseState{Arch: "arm64", Busy: true, Occupied: 1}
	check := func(want string, ready bool) {
		t.Helper()
		reason, _, action := (runnerPool{ID: allDevices}).queueGuidance(job, []deviceapi.DeviceSnapshot{h}, map[string]coordinator.LeaseState{h.ID: l}, 2, 3072)
		if !strings.Contains(reason, want) || (action == job.URL) != ready {
			t.Fatalf("reason=%q action=%q, want %q ready=%t", reason, action, want, ready)
		}
	}
	check("满足规格", true) // The reported capacity already excludes the first VM.
	h.MemoryMiB--
	check("8191 MiB", false)
	h.MemoryMiB++
	h.CPUs--
	check("3 vCPU", false)
	h.CPUs++
	h.Docker = false
	check("不支持 Docker", false)
	job.Docker = false
	check("满足规格", true)
	h.MaxRunners = 0 // Old Runners offer a single slot.
	check("正在执行其他任务", false)
	h.MaxRunners = 2
	l.Occupied = 2
	check("正在执行其他任务", false)
	l.Busy = false
	check("尚未观测到", false)
	l.Retiring = true
	check("回收", false)
}

func TestAutoQueueGuidanceUsesBothArchitectures(t *testing.T) {
	job := coordinator.QueueJob{Arch: coordinator.AutoArch, CPUs: 4, MemoryMiB: 8192, Docker: true, URL: "https://github.com/example/project/actions/runs/1/job/2"}
	arm := deviceapi.DeviceSnapshot{ID: "arm", Arch: "arm64", State: "available", Docker: true, CapacityKnown: true, CPUs: 4, MemoryMiB: 8192}
	x64 := arm
	x64.ID, x64.Arch = "intel", "x64"
	hosts := []deviceapi.DeviceSnapshot{arm, x64}
	leases := map[string]coordinator.LeaseState{}
	pool := runnerPool{ID: allDevices}
	check := func(want, target string) {
		t.Helper()
		reason, label, action := pool.queueGuidance(job, hosts, leases, 2, 3072)
		if !strings.Contains(reason, want) || action != target || strings.Contains(label, "auto") {
			t.Fatalf("got %q %q %q, want %q %q", reason, label, action, want, target)
		}
	}
	check("2 台 ARM64/x64", job.URL)
	leases[arm.ID] = coordinator.LeaseState{Arch: "arm64", Busy: true}
	check("1 台 ARM64/x64", job.URL)
	hosts[1].MemoryMiB--
	check("余量不足", "/monitor#devices")
	hosts[1].MemoryMiB++
	hosts[1].Docker = false
	check("不支持 Docker", "/monitor#devices")
	hosts = nil
	check("还没有配对", "/#invite-devices")
	pool.ID = "team"
	check(errPoolEmpty.Error(), "/#runner-pools")
	hosts = []deviceapi.DeviceSnapshot{{Arch: "unknown", State: "available"}}
	check("架构不匹配", "/#runner-pools")
}
