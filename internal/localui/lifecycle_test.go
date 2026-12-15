package localui

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/cli"
)

func TestRunnerRestartWaitsForJournalCleanup(t *testing.T) {
	dir := t.TempDir()
	savedArgs := os.Args
	os.Args = []string{"runner", "--no-browser", "--data-dir", dir}
	t.Cleanup(func() { os.Args = savedArgs })

	// Ephemeral browser ports ensure the old process no longer needs to own
	// a fixed TCP port to protect the journal during the cleanup window.
	release := make(chan struct{})
	finished := make(chan error, 1)
	started := make(chan struct{})
	cleaning := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	go func() {
		finished <- Run("runner", "127.0.0.1:0", func(context.Context, string) (http.Handler, func(), error) {
			close(started)
			return http.NotFoundHandler(), func() {
				close(cleaning)
				<-release
			}, nil
		})
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	select {
	case <-started:
	case err := <-finished:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal("first process did not start")
	}
	for {
		var out bytes.Buffer
		if err := cli.Run(ctx, "runner", dir, []string{"service", "stop"}, true, strings.NewReader(""), &out, nil); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), `"stopping":true`) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("first process did not become ready")
		case <-time.After(10 * time.Millisecond):
		}
	}
	select {
	case <-cleaning:
	case <-ctx.Done():
		t.Fatal("first process did not enter cleanup")
	}
	reachedRecovery := errors.New("restarted runner reached recovery")
	restart := func() error {
		return Run("runner", "127.0.0.1:0", func(context.Context, string) (http.Handler, func(), error) {
			return nil, nil, reachedRecovery
		})
	}
	if err := restart(); err == nil || errors.Is(err, reachedRecovery) || !strings.Contains(err.Error(), "清理") {
		t.Fatalf("second process should be excluded during cleanup: %v", err)
	}
	unblock()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("first process did not exit")
	}
	if err := restart(); !errors.Is(err, reachedRecovery) {
		t.Fatalf("restart did not acquire the journal after cleanup: %v", err)
	}
}
