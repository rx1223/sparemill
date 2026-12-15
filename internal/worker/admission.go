package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
)

const (
	guestDiskGiB = 20
	// Leave space for the host and cached images even if the sparse disk fills.
	admissionDiskGiB = guestDiskGiB + 5
	gib              = 1 << 30
)

type powerSource int

const (
	unknownPower powerSource = iota
	externalPower
	batteryPower
)

// A blocked poll may be retried while sharing is enabled. A running job never
// calls this check and the ordinary drain path remains authoritative.
func hostAdmission(ctx context.Context, resources Resources) Status {
	return slotAdmission(ctx, resources, 0)
}

func slotAdmission(ctx context.Context, resources Resources, active int) Status {
	if block := resources.Window.admission(time.Now()); block.State != "" {
		return block
	}
	if resources.IdleOnly {
		if block := idleAdmission(currentIdle(ctx)); block.State != "" {
			return block
		}
	}
	if resources.OnlyOnAC {
		switch currentPower(ctx) {
		case externalPower:
		case batteryPower:
			return Status{State: protocol.WaitingForPower, Message: "正在使用电池，暂不接新任务。接通电源后会继续等待任务。"}
		default:
			return Status{State: protocol.WaitingForPower, Message: "暂时无法确认已接通电源，正在等待复查。可在资源设置中调整电源条件。"}
		}
	}
	free, known := storageFree(ctx)
	if !known {
		return Status{State: protocol.WaitingForDisk, Message: "无法核对 Multipass 存储卷的可用空间，暂不接新任务。请检查存储位置是否已挂载、当前账号是否可访问。"}
	}
	return diskAdmissionFor(free, active)
}

func requiredDiskGiB(active int) int { return admissionDiskGiB + active*guestDiskGiB }

func storageFree(ctx context.Context) (uint64, bool) {
	dir, err := storageDirectory(ctx)
	var fs syscall.Statfs_t
	if err != nil || syscall.Statfs(dir, &fs) != nil || fs.Bsize <= 0 {
		return 0, false
	}
	return uint64(fs.Bavail) * uint64(fs.Bsize), true
}

func diskAdmission(freeBytes uint64) Status {
	return diskAdmissionFor(freeBytes, 0)
}

func diskAdmissionFor(freeBytes uint64, active int) Status {
	// Sparse disks can grow to 20 GiB even after initial launch.
	need := requiredDiskGiB(active)
	if freeBytes < uint64(need)*gib {
		// Round down so a volume just under the threshold never displays 25.0.
		tenths := freeBytes * 10 / gib
		return Status{State: protocol.WaitingForDisk, Message: fmt.Sprintf("Multipass 存储卷可用 %d.%d GiB，接单需要至少 %d GiB。释放空间后会继续等待任务。", tenths/10, tenths%10, need)}
	}
	return Status{}
}

func storageDirectory(ctx context.Context) (string, error) {
	// An administrator can point at an accessible directory on the actual VM
	// volume if daemon paths are private or deployment uses a custom layout.
	if dir := os.Getenv("LOCAL_CI_MULTIPASS_STORAGE"); dir != "" {
		if !filepath.IsAbs(dir) {
			return "", errors.New("Multipass 存储位置需要绝对路径")
		}
		return dir, nil
	}
	switch runtime.GOOS {
	case "darwin":
		// Canonical's documented macOS relocation uses a symlink at this path.
		// statfs follows that link to the volume holding the VM data.
		return "/var/root/Library/Application Support/multipassd", nil
	case "linux":
		// The snap's documented relocation is a systemd service environment
		// override. The employee's own shell environment need not contain it.
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		data, err := exec.CommandContext(ctx, "/usr/bin/busctl", "--system", "--json=short", "get-property",
			"org.freedesktop.systemd1", "/org/freedesktop/systemd1/unit/snap_2emultipass_2emultipassd_2eservice",
			"org.freedesktop.systemd1.Service", "Environment").Output()
		if err != nil {
			return "", err
		}
		return snapStorageDirectory(data)
	default:
		return "", errors.New("此系统不支持 Multipass 存储检测")
	}
}

func snapStorageDirectory(data []byte) (string, error) {
	var environment struct {
		Type string   `json:"type"`
		Data []string `json:"data"`
	}
	if json.Unmarshal(data, &environment) != nil || environment.Type != "as" || environment.Data == nil {
		return "", errors.New("无法读取 Multipass 服务存储配置")
	}
	for _, v := range environment.Data {
		if dir, ok := strings.CutPrefix(v, "MULTIPASS_STORAGE="); ok && dir != "" {
			if !filepath.IsAbs(dir) {
				return "", errors.New("Multipass 服务存储位置需要绝对路径")
			}
			return filepath.Join(dir, "data"), nil
		}
	}
	return "/var/snap/multipass/common/data/multipassd", nil
}

func currentPower(ctx context.Context) powerSource {
	switch runtime.GOOS {
	case "darwin":
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "/usr/bin/pmset", "-g", "batt")
		cmd.Env = append(os.Environ(), "LC_ALL=C")
		out, err := cmd.Output()
		if err == nil {
			return pmsetPower(string(out))
		}
	case "linux":
		return linuxPower("/sys/class/power_supply")
	}
	return unknownPower
}

func pmsetPower(summary string) powerSource {
	source, _, _ := strings.Cut(summary, "\n")
	switch strings.TrimSpace(source) {
	case "Now drawing from 'AC Power'":
		return externalPower
	case "Now drawing from 'Battery Power'", "Now drawing from 'UPS Power'":
		return batteryPower
	default:
		return unknownPower
	}
}

func linuxPower(dir string) powerSource {
	devices, err := os.ReadDir(dir)
	if err != nil {
		return unknownPower
	}
	var hasBattery, offline, uncertain, charging, discharging bool
	for _, device := range devices {
		read := func(attr string) string {
			content, _ := os.ReadFile(filepath.Join(dir, device.Name(), attr))
			return strings.TrimSpace(string(content))
		}
		// Peripherals such as wireless mice may expose their own batteries.
		if read("scope") == "Device" {
			continue
		}
		switch read("type") {
		case "":
			uncertain = true
		case "Battery", "UPS":
			if read("present") == "0" {
				continue
			}
			hasBattery = true
			switch read("status") {
			case "Charging":
				charging = true
			case "Discharging":
				discharging = true
			}
		default:
			switch read("online") {
			case "1":
				return externalPower
			case "0":
				offline = true
			default:
				uncertain = true
			}
		}
	}
	if charging && !discharging {
		return externalPower
	}
	if discharging || (offline && hasBattery && !uncertain) {
		return batteryPower
	}
	if !hasBattery && !uncertain {
		// Fixed-power desktops and servers may expose no supplies at all.
		return externalPower
	}
	return unknownPower
}
