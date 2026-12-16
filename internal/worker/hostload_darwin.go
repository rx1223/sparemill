//go:build darwin && cgo

package worker

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework Foundation
#import <Foundation/Foundation.h>
#include <libproc.h>
#include <mach/mach.h>
#include <sys/sysctl.h>

typedef struct {
    uint64_t busy, total, swap;
    int pressure, hot;
} sm_counters;

static int sm_read_host(sm_counters *out) {
    host_cpu_load_info_data_t cpu;
    mach_msg_type_number_t count = HOST_CPU_LOAD_INFO_COUNT;
    host_t port = mach_host_self();
    kern_return_t result = host_statistics(port, HOST_CPU_LOAD_INFO, (host_info_t)&cpu, &count);
    mach_port_deallocate(mach_task_self(), port);
    if (result != KERN_SUCCESS || count != HOST_CPU_LOAD_INFO_COUNT) return 0;
    out->busy = (uint64_t)cpu.cpu_ticks[CPU_STATE_USER] +
        cpu.cpu_ticks[CPU_STATE_SYSTEM] + cpu.cpu_ticks[CPU_STATE_NICE];
    out->total = out->busy + cpu.cpu_ticks[CPU_STATE_IDLE];

    struct xsw_usage swap;
    size_t n = sizeof(swap);
    if (sysctlbyname("vm.swapusage", &swap, &n, NULL, 0) || n != sizeof(swap)) return 0;
    out->swap = swap.xsu_used;
    int pressure;
    n = sizeof(pressure);
    if (sysctlbyname("kern.memorystatus_vm_pressure_level", &pressure, &n, NULL, 0)
            || n != sizeof(pressure)) return 0;
    if (pressure & DISPATCH_MEMORYPRESSURE_CRITICAL) out->pressure = 2;
    else if (pressure & DISPATCH_MEMORYPRESSURE_WARN) out->pressure = 1;
    else if (pressure != DISPATCH_MEMORYPRESSURE_NORMAL) return 0;
    @autoreleasepool {
        out->hot = [NSProcessInfo processInfo].thermalState >= NSProcessInfoThermalStateSerious;
    }
    return 1;
}

// Only pass actual Multipass QEMU PIDs across this boundary. The daemon
// starts VMs as root, so proc_pid_rusage cannot read their counters as
// an ordinary user. The system ps utility can report them by PID.
static int sm_qemu_pids(int *out, int limit) {
    pid_t pids[2048];
    int n = proc_listpids(PROC_UID_ONLY, 0, pids, sizeof(pids));
    char path[PROC_PIDPATHINFO_MAXSIZE];
    int count = 0;
    for (int i = 0; i < n/(int)sizeof(pid_t) && count < limit; ++i) {
        if (proc_pidpath(pids[i], path, sizeof(path)) <= 0) continue;
        if (!strcmp(path, "/Library/Application Support/com.canonical.multipass/bin/qemu-system-aarch64")
            || !strcmp(path, "/Library/Application Support/com.canonical.multipass/bin/qemu-system-x86_64"))
            out[count++] = pids[i];
    }
    return count;
}
*/
import "C"

import (
	"context"
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

func smartSupported() bool { return true }

func readHostCounters(dir string) (hostCounters, error) {
	var c C.sm_counters
	if C.sm_read_host(&c) == 0 {
		return hostCounters{}, errors.New("host load counters unavailable")
	}
	return hostCounters{at: time.Now(), busy: uint64(c.busy), total: uint64(c.total),
		swapBytes: uint64(c.swap), pressure: int(c.pressure), hot: c.hot != 0, guests: darwinGuests(dir)}, nil
}

func darwinGuests(dir string) map[string]guestUsage {
	if dir == "" {
		return nil
	}
	var names []string
	for n := range protocol.MaxSlots {
		var vm intent
		path := (multipass{dir: slotDir(dir, n)}).journal()
		if store.Load(path, &vm) == nil && vmName.MatchString(vm.Name) && vmMarker.MatchString(vm.Marker) {
			names = append(names, vm.Name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	var ids [32]C.int
	count := int(C.sm_qemu_pids(&ids[0], C.int(len(ids))))
	if count == 0 {
		return nil
	}
	pids := make([]string, 0, count)
	for _, pid := range ids[:count] {
		pids = append(pids, strconv.Itoa(int(pid)))
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	// Inspect only the known hypervisors. Never persist or log arguments.
	cmd := exec.CommandContext(ctx, "/bin/ps", "-ww", "-p", strings.Join(pids, ","), "-o", "pid=,time=,rss=,command=")
	cmd.Env = []string{"LC_ALL=C"}
	raw, err := cmd.Output()
	if err != nil {
		return nil
	}
	return guestUsageFromPS(string(raw), names)
}

func guestUsageFromPS(raw string, names []string) map[string]guestUsage {
	guests := make(map[string]guestUsage)
	for _, line := range strings.Split(raw, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		mins, secs, ok := strings.Cut(f[1], ":") // Darwin ps time is minutes:seconds.centiseconds.
		min, errMin := strconv.ParseUint(mins, 10, 32)
		sec, errSec := strconv.ParseFloat(secs, 64)
		rss, errRSS := strconv.ParseUint(f[2], 10, 48)
		if !ok || errMin != nil || errSec != nil || errRSS != nil || sec < 0 || sec >= 60 {
			continue
		}
		for _, name := range names {
			// A QEMU process may belong to a non-SpareMill VM. Require an
			// exact instance-directory component matching this profile.
			if strings.Contains(line, "/instances/"+name+"/") {
				guests[name+"/"+f[0]] = guestUsage{seconds: float64(min)*60 + sec, residentKiB: rss}
				break
			}
		}
	}
	return guests
}
