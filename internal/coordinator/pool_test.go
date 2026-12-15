package coordinator

import (
	"strconv"
	"testing"
)

func TestPoolResourceLabels(t *testing.T) {
	for label, want := range map[string]poolSpec{
		"sparemill":               {Key: "sparemill"},
		"SpareMill-ARM64":         {Key: "arm64", Arch: "arm64"},
		"LOCAL-CI-X64":            {Key: "x64", Arch: "x64"},
		"sparemill-4cpu-8gib":     {Key: "sparemill-4cpu-8gib", CPUs: 4, MemoryMiB: 8192},
		"sparemill-X64-3cpu-1GiB": {Key: "sparemill-x64-3cpu-1gib", Arch: "x64", CPUs: 3, MemoryMiB: 1024},
	} {
		got, ok := parsePoolLabel(label)
		if !ok || got != want {
			t.Errorf("%q: got %+v, want %+v", label, got, want)
		}
	}
	for _, label := range []string{"", "x64", "sparemill-auto", "sparemill-auto-4cpu-8gib", "sparemill-", "sparemill-01cpu-2gib", "sparemill-2cpu-0gib", "sparemill-+2cpu-1gib", "sparemill-2cpu-2gb", "sparemill-2cpu", "sparemill-2cpu-2gib-x64", "local-ci-2cpu-2gib", "sparemill-4cpu-" + strconv.FormatUint(^uint64(0), 10) + "gib"} {
		if _, ok := parsePoolLabel(label); ok {
			t.Errorf("accepted invalid label %q", label)
		}
	}
}
