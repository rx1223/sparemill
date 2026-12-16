package worker

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"time"
)

func smartSupported() bool { return true }

func readHostCounters(_ string) (hostCounters, error) {
	cpu, err := os.ReadFile("/proc/stat")
	if err != nil {
		return hostCounters{}, err
	}
	memory, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return hostCounters{}, err
	}
	pressure, _ := os.ReadFile("/proc/pressure/memory") // Optional kernel PSI support.
	return linuxCounters(string(cpu), string(memory), string(pressure))
}

func linuxCounters(cpu, memory, pressure string) (hostCounters, error) {
	bad := errors.New("invalid host load counters")
	c := hostCounters{at: time.Now()}
	line, _, _ := strings.Cut(cpu, "\n")
	fields := strings.Fields(line)
	if len(fields) < 9 || fields[0] != "cpu" {
		return hostCounters{}, bad
	}
	// Ignore guest/guest_nice: already included in user/nice. Count
	// steal as unavailable and leave idle and iowait out of CPU demand.
	for i, v := range fields[1:9] {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return hostCounters{}, bad
		}
		c.total += n
		if i != 3 && i != 4 {
			c.busy += n
		}
	}
	var used [2]uint64
	var found int
	for _, line := range strings.Split(memory, "\n") {
		f := strings.Fields(line)
		if len(f) != 3 || (f[0] != "SwapTotal:" && f[0] != "SwapFree:") {
			continue
		}
		val, err := strconv.ParseUint(f[1], 10, 64)
		if err != nil || f[2] != "kB" {
			return hostCounters{}, bad
		}
		if f[0] == "SwapTotal:" {
			used[0] = val
		} else {
			used[1] = val
		}
		found++
	}
	if found != 2 || used[0] < used[1] {
		return hostCounters{}, bad
	}
	c.swapBytes = (used[0] - used[1]) * 1024
	// Linux reports percent time that all non-idle tasks were stalled
	// by memory pressure. Only use the short-term average.
	for _, line := range strings.Split(pressure, "\n") {
		v, ok := strings.CutPrefix(line, "full avg10=")
		if !ok {
			continue
		}
		v, _, _ = strings.Cut(v, " ")
		pct, _ := strconv.ParseFloat(v, 64)
		if pct >= 10 {
			c.pressure = 2
		} else if pct >= 1 {
			c.pressure = 1
		}
	}
	return c, nil
}
