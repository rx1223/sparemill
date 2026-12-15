package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

type progressReporter interface {
	ReportProgress(context.Context, string, string) error
}

// Initialization events are optional observations; an unavailable diagnostic
// channel must not invalidate a healthy scheduling lease.
func reportProgress(ctx context.Context, c Client, id, stage string) {
	if r, ok := c.(progressReporter); ok {
		request, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		_ = r.ReportProgress(request, id, stage)
	}
}

func receiptPath(dir string) string      { return filepath.Join(dir, "purged-vm.json") }
func interruptionPath(dir string) string { return filepath.Join(dir, "interrupted-runner.json") }

// RetryReceipt retries the worker's saved teardown evidence while the app is
// paused. The caller holds the same admission lock used to start and pair.
func RetryReceipt(ctx context.Context, c Client, dir string) error {
	var err error
	for n := range protocol.MaxSlots {
		err = errors.Join(err, sendReceipt(ctx, c, slotDir(dir, n)))
	}
	return err
}

// HasPendingReceipt lets a shared host withhold new offers from only the
// affected team until its previous VM has a confirmed teardown.
func HasPendingReceipt(dir string) bool {
	for n := range protocol.MaxSlots {
		if pendingReceipt(slotDir(dir, n)) {
			return true
		}
	}
	return false
}

func pendingReceipt(dir string) bool {
	for _, path := range []string{receiptPath(dir), interruptionPath(dir)} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			return true
		}
	}
	return false
}

type receiptPartitioner interface {
	PendingReceiptDir(string) string
}

var receiptMove sync.Mutex

// A disconnected team must not block other teams from using the host. Move
// the durable evidence atomically; a failure to move retains the original
// and prevents the worker from overwriting it on a new job.
func deferReceipt(c Client, id, path string, cause error) error {
	if target, ok := c.(receiptPartitioner); ok {
		dir := target.PendingReceiptDir(id)
		if dir != "" {
			// A retry from a team's partition is already in the right place,
			// including when a previous deferred receipt occupies slot one.
			for n := range protocol.MaxSlots {
				if slotDir(dir, n) == filepath.Dir(path) {
					return fmt.Errorf("等待协调端确认设备记录: %w", cause)
				}
			}
			// Two concurrent leases for the same offline team must not
			// overwrite each other's receipt during the check and rename.
			receiptMove.Lock()
			defer receiptMove.Unlock()
			for n := range protocol.MaxSlots {
				slot := slotDir(dir, n)
				dest := filepath.Join(slot, filepath.Base(path))
				if _, err := os.Lstat(dest); errors.Is(err, os.ErrNotExist) {
					if err := os.MkdirAll(slot, 0700); err != nil {
						return err
					}
					return os.Rename(path, dest)
				}
			}
		}
	}
	return fmt.Errorf("等待协调端确认设备记录: %w", cause)
}

func sendReceipt(ctx context.Context, c Client, dir string) error {
	return errors.Join(sendProgressReceipt(ctx, c, interruptionPath(dir), protocol.RunnerInterrupted),
		sendProgressReceipt(ctx, c, receiptPath(dir), protocol.VMDeleted))
}

func sendProgressReceipt(ctx context.Context, c Client, path, stage string) error {
	var id string
	if err := store.Load(path, &id); err != nil {
		return err
	}
	if id == "" {
		return nil
	}
	if r, ok := c.(progressReporter); ok {
		request, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		err := r.ReportProgress(request, id, stage)
		if err != nil {
			var response interface{ StatusCode() int }
			if !errors.As(err, &response) {
				return deferReceipt(c, id, path, err)
			}
			switch response.StatusCode() {
			case 404: // Coordinators released before the progress endpoint.
			case 401, 403, 409: // Revoked device or expired observation history.
			default:
				if response.StatusCode() != 400 || stage != protocol.RunnerInterrupted {
					return deferReceipt(c, id, path, err)
				}
				// Older Coordinators support deletion receipts only.
			}
		}
	}
	return os.Remove(path)
}
