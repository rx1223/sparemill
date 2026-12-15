package worker

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
)

// A zero window allows sharing at any time. A weekday overnight window
// belongs to the local calendar day on which it starts.
type TimeWindow struct {
	Days, Start, End string
}

func ParseTimeWindow(value string) (TimeWindow, error) {
	if value == "off" {
		return TimeWindow{}, nil
	}
	days, hours, _ := strings.Cut(value, "@")
	start, end, _ := strings.Cut(hours, "-")
	w := TimeWindow{days, start, end}
	if !w.valid() {
		return TimeWindow{}, errors.New("请选择每天或工作日，并填写不同的开始、结束时间（HH:MM）")
	}
	return w, nil
}

func (w TimeWindow) valid() bool {
	_, startErr := time.Parse("15:04", w.Start)
	_, endErr := time.Parse("15:04", w.End)
	return (w.Days == "daily" || w.Days == "weekdays") && len(w.Start) == 5 && len(w.End) == 5 &&
		w.Start != w.End && startErr == nil && endErr == nil
}

func (w TimeWindow) String() string {
	if w == (TimeWindow{}) {
		return "off"
	}
	return w.Days + "@" + w.Start + "-" + w.End
}

func (w TimeWindow) onDay(d time.Weekday) bool {
	return w.Days == "daily" || (d != time.Saturday && d != time.Sunday)
}

func (w TimeWindow) admission(now time.Time) Status {
	if w == (TimeWindow{}) {
		return Status{}
	}
	if !w.valid() {
		return Status{State: protocol.WaitingForSchedule, Message: "接单时段无效，请在资源设置中重新选择时段。"}
	}
	clock := now.Format("15:04")
	overnight := w.End < w.Start
	if w.onDay(now.Weekday()) && clock >= w.Start && (overnight || clock < w.End) {
		return Status{}
	}
	if overnight && clock < w.End && w.onDay(now.AddDate(0, 0, -1).Weekday()) {
		return Status{}
	}
	next := now
	if clock >= w.Start {
		next = next.AddDate(0, 0, 1)
	}
	for !w.onDay(next.Weekday()) {
		next = next.AddDate(0, 0, 1)
	}
	return Status{State: protocol.WaitingForSchedule, Message: "当前在接单时段以外。下次时段从本机时间 " + next.Format("01-02") + " " + w.Start + " 开始。"}
}

func currentIdle(ctx context.Context) (time.Duration, bool) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	switch runtime.GOOS {
	case "darwin":
		raw, err := exec.CommandContext(ctx, "/usr/sbin/ioreg", "-r", "-c", "IOHIDSystem", "-d", "1", "-w", "0").Output()
		if err == nil {
			return macIdle(string(raw))
		}
	case "linux":
		// logind reports the last change of idle hint in microseconds since the
		// epoch. A graphical session must report itself idle before admission.
		raw, err := exec.CommandContext(ctx, "/usr/bin/busctl", "--system", "get-property", "org.freedesktop.login1",
			"/org/freedesktop/login1/session/auto", "org.freedesktop.login1.Session",
			"Active", "Remote", "Type", "IdleHint", "IdleSinceHint").Output()
		if err == nil {
			return linuxIdle(string(raw), time.Now())
		}
	}
	return 0, false
}

func macIdle(output string) (time.Duration, bool) {
	// IOHIDSystem exposes elapsed nanoseconds without reading any input event.
	for _, line := range strings.Split(output, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), " = ")
		if ok && k == `"HIDIdleTime"` {
			ns, err := strconv.ParseInt(v, 0, 64)
			return time.Duration(ns), err == nil && ns >= 0
		}
	}
	return 0, false
}

func linuxIdle(output string, now time.Time) (time.Duration, bool) {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) != 5 || lines[0] != "b true" || lines[1] != "b false" ||
		(lines[2] != `s "wayland"` && lines[2] != `s "x11"`) {
		return 0, false
	}
	if lines[3] == "b false" {
		return 0, true
	}
	val, ok := strings.CutPrefix(lines[4], "t ")
	since, err := strconv.ParseInt(val, 10, 64)
	if lines[3] != "b true" || !ok || err != nil || since <= 0 || since > now.UnixMicro() {
		return 0, false
	}
	return now.Sub(time.UnixMicro(since)), true
}

func idleAdmission(elapsed time.Duration, known bool) Status {
	const minimum = 15 * time.Minute
	if !known {
		return Status{State: protocol.WaitingForIdle, Message: "暂时无法确认本机空闲状态。将自动复查，也可在资源设置中关闭空闲限制。"}
	}
	if elapsed < minimum {
		remaining := (minimum - elapsed + time.Minute - 1) / time.Minute
		return Status{State: protocol.WaitingForIdle, Message: fmt.Sprintf("等待本机连续空闲 15 分钟，当前还需约 %d 分钟。", remaining)}
	}
	return Status{}
}
