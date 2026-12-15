package apps

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/rx1223/sparemill/internal/localui"
)

func nativeText(lang, text string) string {
	if lang == "en" {
		return localui.EnglishMessage(text)
	}
	return text
}

// Compare only durable resource preferences. A heartbeat or a VM transition
// must not invalidate an employee's edit, and no device identity is needed.
func runnerReserveRevision(cpu, memory, slots int, ac, idle bool, schedule string) string {
	return fmt.Sprintf("%d/%d/%d/%t/%t/%s", cpu, memory, slots, ac, idle, schedule)
}

func (p *runnerPanel) DesktopSnapshot(lang string) (any, map[string]any) {
	s := p.app.snapshot()
	m := p.MenuState()
	s.Message = nativeText(lang, s.Message)
	for i := range s.Connections {
		s.Connections[i].ConnectionHint = nativeText(lang, s.Connections[i].ConnectionHint)
	}
	status := struct {
		runnerSnapshot
		CanStart        bool   `json:"can_start"`
		CanPause        bool   `json:"can_pause"`
		CanSetTimer     bool   `json:"can_set_timer"`
		CanRecover      bool   `json:"can_recover"`
		NextAction      string `json:"next_action"`
		ReserveRevision string `json:"reserve_revision"`
	}{
		runnerSnapshot: s, CanStart: m.CanStart, CanPause: m.CanPause, CanSetTimer: m.CanSetTimer,
		CanRecover:      s.Paired && s.phase == "" && s.State == "error",
		NextAction:      nativeText(lang, s.nextAction()),
		ReserveRevision: runnerReserveRevision(s.ReserveCPU, s.ReserveMemoryMiB, s.MaxRunners, s.OnlyOnAC, s.IdleOnly, s.Schedule),
	}
	return status, map[string]any{"diagnostics": s.diagnostics()}
}

func nativeBool(fields map[string]string, key string) (*bool, error) {
	raw, ok := fields[key]
	if !ok {
		return nil, nil
	}
	switch raw {
	case "true", "false":
		v := raw == "true"
		return &v, nil
	}
	return nil, errors.New("Invalid setting")
}

func (p *runnerPanel) DesktopAction(ctx context.Context, command string, fields map[string]string, lang string) (any, error) {
	a := p.app
	a.actions.Lock()
	defer a.actions.Unlock()
	switch command {
	case "check-connections":
		// Wake the existing heartbeat loop. Never start a second simultaneous
		// probe or send credentials to an address provided by the UI.
		a.changed()
		return nil, nil
	case "connection":
		return nil, a.connectionAction(fields["id"], fields["action"])
	case "pair":
		form := make(url.Values)
		for _, k := range []string{"url", "name", "code", "share", "add", "connection_id"} {
			form.Set(k, fields[k])
		}
		r := (&http.Request{PostForm: form}).WithContext(ctx)
		return nil, a.pair(r)
	case "reserve":
		if rev, ok := fields["revision"]; ok {
			r := a.currentResources()
			if rev != runnerReserveRevision(r.ReserveCPUs, r.ReserveMemoryMiB, r.Limit(), r.OnlyOnAC, r.IdleOnly, r.Window.String()) {
				if lang == "en" {
					return nil, errors.New("Settings changed elsewhere. Review the latest values and save again.")
				}
				return nil, errors.New("设置已在别处更改。请核对最新设置后再次保存。")
			}
		}
		cpus, err := strconv.Atoi(fields["cpu"])
		if err != nil {
			return nil, errors.New("请填写整数 CPU 数量")
		}
		memory, err := strconv.Atoi(fields["memory_mib"])
		if err != nil {
			return nil, errors.New("Invalid memory size")
		}
		ac, err := nativeBool(fields, "only_on_ac")
		if err != nil {
			return nil, err
		}
		idle, err := nativeBool(fields, "idle_only")
		if err != nil {
			return nil, err
		}
		policy := admissionEdits{OnlyOnAC: ac, IdleOnly: idle}
		if value, ok := fields["max_runners"]; ok {
			if err := policy.setMaxRunners(value); err != nil {
				return nil, err
			}
		}
		if value, ok := fields["schedule"]; ok {
			policy.Schedule = &value
		}
		return nil, a.reserve(cpus, float64(memory), policy)
	case "start":
		return nil, a.startSharing(ctx)
	case "pause":
		return nil, a.pauseSharing(fields["for"], fields["until"])
	case "pause-hour":
		return nil, a.pauseSharing("1h", "")
	case "pause-tomorrow":
		return nil, a.pauseSharing("", "tomorrow")
	case "check-runtime":
		if _, err := a.idlePrefs(); err != nil {
			return nil, err
		}
		return nil, a.checkMultipass(ctx)
	case "recover":
		return nil, a.retryRecovery(nil)
	default:
		return nil, errors.New("未知 Runner 命令")
	}
}
