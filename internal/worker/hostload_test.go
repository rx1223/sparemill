package worker

import (
	"runtime"
	"testing"
	"time"
)

func TestHostLoadCounters(t *testing.T) {
	a := hostCounters{at: time.Unix(1, 0), busy: 100, total: 200, swapBytes: 64 << 20,
		guests: map[string]guestUsage{"A/1": {seconds: 1, residentKiB: 1024}, "B/2": {seconds: 1}}}
	b := hostCounters{at: a.at.Add(3 * time.Second), busy: 300, total: 600, swapBytes: 192 << 20, pressure: 1, hot: true,
		guests: map[string]guestUsage{"A/1": {seconds: 7, residentKiB: 500 * 1024}, "B/3": {seconds: 50, residentKiB: 1024}}}
	if v := a.since(hostCounters{}, 8); v.CPUReady || v.SwapGrowthMiB != 0 {
		t.Fatal(v)
	}
	if v := b.since(a, 8); !v.CPUReady || v.CPU != 4 || v.VMCPU != 2 || v.VMResidentMiB != 501 || v.SwapGrowthMiB != 128 || v.Pressure != 1 || !v.Hot {
		t.Fatal(v)
	}
	b.swapBytes = 0
	b.guests["A/1"] = guestUsage{seconds: 77}
	if v := b.since(a, 8); v.SwapGrowthMiB != 0 || v.VMCPU != v.CPU {
		t.Fatal(v)
	}
	if v := a.since(b, 8); v.CPUReady {
		t.Fatal("rolled back", v)
	}
	b.at = a.at.Add(time.Hour)
	if v := b.since(a, 8); v.CPUReady {
		t.Fatal("stale", v)
	}
}

func TestHostLoadLive(t *testing.T) {
	if !smartSupported() {
		t.Skip("host sampling unavailable in this build")
	}
	s := hostSampler{dir: t.TempDir()}
	first, err := s.sample()
	if err != nil || first.CPUReady {
		t.Fatal(first, err)
	}
	// Darwin can cache host_statistics results for about a second.
	var next hostLoad
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
		next, err = s.sample()
		if err != nil || next.CPUReady {
			break
		}
	}
	if err != nil || !next.CPUReady || next.CPU < 0 || next.CPU > float64(runtime.NumCPU()) ||
		next.Pressure < 0 || next.Pressure > 2 || next.VMCPU != 0 || next.VMResidentMiB != 0 {
		t.Fatal(next, err)
	}
	t.Logf("CPU %.2f cores, pressure %d, swap growth %d MiB, hot %t", next.CPU, next.Pressure, next.SwapGrowthMiB, next.Hot)
}
