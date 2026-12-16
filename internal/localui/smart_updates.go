package localui

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"
)

// The controller owns the claim barrier. A snapshot alone would leave a
// window for a new claim between the last idle check and service shutdown.
type updateGate interface {
	UpdateDrain(enable bool) (active int, ready bool)
}

type updateSharing interface {
	UpdateWasSharing() bool
	ResumeAfterUpdate() error
}

type updatePlan struct {
	Target string `json:"target"`
	Token  string `json:"resume,omitempty"`
}

func newerRelease(target, current string) bool {
	next, old := releaseParts(target), releaseParts(current)
	return next != nil && old != nil && slices.Compare(next, old) > 0
}

// Never persist drafts or leave the scheduler drained while the user edits.
// The first clean poll automatically resumes the usual idle check.
func (u *desktopUpdates) desktopPoll(editing bool, state *MenuState) {
	u.mu.Lock()
	defer u.mu.Unlock()
	v := u.view
	if v.Postponed || u.committed || u.ctx.Err() != nil || v.Busy {
		return
	}
	// Expose only a checked release to the menu. A manual update must
	// never drain work or authorize a restart.
	if newerRelease(v.Target, Version) && (v.Staged || v.Automatic) {
		state.UpdateTarget, state.UpdateManual = v.Target, !v.Staged
	}
	if editing && v.Staged {
		u.releaseDrainLocked()
		u.view.Message = "新版已准备好。请先完成编辑，再自动重启。"
		state.Detail = u.view.Message
		return
	}
	if notice, ready, _ := u.advanceLocked(false); notice != "" {
		state.Detail, state.UpdateReady = notice, ready
	}
}

// Start draining only for a live native host. A CLI-only service must never
// stop sharing indefinitely because its menu-bar process went away.
func (u *desktopUpdates) advance(commit bool) (notice string, ready bool, plan *updatePlan) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.advanceLocked(commit)
}

func (u *desktopUpdates) advanceLocked(commit bool) (string, bool, *updatePlan) {
	v := &u.view
	if !v.Staged || v.Postponed || u.committed || u.ctx.Err() != nil {
		return "", false, nil
	}
	if u.gate == nil || !newerRelease(v.Target, Version) {
		v.Message = "无法确认更新状态，已保留当前版本。请稍后检查更新。"
		return v.Message, false, nil
	}
	active, idle := u.gate.UpdateDrain(true)
	if active > 0 {
		v.Message = fmt.Sprintf("新版已准备好。已暂停接单，等待 %d 个任务完成并清理后自动重启。", active)
	} else if !idle {
		v.Message = "新版已准备好。正在等待收尾或设置完成，随后会自动重启。"
	} else {
		v.Message = "新版已准备好。当前空闲，即将自动重启。"
	}
	// Refreshing the menu keeps the temporary drain alive. Release it if
	// the app is killed or can no longer communicate with its service.
	u.lastPoll = time.Now()
	if u.expire == nil {
		u.expire = time.AfterFunc(drainTimeout, u.expireDrain)
	}
	if active != 0 || !idle || !commit {
		return v.Message, active == 0 && idle, nil
	}
	p := &updatePlan{Target: v.Target}
	if sharing, ok := u.gate.(updateSharing); ok && v.Role == "runner" && sharing.UpdateWasSharing() {
		// Keep the existing session alive if we cannot preserve its consent.
		ticket, err := prepareResume(filepath.Dir(u.prefsPath), u.bundle, p.Target)
		if err != nil {
			u.postponeLocked(true)
			v.Message = "未能保存共享状态。已推迟重启并恢复接单，请检查磁盘空间和数据目录权限。"
			return v.Message, false, nil
		}
		p.Token = ticket
	}
	u.committed = true
	return v.Message, true, p
}

const drainTimeout = 2 * time.Minute

func (u *desktopUpdates) expireDrain() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.expire == nil || u.ctx.Err() != nil {
		return
	}
	if left := drainTimeout - time.Since(u.lastPoll); left > 0 {
		u.expire.Reset(left)
		return
	}
	u.committed = false
	u.postponeLocked(true)
}

func (u *desktopUpdates) postpone(later bool) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.view.Staged || u.committed {
		return errors.New("无法更改本次重启安排。")
	}
	u.postponeLocked(later)
	return nil
}

func (u *desktopUpdates) postponeLocked(later bool) {
	u.view.Postponed = later
	if !later {
		u.view.Message = "新版已准备好，正在检查设备状态。"
		return
	}
	u.releaseDrainLocked()
	u.view.Message = "已推迟自动重启。可以恢复自动重启，也可以在退出应用时安装。"
}

func (u *desktopUpdates) releaseDrainLocked() {
	if u.expire != nil {
		u.expire.Stop()
		u.expire = nil
	}
	if u.gate != nil {
		u.gate.UpdateDrain(false)
	}
}
