package apps

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/rx1223/sparemill/internal/localui"
)

type runnerPanel struct {
	*http.ServeMux
	app *runnerApp
}

func (p *runnerPanel) MenuState() localui.MenuState {
	a := p.app
	a.mu.Lock()
	defer a.mu.Unlock()
	activity := a.prefs.localActivity(a.phase, a.status, time.Now())
	pending := a.resumeWaitingLocked()
	var retryAt *time.Time
	detail := fmt.Sprintf("本机预留 %d 个 CPU 和 %d MiB 内存", a.prefs.ReserveCPUs, a.prefs.ReserveMemoryMiB)
	label := "已暂停"
	switch {
	case a.closed:
		label = "正在退出"
	case a.prefs.Token == "":
		label = "等待配对"
	case a.phase == "drain" && activity.Stage == "cleaning":
		label = "正在回收虚拟机"
	case a.phase == "drain":
		label = "当前任务收尾后暂停"
	case a.phase == "recover":
		label = "正在检查上次任务"
	case a.phase == "share" && len(a.activeLeases) == 0 && !a.prefs.enabled():
		label = "所有团队均已暂停，请在团队连接中恢复共享"
	case a.phase == "share":
		switch a.status.State {
		case "working":
			label = "临时 Runner 运行中"
			if activity.Stage == "preparing" {
				label = "正在准备运行环境"
			}
		case "cleanup":
			label = "正在回收虚拟机"
		case "waiting_for_load", "waiting_for_power", "waiting_for_disk", "waiting_for_idle", "waiting_for_schedule", "waiting_for_capacity":
			label = a.status.Message
		case "error":
			label = "共享遇到问题"
		default:
			label = "已开启共享"
		}
	case a.recoveryFailed:
		label = "已暂停 · 需要检查现场"
	case pending:
		label = "等待自动恢复共享"
		if !a.resumeRetryAt.IsZero() {
			at := a.resumeRetryAt.UTC()
			retryAt = &at
			label, detail = "等待重试恢复共享", strings.TrimPrefix(a.status.Message, resumeRetryNotice)
		}
	}
	if at := resumeLabel(a.prefs.ResumeAt); at != "" {
		label += " · " + at + " 恢复"
	}
	return localui.MenuState{
		Role: "runner", Label: label, Detail: detail,
		ActiveWork: max(len(a.activeLeases), a.status.ActiveVMs-a.status.WarmVMs),
		OfferState: a.status.OfferState, LocalActivity: &activity,
		ResumePending: pending, ResumeRetryAt: retryAt, ShareAtLogin: a.prefs.ShareAtLogin,
		CanPause:    (a.phase == "share" || a.prefs.ResumeAt != nil || pending) && !a.closed && !a.updateReady,
		CanSetTimer: a.phase == "share" && a.prefs.enabled() && !a.closed && !a.updateReady,
		CanStart:    canStartWith(a.connectionViews()) && a.phase == "" && !a.recoveryFailed && !a.closed && !a.updating,
	}
}

func (p *runnerPanel) SharingFromMenu(action string) error {
	p.app.actions.Lock()
	defer p.app.actions.Unlock()
	switch action {
	case "pause":
		return p.app.pauseSharing("", "")
	case "pause-hour":
		return p.app.pauseSharing("1h", "")
	case "pause-tomorrow":
		return p.app.pauseSharing("", "tomorrow")
	case "start":
		return p.app.startSharing(p.app.ctx)
	case "retry-resume", "cancel-resume":
		return p.app.controlResume(p.app.ctx, action == "retry-resume")
	}
	return errors.New("未知菜单操作")
}
