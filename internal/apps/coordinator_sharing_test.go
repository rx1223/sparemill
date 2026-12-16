package apps

import (
	"bytes"
	"strings"
	"testing"

	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/localui"
	"github.com/rx1223/sparemill/internal/protocol"
)

func TestCoordinatorSmartSharing(t *testing.T) {
	cfg := coordinator.Settings{DefaultArch: "arm64", CPUs: 2, MemoryMiB: 4096}
	job := coordinator.QueueJob{Arch: "arm64", URL: "https://example.org/job"}
	hosts := []deviceapi.DeviceSnapshot{{
		ID: "mac", Name: "Design", Arch: "arm64", State: protocol.WaitingForLoad,
		Sharing: &protocol.Sharing{MaxCPUs: 6, MaxMemoryMiB: 32768, Reason: "cpu"},
	}}
	if nativeReadiness(hosts, cfg)["ready"] != 0 {
		t.Fatal("blocked host counted as available")
	}
	if _, target := queueAction(job, hosts, nil, cfg.CPUs, cfg.MemoryMiB); !strings.Contains(target, "#devices") {
		t.Fatal(target)
	}
	reason := queueReason(job, hosts, nil, cfg.CPUs, cfg.MemoryMiB)
	if !strings.Contains(reason, "等待设备负载恢复") || !strings.Contains(localui.EnglishMessage(reason), "Waiting for device load") {
		t.Fatal(reason)
	}
	for lang, want := range map[string]string{"en": "CPU load is high", "zh-CN": "CPU 负载较高"} {
		report := deviceReport(hosts, lang)["devices"].([]map[string]any)[0]
		if report["sharing_reason"] != want || report["sharing"] != hosts[0].Sharing {
			t.Fatal(report)
		}
	}
	var b bytes.Buffer
	if err := monitorPage.ExecuteTemplate(&b, "activity", activityView{Devices: deviceRows(hosts)}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"智能共享上限 6 vCPU · 32768 MiB", "CPU 负载较高", "0 vCPU · 0 MiB"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q", want)
		}
	}

	host := &hosts[0]
	host.State, host.CPUs, host.MemoryMiB, host.CapacityKnown = "available", 1, 4096, true
	host.Sharing.CPUs, host.Sharing.MemoryMiB = host.CPUs, host.MemoryMiB
	if nativeReadiness(hosts, cfg)["ready"] != 0 || !strings.Contains(queueReason(job, hosts, nil, cfg.CPUs, cfg.MemoryMiB), "余量不足") {
		t.Fatal("scheduler matched configured maximum instead of available capacity")
	}
	host.CPUs, host.Sharing.CPUs = 2, 2
	if nativeReadiness(hosts, cfg)["ready"] != 1 {
		t.Fatal("recovered capacity not counted")
	}
	if _, target := queueAction(job, hosts, nil, cfg.CPUs, cfg.MemoryMiB); target != job.URL {
		t.Fatal(target)
	}
	host.Sharing = nil
	if _, ok := deviceReport(hosts, "en")["devices"].([]map[string]any)[0]["sharing"]; ok {
		t.Fatal("legacy device advertised Smart Sharing")
	}
}

func TestSharingReasonLabels(t *testing.T) {
	for _, r := range []string{"cpu", "memory", "swap", "thermal", "activity", "recovery", "sampling", "unavailable"} {
		cn := localui.SharingReason(r)
		if cn == "" || localui.EnglishMessage(cn) == cn {
			t.Fatal(r)
		}
	}
	if localui.SharingReason("unrecognized") != "" {
		t.Fatal("unsupported reason leaked into the UI")
	}
}
