package worker

import (
	"testing"

	"github.com/rx1223/sparemill/internal/protocol"
)

func TestSpareVMEstimateTracksActualAdmission(t *testing.T) {
	cfg := Resources{ReserveCPUs: 4, ReserveMemoryMiB: 32768, MaxRunners: 4}
	used := Status{State: "working", OfferState: protocol.WaitingForDisk, ActiveVMs: 2, AllocatedCPUs: 4, AllocatedMemoryMiB: 6144}
	for _, tc := range []struct {
		free uint64
		want int
	}{
		{40 * gib, 0}, {65*gib - 1, 0}, {65 * gib, 1}, {150 * gib, 1},
	} {
		v := estimateCapacity(10, 65536, 20000, cfg, used, tc.free, true)
		if v.Active != 2 || v.Additional != tc.want || v.OfferState != protocol.WaitingForDisk || v.DiskRequiredGiB != 65 || (v.Additional == 0 && v.Limit == "disk") != (diskAdmissionFor(tc.free, 2).State == protocol.WaitingForDisk) {
			t.Fatal(v)
		}
	}
	if got := estimateCapacity(10, 65536, 20000, cfg, used, 0, false); got.DiskKnown || got.Additional != 0 || got.Limit != "unavailable" {
		t.Fatal(got)
	}
	for _, tc := range []struct {
		limit, mem, cpus, disk, n int
		reason                    string
	}{
		{4, 20000, 10, 48, 2, "disk"}, {1, 20000, 10, 120, 1, "parallel"}, {4, 7167, 10, 120, 1, "memory"},
		{4, 7168, 10, 120, 2, "memory"}, {4, 20000, 5, 120, 0, "cpu"}, {4, 20000, 12, 120, 4, "parallel"},
	} {
		cfg.MaxRunners = tc.limit
		got := estimateCapacity(tc.cpus, 65536, tc.mem, cfg, Status{}, uint64(tc.disk)*gib, true)
		if got.Additional != tc.n || got.Limit != tc.reason {
			t.Errorf("%+v: %+v", tc, got)
		}
	}
}
