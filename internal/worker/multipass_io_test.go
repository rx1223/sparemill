package worker

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"testing"
)

// Multipass 1.17's SSH output loop on macOS can stall with /dev/null file
// descriptors. An SSH command must have live readers even for discarded output.
func TestMultipassDrainsGuestOutput(t *testing.T) {
	m := multipass{bin: "/bin/sh"}
	const check = `test -p /dev/fd/1 && test -p /dev/fd/2 || exit 7
printf 'instance list'
printf 'private guest output' >&2`
	var out bytes.Buffer
	for _, capture := range []bool{false, true} {
		var err error
		if capture {
			err = m.invoke(context.Background(), "", &out, "-c", check)
		} else {
			err = m.invoke(context.Background(), "", nil, "-c", check)
		}
		if err != nil {
			t.Fatalf("capture=%t: %v", capture, err)
		}
	}
	if out.String() != "instance list" {
		t.Fatal("stderr mixed into the data response")
	}
	err := m.invoke(context.Background(), "", nil, "-c", "exit 23")
	var e *exec.ExitError
	if !errors.As(err, &e) || e.ExitCode() != 23 {
		t.Fatal("guest exit code lost")
	}
}
