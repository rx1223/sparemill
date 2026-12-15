package apps

import (
	"bytes"
	"strings"
	"testing"

	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/deviceapi"
)

func TestQueueActionMatchesObservedBlock(t *testing.T) {
	host := deviceapi.DeviceSnapshot{ID: "a", Arch: "x64", State: "available", CapacityKnown: true, CPUs: 2, MemoryMiB: 4096}
	j := coordinator.QueueJob{Arch: "x64", URL: "https://github.com/acme/repo/actions/runs/8/job/3", WorkflowID: 7}
	for _, tc := range []struct {
		hosts []deviceapi.DeviceSnapshot
		url   string
	}{
		{nil, "/?invite_arch=x64#invite-devices"},
		{[]deviceapi.DeviceSnapshot{{Arch: "arm64", State: "available"}}, "/?invite_arch=x64#invite-devices"},
		{[]deviceapi.DeviceSnapshot{{Arch: "x64", State: "paused"}}, "/monitor?arch=x64#devices"},
		{[]deviceapi.DeviceSnapshot{host}, j.URL},
	} {
		if _, got := queueAction(j, tc.hosts, nil, 2, 3072); got != tc.url {
			t.Fatal(got)
		}
	}
	j.PolicyReason = "too many labels"
	if _, got := queueAction(j, nil, nil, 2, 3072); got != "/workflows/connect?id=7" {
		t.Fatal(got)
	}
}

func TestWorkflowPageShowsCopyAndExactGitHubEditor(t *testing.T) {
	host := deviceapi.DeviceSnapshot{Arch: "x64", State: "available", CapacityKnown: true, CPUs: 2, MemoryMiB: 4096}
	ready := readyPools([]deviceapi.DeviceSnapshot{host}, coordinator.Settings{CPUs: 2, MemoryMiB: 3072})
	job := coordinator.WorkflowJobPreview{Key: "test", Line: 9, Before: "    runs-on: ubuntu-latest", Prefix: "    runs-on: ", SourceArch: "x64"}
	row := workflowRow(job, "arm64", ready)
	if row.Suggested.Label != "sparemill" || row.Suggested.Arch != "arm64" || row.Suggested.Ready || len(row.Options) != 2 {
		t.Fatalf("repository default must stay selected while offline: %+v", row)
	}
	v := map[string]any{"Selected": true, "Review": coordinator.WorkflowReview{File: coordinator.WorkflowFile{ID: 7, Name: "Build", State: "active"}, ViewURL: "https://github.com/acme/repo/blob/main/build.yml", EditURL: "https://github.com/acme/repo/edit/main/build.yml"}, "Rows": []previewRow{row}}
	var out bytes.Buffer
	if err := workflowConnectPage.ExecuteTemplate(&out, "page", v); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"第 9 行", "    runs-on: sparemill</pre>", "    runs-on: sparemill-arm64", "/edit/main/build.yml#L9", "复制建议行", "原运行环境是 x64"} {
		if !strings.Contains(out.String(), s) {
			t.Fatal(s)
		}
	}
	if strings.Contains(out.String(), "route.yml@") {
		t.Fatal("smart route suggested without opt-in")
	}
	v["SmartExample"], v["SmartMatrix"] = smartWorkflow(false, false), smartWorkflow(false, true)
	out.Reset()
	if err := workflowConnectPage.ExecuteTemplate(&out, "page", v); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "route.yml@") != 2 || !strings.Contains(out.String(), "slots: 8") ||
		!strings.Contains(out.String(), "以下单行配置不使用智能兜底") {
		t.Fatal("smart examples should precede separate single-line alternatives")
	}
	job.PinnedArch = "x64"
	row = workflowRow(job, "arm64", ready)
	if row.Suggested.Label != "sparemill-x64" || !row.Suggested.Ready || len(row.Options) != 0 {
		t.Fatal(row)
	}
	job.PinnedArch = ""
	if unset := workflowRow(job, "", ready); unset.Suggested.Arch != "" || unset.Suggested.Label != "sparemill" {
		t.Fatal(unset)
	}
}

func TestAutoWorkflowAndSmokeReadiness(t *testing.T) {
	s := coordinator.Settings{DefaultArch: coordinator.AutoArch, CPUs: 2, MemoryMiB: 3072, Docker: true}
	for _, arch := range []string{"x64", "arm64"} {
		hosts := []deviceapi.DeviceSnapshot{{Arch: arch, State: "available", CPUs: 2, MemoryMiB: 3072, CapacityKnown: true}}
		job := coordinator.WorkflowJobPreview{SourceArch: "x64"}
		if workflowRow(job, s.DefaultArch, readyPools(hosts, s)).Suggested.Ready {
			t.Fatal("reported a device without Docker as ready")
		}
		if _, err := smokePool("auto", hosts, s); err == nil {
			t.Fatal("automatic smoke check ignored Docker requirement")
		}
		hosts[0].Docker = true
		ready := readyPools(hosts, s)
		row := workflowRow(job, s.DefaultArch, ready)
		if row.Suggested != (poolOption{coordinator.AutoArch, "sparemill", true}) || len(row.Options) != 2 {
			t.Fatalf("unexpected suggestion for %s: %+v", arch, row)
		}
		if pool, err := smokePool("auto", hosts, s); err != nil || pool != "sparemill" {
			t.Fatalf("unexpected automatic smoke label %q: %v", pool, err)
		}
		job.PinnedArch = "arm64"
		row = workflowRow(job, s.DefaultArch, ready)
		if row.Suggested.Label != "sparemill-arm64" || row.Suggested.Ready != (arch == "arm64") || len(row.Options) != 0 {
			t.Fatalf("pinned architecture lost: %+v", row)
		}
		if pool, err := smokePool("arm64", hosts, s); err != nil || pool != "local-ci-arm64" {
			t.Fatalf("unexpected explicit smoke label %q: %v", pool, err)
		}
	}
}
