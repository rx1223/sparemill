package coordinator

import (
	"math"
	"strconv"
	"strings"
)

// AutoArch is a repository policy, never a device architecture or a GitHub label.
const AutoArch = "auto"

// ValidArchPolicy reports whether a repository has a usable architecture setting.
// The empty value is reserved for a pending first-device recommendation.
func ValidArchPolicy(arch string) bool {
	return arch == AutoArch || runnerHashes[arch] != ""
}

// MatchesArch accepts only offers for which a native Actions runner is available.
// An unset repository default still waits for the first recommendation.
func MatchesArch(requested, offered string) bool {
	return runnerHashes[offered] != "" && (requested == AutoArch || requested == offered)
}

// Older journals recorded only the actual host architecture. Preserve the
// policy as well so that switching modes cannot retarget an outstanding JIT.
func archPolicy(actual string, auto bool) string {
	if auto {
		return AutoArch
	}
	return actual
}

// Key identifies labels that the same GitHub registration can serve. Only the
// two historical aliases of each unsized architecture share a registration.
type poolSpec struct {
	Key, Arch       string
	CPUs, MemoryMiB int
}

func parsePoolLabel(label string) (poolSpec, bool) {
	label = strings.ToLower(label)
	if label == "sparemill" {
		return poolSpec{Key: label}, true
	}
	parts := strings.Split(label, "-")
	if len(parts) == 3 && parts[0] == "local" && parts[1] == "ci" {
		parts = []string{"sparemill", parts[2]}
	}
	if len(parts) < 2 || parts[0] != "sparemill" {
		return poolSpec{}, false
	}
	p := poolSpec{Key: label}
	args := parts[1:]
	if args[0] == "arm64" || args[0] == "x64" {
		p.Arch = args[0]
		args = args[1:]
		if len(args) == 0 {
			p.Key = p.Arch
			return p, true
		}
	}
	if len(args) != 2 {
		return poolSpec{}, false
	}
	cpus, okCPU := poolQuantity(args[0], "cpu")
	gib, okMem := poolQuantity(args[1], "gib")
	if !okCPU || !okMem || gib > math.MaxInt/1024 {
		return poolSpec{}, false
	}
	p.CPUs, p.MemoryMiB = cpus, gib*1024
	return p, true
}

func poolQuantity(s, unit string) (int, bool) {
	digits, ok := strings.CutSuffix(s, unit)
	if !ok || digits == "" || digits[0] < '1' || digits[0] > '9' {
		return 0, false
	}
	n, err := strconv.Atoi(digits)
	return n, err == nil
}

func (p poolSpec) resources(defaultCPUs, defaultMemoryMiB int) (int, int) {
	if p.CPUs == 0 {
		return defaultCPUs, defaultMemoryMiB
	}
	return p.CPUs, p.MemoryMiB
}
