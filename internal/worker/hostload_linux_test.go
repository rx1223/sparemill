package worker

import "testing"

func TestHostLoadProc(t *testing.T) {
	cpu := "cpu  40 10 20 100 20 5 3 2 18 3\ncpu0 1"
	memory := "SwapTotal: 16384 kB\nSwapFree:  8192 kB\n"
	s, err := linuxCounters(cpu, memory, "some avg10=8.0\nfull avg10=1.5 avg60=0.3\n")
	if err != nil || s.busy != 80 || s.total != 200 || s.swapBytes != 8<<20 || s.pressure != 1 {
		t.Fatal(s, err)
	}
	if _, err := linuxCounters(cpu, "", ""); err == nil {
		t.Fatal("accepted missing swap counters")
	}
	if _, err := linuxCounters("cpu x", memory, ""); err == nil {
		t.Fatal("accepted invalid CPU counters")
	}
}
