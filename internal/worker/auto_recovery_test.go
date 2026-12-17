package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

func TestAutomaticCleanupRechecksAllSlotsAndOwnership(t *testing.T) {
	m, root := fakeMultipass(t)
	t.Setenv("PATH", root+":/bin:/usr/bin")
	save := func(path string, value any) {
		t.Helper()
		if err := store.Save(path, value); err != nil {
			t.Fatal(err)
		}
	}
	if CanRetryCleanup(root) {
		t.Fatal("empty directory triggered automatic cleanup")
	}
	i := intent{Name: "localci-" + strings.Repeat("a", 24), Created: time.Now(), Marker: strings.Repeat("b", 32)}
	save(m.journal(), i)
	if !CanRetryCleanup(root) {
		t.Fatal("missing retry for a local VM without a listener")
	}
	last := multipass{dir: slotDir(root, protocol.MaxSlots-1)}
	if err := os.MkdirAll(last.dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, unsafe := range []any{
		intent{Name: i.Name, Created: i.Created, Marker: i.Marker, RunnerExecuting: true},
		intent{Name: i.Name, Created: i.Created, Marker: "invalid"},
		"broken journal",
	} {
		save(last.journal(), unsafe)
		if retryCleanupLocked(context.Background(), root, nil) == nil {
			t.Fatal("cleanup did not stop after an unsafe sibling appeared during backoff")
		}
		if _, err := os.Stat(filepath.Join(root, "argv")); !os.IsNotExist(err) {
			t.Fatal("called Multipass before checking all journals")
		}
	}
	if err := os.Remove(last.journal()); err != nil {
		t.Fatal(err)
	}
	write := func(file, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, file), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("name", i.Name)
	write("marker", strings.Repeat("d", 32))
	if err := retryCleanupLocked(context.Background(), root, nil); err == nil || !CanRetryCleanup(root) {
		t.Fatal("foreign ownership must preserve the journal")
	}
	if args, err := os.ReadFile(filepath.Join(root, "argv")); err != nil || strings.Contains(string(args), "delete") {
		t.Fatal("attempted to remove an unverified guest")
	}
	write("marker", i.Marker)
	if err := retryCleanupLocked(context.Background(), root, nil); err != nil || HasVMJournal(root) {
		t.Fatalf("verified VM cleanup failed: %v", err)
	}
	if args, err := os.ReadFile(filepath.Join(root, "argv")); err != nil || strings.Count(string(args), "delete --purge") != 1 {
		t.Fatal("expected one verified purge")
	}
}

func TestAutomaticCleanupSkipsReadyTemplates(t *testing.T) {
	root := t.TempDir()
	base := multipass{dir: imageDir(root)}
	if err := os.MkdirAll(base.dir, 0700); err != nil {
		t.Fatal(err)
	}
	i := intent{Name: "sparemill-base-" + strings.Repeat("a", 24), Created: time.Now(), Marker: strings.Repeat("c", 32)}
	if err := store.Save(base.journal(), i); err != nil || CanRetryCleanup(root) {
		t.Fatal("a stopped image cannot trigger automatic cleanup")
	}
	i.Purging = true
	if err := store.Save(base.journal(), i); err != nil || !CanRetryCleanup(root) {
		t.Fatal("a verified interrupted image purge can be retried")
	}
}
