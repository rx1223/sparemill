package worker

import (
	"context"
	"errors"
	"os"

	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

// Automatic retries are intentionally narrower than explicit startup recovery.
// Require a valid local cleanup journal. Never retry an ambiguous job state or
// use the existence of a reusable image as evidence of incomplete cleanup.
func CanRetryCleanup(root string) bool {
	if root == "" {
		return false
	}
	pending := false
	for n := range protocol.MaxSlots + 1 {
		dir := slotDir(root, n)
		base := n == protocol.MaxSlots
		if base {
			dir = imageDir(root)
		}
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.IsDir() {
			return false
		}
		m := multipass{dir: dir}
		info, err = os.Lstat(m.journal())
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() {
			return false
		}
		if base {
			i, err := m.imageRecord()
			if err != nil {
				return false
			}
			pending = pending || i.Purging || i.Launching
			continue
		}
		var i intent
		if store.Load(m.journal(), &i) != nil || !vmName.MatchString(i.Name) || !vmMarker.MatchString(i.Marker) ||
			i.Created.IsZero() || i.RunnerExecuting || i.ParentMarker != "" && !vmMarker.MatchString(i.ParentMarker) {
			return false
		}
		pending = true
	}
	return pending
}

// RetryCleanup is called only after a failed cleanup and with admission closed.
// The journal can change during backoff. Recheck every slot under the same host
// lock as Run, then use the existing marker, purge and absence checks.
func RetryCleanup(ctx context.Context, root string, c Client) error {
	lock, err := hostLock()
	if err != nil {
		return err
	}
	defer lock.Close()
	return retryCleanupLocked(ctx, root, c)
}

func retryCleanupLocked(ctx context.Context, root string, c Client) error {
	if !CanRetryCleanup(root) {
		return errors.New("请先检查虚拟机状态，再手动重试回收")
	}
	path, err := binary()
	if err != nil {
		return err
	}
	return recoverSlots(ctx, root, c, path)
}
