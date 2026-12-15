package cli

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestDesktopPeerUsesTheLiveUnixSocket(t *testing.T) {
	// Darwin socket addresses may be shorter than the user's TMPDIR.
	dir, err := os.MkdirTemp("/tmp", "sm-peer-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	address := &net.UnixAddr{Name: filepath.Join(dir, "peer.sock"), Net: "unix"}
	listener, err := net.ListenUnix("unix", address)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	client, err := net.DialUnix("unix", nil, address)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	ctx := ContextWithDesktopPeer(context.Background(), server)
	peer := DesktopPeer(ctx)
	if got := DesktopPeerPID(peer); got != os.Getpid() {
		t.Fatalf("kernel peer PID = %d, want %d", got, os.Getpid())
	}
	server.Close()
	if got := DesktopPeerPID(peer); got != 0 {
		t.Fatalf("closed connection reported desktop PID %d", got)
	}
}
