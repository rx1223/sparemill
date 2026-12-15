package apps

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/protocol"
)

func TestJobDiagnosticsUsesOnlyFreshMatchableOffers(t *testing.T) {
	job := coordinator.QueueJob{Arch: "x64"}
	hosts := []deviceapi.DeviceSnapshot{
		{Name: "设计组", State: "available", Arch: "arm64", CapacityKnown: true, CPUs: 8, MemoryMiB: 8192},
		{Name: "美术组", State: "available", Arch: "x64", CapacityKnown: true, CPUs: 4, MemoryMiB: 2048},
		{Name: "旧设备", State: "unknown", Arch: "x64", CPUs: 8, MemoryMiB: 8192},
		{Name: "剪辑组", State: "paused", Arch: "x64"},
		{Name: "接线中", State: protocol.WaitingForPower, Arch: "x64"},
		{Name: "缺空间", State: protocol.WaitingForDisk, Arch: "x64"},
		{Name: "工作中", State: protocol.WaitingForIdle, Arch: "x64"},
		{Name: "明日再接", State: protocol.WaitingForSchedule, Arch: "x64"},
		{Name: "其他架构", State: protocol.WaitingForPower, Arch: "arm64"},
	}
	reason := queueReason(job, hosts, nil, 2, 4096)
	for _, want := range []string{"美术组 可提供 4 vCPU、2048 MiB", "2 台设备的架构不匹配", "缺少近期", "已暂停共享", "1 台架构匹配的设备正在等待外接电源", "1 台架构匹配的设备正在等待可用磁盘空间", "1 台架构匹配的设备正在等待电脑空闲", "1 台架构匹配的设备正在等待接单时段"} {
		if !strings.Contains(reason, want) {
			t.Errorf("missing %s in %s", want, reason)
		}
	}
	s := coordinator.Settings{CPUs: 2, MemoryMiB: 4096}
	if _, err := smokePool("auto", hosts[1:], s); err == nil {
		t.Fatal("auto offered stale or insufficient machine")
	}
	if pool, err := smokePool("auto", hosts, s); err != nil || pool != "local-ci-arm64" {
		t.Fatal(pool, err)
	}
	hosts[1].ID = "device"
	hosts[1].MemoryMiB = 4096
	reason = queueReason(job, hosts, map[string]coordinator.LeaseState{"device": {Arch: "x64", Busy: true}}, 2, 4096)
	if !strings.Contains(reason, "执行其他任务") || strings.Contains(reason, "满足规格") {
		t.Fatal(reason)
	}
}

func TestWholeFlowRequiresTheExactDeviceAndGitHubJob(t *testing.T) {
	now := time.Now()
	run := coordinator.SmokeRun{ID: "local", RunID: 42, JobID: 43, RunnerID: 18, LeaseID: "ours", Status: "completed", Conclusion: "success", JobStatus: "completed", JobConclusion: "success"}
	proof := deviceapi.LeaseEvidence{LeaseID: "ours", RunnerID: 18, DeviceName: "<design>", AcceptedAt: now, VMCreatedAt: now, VMDeletedAt: now}
	tests := []struct {
		name          string
		change        func(*coordinator.SmokeRun, *deviceapi.LeaseEvidence)
		matched, pass bool
	}{
		{"confirmed", func(*coordinator.SmokeRun, *deviceapi.LeaseEvidence) {}, true, true},
		{"other runner", func(_ *coordinator.SmokeRun, e *deviceapi.LeaseEvidence) { e.RunnerID++ }, true, false},
		{"other lease", func(_ *coordinator.SmokeRun, e *deviceapi.LeaseEvidence) { e.LeaseID = "other" }, true, false},
		{"lost receipt", func(_ *coordinator.SmokeRun, e *deviceapi.LeaseEvidence) { e.VMDeletedAt = time.Time{} }, true, false},
		{"missing creation", func(_ *coordinator.SmokeRun, e *deviceapi.LeaseEvidence) { e.VMCreatedAt = time.Time{} }, true, false},
		{"unrelated history", func(*coordinator.SmokeRun, *deviceapi.LeaseEvidence) {}, false, false},
		{"failed job but purged", func(r *coordinator.SmokeRun, _ *deviceapi.LeaseEvidence) { r.JobConclusion = "failure" }, true, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r, e := run, proof
			tc.change(&r, &e)
			v := smokeResults(r, e, tc.matched)
			if (v.Label == "全程通过") != tc.pass {
				t.Fatal(v.Label)
			}
			var b bytes.Buffer
			err := monitorPage.ExecuteTemplate(&b, "activity", activityView{Smoke: v})
			if err != nil || strings.Contains(b.String(), "<design>") {
				t.Fatal("unsafe or invalid template", err)
			}
			if r.JobConclusion == "failure" && !(strings.Contains(b.String(), "第一次运行") && strings.Contains(b.String(), `href="/jobs"`)) {
				t.Fatal("a failed first attempt should link to the rerun history")
			}
		})
	}
}

func TestSizedJobUsesItsOwnRequirementsInQueue(t *testing.T) {
	job := coordinator.QueueJob{Arch: "arm64", CPUs: 4, MemoryMiB: 8192, URL: "https://github.com/example/repo/actions/runs/2/job/3"}
	host := deviceapi.DeviceSnapshot{ID: "paired", Name: "Design Mac", Arch: "arm64", State: "available", CapacityKnown: true, CPUs: 8, MemoryMiB: 6144}
	reason := queueReason(job, []deviceapi.DeviceSnapshot{host}, nil, 2, 3072)
	if !strings.Contains(reason, "8192") || !strings.Contains(reason, "6144") {
		t.Fatalf("missing size shortfall: %q", reason)
	}
	if _, url := queueAction(job, []deviceapi.DeviceSnapshot{host}, nil, 2, 3072); url == job.URL {
		t.Fatal("undersized host reported as ready")
	}
	host.MemoryMiB = 8192
	if _, url := queueAction(job, []deviceapi.DeviceSnapshot{host}, nil, 2, 3072); url != job.URL {
		t.Fatal("exact-size host not eligible")
	}
}
