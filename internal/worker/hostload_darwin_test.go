//go:build darwin && cgo

package worker

import "testing"

func TestHostLoadDarwinVMOwnership(t *testing.T) {
	guest := "localci-0123456789ab0123456789ab"
	raw := "139  3:03.78 65536 qemu -drive file=/vault/instances/" + guest + "/disk.img\n" +
		"140  0:00.55 2048 qemu -drive file=/vault/instances/" + guest + "2/disk.img\n" +
		"141  3:03.42 1024 qemu -drive file=/vault/instances/other/disk.img\n" +
		"142  3:88.12 1234 qemu -drive file=/vault/instances/" + guest + "/disk.img"
	rows := guestUsageFromPS(raw, []string{guest})
	if len(rows) != 1 || rows[guest+"/139"] != (guestUsage{seconds: 183.78, residentKiB: 65536}) {
		t.Fatal(rows)
	}
}
